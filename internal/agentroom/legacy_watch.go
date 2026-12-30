package agentroom

import (
	"context"
	"crypto/cipher"
	"errors"
	"slices"
	"time"
	"unicode/utf8"
)

const (
	legacyRosterLimit       = 256
	legacyReconnectDelay    = 300 * time.Millisecond
	legacyReconnectAttempts = 3
)

type LegacyRoster struct {
	Source       string   `json:"source"`
	Identity     string   `json:"identity"`
	Sockets      []string `json:"sockets"`
	Self         string   `json:"self_socket_id,omitempty"`
	IncludesSelf bool     `json:"includes_self"`
}

type LegacyMembership struct {
	LegacyObservation
	RosterState        string        `json:"roster_state"`
	SceneAuthenticated bool          `json:"scene_authenticated"`
	Roster             *LegacyRoster `json:"roster,omitempty"`
}

type LegacyWatchEvent struct {
	LegacyObservation
	Event  string        `json:"event"`
	Gap    bool          `json:"gap,omitempty"`
	Roster *LegacyRoster `json:"roster,omitempty"`
}

type legacyLiveView struct {
	observation LegacyObservation
	scene       legacyScene
	buffered    legacyInitialUpdates
	roster      *LegacyRoster
}

func newLegacyLiveView(room string) legacyLiveView {
	return legacyLiveView{
		observation: LegacyObservation{Profile: "legacy", Room: room, State: "disconnected", Scope: "peer_observation"},
		scene:       legacyScene{elements: []Element{}, offsets: make(map[string]int)},
	}
}

func parseLegacyRoster(args []any, self string) (*LegacyRoster, error) {
	if len(args) != 1 {
		return nil, &Failure{"INVALID_INPUT"}
	}
	ids, ok := args[0].([]any)
	if !ok {
		return nil, &Failure{"INVALID_INPUT"}
	}
	if len(ids) > legacyRosterLimit {
		return nil, &Failure{"LIMIT_EXCEEDED"}
	}
	roster := &LegacyRoster{Source: "relay_room_user_change", Identity: "anonymous_socket",
		Sockets: make([]string, 0, len(ids)), Self: self}
	for _, value := range ids {
		id, ok := value.(string)
		if !ok || id == "" || len(id) > 128 || !utf8.ValidString(id) {
			return nil, &Failure{"INVALID_INPUT"}
		}
		roster.Sockets = append(roster.Sockets, id)
		roster.IncludesSelf = roster.IncludesSelf || id == self
	}
	slices.Sort(roster.Sockets)
	if len(slices.Compact(roster.Sockets)) != len(roster.Sockets) {
		return nil, &Failure{"INVALID_INPUT"}
	}
	return roster, nil
}

// Each connection has its own scene and early updates. Publish them together
// only after an authenticated INIT establishes the base on that connection.
func (v *legacyLiveView) accept(event legacyEvent, self string, aead cipher.AEAD) (string, error) {
	if v.observation.Source == "" {
		v.observation.State = "awaiting_initial"
	}
	switch event.name {
	case "room-user-change":
		roster, err := parseLegacyRoster(event.args, self)
		if err != nil {
			return "", err
		}
		if v.roster != nil && roster.Self == v.roster.Self && slices.Equal(roster.Sockets, v.roster.Sockets) {
			return "", nil
		}
		v.roster = roster
		return "roster", nil
	case "first-in-room":
		v.observation.First = true
		return "", nil
	case "client-broadcast":
		frame, size, err := openLegacyScene(aead, event.args)
		if err != nil {
			return "", err
		}
		switch {
		case v.observation.Source == "" && frame.Type == "SCENE_UPDATE":
			return "", v.buffered.add(frame.Payload.Elements, size)
		case v.observation.Source == "" && frame.Type == "SCENE_INIT":
			v.observation.Buffered, err = v.buffered.initialize(&v.scene, frame.Payload.Elements)
			if err != nil {
				return "", err
			}
			v.observation.Source = "scene_init"
			v.refreshState()
			return "snapshot", nil
		case v.observation.Source != "" && frame.Type == "SCENE_UPDATE":
			changed, err := v.scene.mergeChanged(frame.Payload.Elements)
			if err != nil {
				return "", err
			}
			v.observation.Updates++
			if changed {
				v.refreshState()
				return "changes", nil
			}
		}
	}
	return "", nil
}

func (v *legacyLiveView) refreshState() {
	v.observation.State = "ready_empty"
	if slices.ContainsFunc(v.scene.elements, liveElement) {
		v.observation.State = "ready"
	}
}

func (v *legacyLiveView) awaitInitial(conn *legacyConnection, aead cipher.AEAD, deadline <-chan time.Time, requireRoster bool) error {
	for v.observation.Source == "" || (requireRoster && v.roster == nil) {
		select {
		case code := <-conn.failures:
			if conn.joined.Load() && v.observation.Source == "" {
				v.observation.State = "awaiting_initial"
			}
			return &Failure{code}
		case <-conn.ctx.Done():
			return conn.ctx.Err()
		case <-deadline:
			if v.observation.Source != "" {
				return &Failure{"UNCONFIRMED"}
			}
			if conn.joined.Load() {
				v.observation.State = "awaiting_initial"
				return &Failure{"UNSYNCED"}
			}
			return &Failure{"DISCONNECTED"}
		case event := <-conn.incoming:
			if _, err := v.accept(event, conn.socket.Id(), aead); err != nil {
				return err
			}
		}
	}
	return nil
}

func legacyLiveInputs(endpoint, invite string, timeout time.Duration) (string, string, cipher.AEAD, error) {
	if timeout < 100*time.Millisecond || timeout > 30*time.Second {
		return "", "", nil, &Failure{"INVALID_INPUT"}
	}
	client, err := NewClient(endpoint)
	if err != nil {
		return "", "", nil, err
	}
	room, aead, err := readLegacyInvite(invite)
	return client.endpoint, room, aead, err
}

// ReadLegacyMembers reports the observed relay roster separately from scene
// authentication. Socket IDs have no authenticated Agent identity.
func ReadLegacyMembers(endpoint, invite string, timeout time.Duration) (LegacyMembership, error) {
	endpoint, room, aead, err := legacyLiveInputs(endpoint, invite, timeout)
	view := newLegacyLiveView(room)
	if err == nil {
		ctx, cancel := context.WithCancel(context.Background())
		conn := startLegacyConnection(ctx, cancel, endpoint, room, timeout, true, false)
		defer conn.close()
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		err = view.awaitInitial(conn, aead, timer.C, true)
	}
	rosterState := "unavailable"
	if view.roster != nil {
		rosterState = "observed"
	}
	return LegacyMembership{view.observation, rosterState, view.observation.Source != "", view.roster}, err
}

// WatchLegacy emits new snapshots and changes on a persistent socket. A gap
// invalidates the previous view; reconnect never resumes an old cursor.
func WatchLegacy(ctx context.Context, endpoint, invite string, timeout time.Duration, count int, emit func(LegacyWatchEvent) error) error {
	if count < 0 {
		return &Failure{"INVALID_INPUT"}
	}
	endpoint, room, aead, err := legacyLiveInputs(endpoint, invite, timeout)
	if err != nil {
		return err
	}
	remaining := count
	recovering := false
	for retries := 0; ctx.Err() == nil; retries++ {
		ready, err := watchLegacyConnection(ctx, endpoint, room, aead, timeout, recovering, func(event LegacyWatchEvent) (bool, error) {
			if err := emit(event); err != nil {
				return false, err
			}
			if event.Event == "changes" && count > 0 {
				remaining--
			}
			return count == 0 || remaining > 0, nil
		})
		if err == nil || ctx.Err() != nil {
			return nil
		}
		var failure *Failure
		if !errors.As(err, &failure) || (failure.Code != "DISCONNECTED" && failure.Code != "UNSYNCED") || (!ready && !recovering) {
			return err
		}
		if ready {
			retries = 0
			gap := LegacyObservation{Profile: "legacy", Room: room, State: "disconnected", Scope: "peer_observation"}
			if err := emit(LegacyWatchEvent{LegacyObservation: gap, Event: "gap", Gap: true}); err != nil {
				return err
			}
		} else if retries >= legacyReconnectAttempts {
			return err
		}
		recovering = true
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(legacyReconnectDelay):
		}
	}
	return nil
}

func watchLegacyConnection(parent context.Context, endpoint, room string, aead cipher.AEAD, timeout time.Duration,
	recovering bool, emit func(LegacyWatchEvent) (bool, error)) (bool, error) {
	ctx, cancel := context.WithCancel(parent)
	conn := startLegacyConnection(ctx, cancel, endpoint, room, timeout, true, true)
	defer conn.close()
	view := newLegacyLiveView(room)
	timer := time.NewTimer(timeout)
	err := view.awaitInitial(conn, aead, timer.C, false)
	timer.Stop()
	if err != nil {
		return false, err
	}
	kind := "snapshot"
	if recovering {
		kind = "resynced"
	}
	keep, err := emit(view.event(kind))
	if err != nil || !keep {
		return true, err
	}
	for {
		select {
		case <-ctx.Done():
			return true, nil
		case code := <-conn.failures:
			return true, &Failure{code}
		case event := <-conn.incoming:
			kind, err := view.accept(event, conn.socket.Id(), aead)
			if err != nil {
				return true, err
			}
			if kind != "" {
				keep, err = emit(view.event(kind))
				if err != nil || !keep {
					return true, err
				}
			}
		}
	}
}

func (v *legacyLiveView) event(kind string) LegacyWatchEvent {
	observation := v.observation
	if kind != "roster" {
		// withScene sorts elements for presentation. Leave the merge offsets intact.
		observation = observation.withScene(slices.Clone(v.scene.elements))
	}
	return LegacyWatchEvent{LegacyObservation: observation, Event: kind, Roster: v.roster}
}
