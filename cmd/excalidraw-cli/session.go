package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
)

const watchInterval = 300 * time.Millisecond

func loadSession(path string, invite agentroom.Invite) (agentroom.Session, error) {
	var session agentroom.Session
	data, err := agentroom.ReadPrivate(path)
	if err != nil || agentroom.Decode(bytes.NewReader(data), &session) != nil {
		return session, &agentroom.Failure{Code: "ACCESS_DENIED"}
	}
	return session, session.Validate(invite)
}

func createSession(path string, invite agentroom.Invite) (agentroom.Session, error) {
	session := invite.NewSession()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return session, err
	}
	err = errors.Join(json.NewEncoder(file).Encode(session), file.Sync(), file.Close())
	if err != nil {
		_ = os.Remove(path)
	}
	return session, err
}

func sessionCommand(endpoint, invitePath, path, command, request string, count int, actorScope bool) (response, error) {
	client, invite, err := openRoom(endpoint, invitePath)
	if err != nil {
		return nil, err
	}
	var session agentroom.Session
	switch command {
	case "join":
		// Validate the key before advertising presence or writing session credentials.
		if _, _, err := client.Read(invite); err != nil {
			return nil, err
		}
		session, err = createSession(path, invite)
	case "reconnect", "leave", "watch":
		session, err = loadSession(path, invite)
	}
	if err != nil {
		return nil, err
	}
	if command == "leave" {
		presence, err := client.Leave(invite, session)
		if err != nil {
			return nil, err
		}
		result := response{"code": "OK", "state": "left", "member": session.ID, "presence": presence}
		// Keep the credential file as an explicit handle for identifying this
		// left lease. Its server-side record prevents an automatic rejoin.
		return result, nil
	}
	if command == "watch" {
		return watchRoom(client, invite, session, count)
	}
	root, doc, err := client.Read(invite)
	if err != nil {
		var failure *agentroom.Failure
		if request != "" && errors.As(err, &failure) &&
			(failure.Code == "ACCESS_DENIED" || failure.Code == "UNSYNCED" || failure.Code == "DISCONNECTED") {
			return response{"request_id": request}, &agentroom.Failure{Code: "UNCONFIRMED"}
		}
		return nil, err
	}
	if command == "members" {
		presence, err := client.Membership(invite)
		return response{"code": "OK", "presence": presence}, err
	}
	presence, err := client.Join(invite, session)
	if err != nil {
		return nil, err
	}
	if presence.Revision != root.Revision {
		root, doc, err = client.Read(invite)
		if err != nil {
			return nil, err
		}
	}
	elements, err := doc.Elements()
	if err != nil {
		return nil, err
	}
	result := response{"code": "OK", "state": sceneState(elements), "revision": root.Revision, "member": session.ID, "presence": presence}
	if request != "" {
		result["request_id"] = request
		if actorScope {
			client, err = client.WithSession(invite, session)
			if err != nil {
				return result, err
			}
		}
		receipt, change, err := client.Outcome(invite, request)
		if err != nil {
			return result, err
		}
		result["code"] = "COMMITTED"
		result["receipt"] = receipt
		if receipt.HasChange {
			result["change"] = change
		}
	}
	return result, nil
}

func watchContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func watchRoom(client *agentroom.Client, invite agentroom.Invite, s agentroom.Session, count int) (response, error) {
	ctx, stop := watchContext()
	defer stop()
	result, err := streamRoom(ctx, client, invite, s, count)
	if ctx.Err() != nil {
		return response{"code": "OK", "state": "watch_stopped"}, nil
	}
	return result, err
}

func streamRoom(ctx context.Context, client *agentroom.Client, invite agentroom.Invite, s agentroom.Session, count int) (response, error) {
	stream := json.NewEncoder(os.Stdout)
	root, _, err := client.ReadContext(ctx, invite)
	if err != nil {
		return nil, err
	}
	presence, err := client.JoinContext(ctx, invite, s)
	if err != nil {
		return nil, err
	}
	if presence.Revision != root.Revision {
		root, _, err = client.ReadContext(ctx, invite)
		if err != nil {
			return nil, err
		}
	}
	if err := stream.Encode(response{"protocol": 1, "event": "snapshot", "revision": root.Revision, "member": s.ID, "presence": presence}); err != nil {
		return nil, err
	}
	cursor := presence.Sequence
	remaining := count
	disconnected := false
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()
	for count == 0 || remaining > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
		state, err := client.ChangesContext(ctx, invite, s, cursor)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			var failure *agentroom.Failure
			if !errors.As(err, &failure) {
				return nil, err
			}
			switch failure.Code {
			case "SESSION_EXPIRED", "DISCONNECTED":
				if !disconnected {
					if err := stream.Encode(response{"protocol": 1, "event": "disconnected", "sequence": cursor}); err != nil {
						return nil, err
					}
				}
				disconnected = true
				// Read proves that the old epoch and key still match before resuming.
				if _, _, readErr := client.ReadContext(ctx, invite); readErr != nil {
					if errors.As(readErr, &failure) && failure.Code == "DISCONNECTED" {
						continue
					}
					return nil, readErr
				}
				state, err = client.JoinContext(ctx, invite, s)
				if err != nil {
					return nil, err
				}
				state.Gap = true
			default:
				return nil, err
			}
		}
		if len(state.Events) == 0 && !state.Gap && !disconnected {
			continue
		}
		snapshot, _, err := client.ReadContext(ctx, invite)
		if err != nil {
			var failure *agentroom.Failure
			if errors.As(err, &failure) && failure.Code == "DISCONNECTED" {
				disconnected = true
				continue
			}
			return nil, err
		}
		if snapshot.Revision < state.Revision {
			return nil, &agentroom.Failure{Code: "UNSYNCED"}
		}
		state.Gap = state.Gap || disconnected
		if err := stream.Encode(response{"protocol": 1, "event": "changes", "revision": snapshot.Revision, "presence": state}); err != nil {
			return nil, err
		}
		cursor, disconnected = state.Sequence, false
		remaining--
	}
	return response{"code": "OK", "state": "watch_complete"}, nil
}

func openScopedRoom(endpoint, invitePath, sessionPath string) (*agentroom.Client, agentroom.Invite, error) {
	client, invite, err := openRoom(endpoint, invitePath)
	if err != nil || sessionPath == "" {
		return client, invite, err
	}
	session, err := loadSession(sessionPath, invite)
	if err != nil {
		return nil, invite, err
	}
	client, err = client.WithSession(invite, session)
	return client, invite, err
}
