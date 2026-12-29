package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
)

type history struct {
	path   string
	invite agentroom.Invite
	record *agentroom.UndoRecord
}

func lockHistory(path string, invite agentroom.Invite) (*history, func(), error) {
	lock := path + ".lock"
	if err := os.Mkdir(lock, 0700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, nil, &agentroom.Failure{Code: "HISTORY_BUSY"}
		}
		return nil, nil, err
	}
	release := func() { _ = os.Remove(lock) }
	h := &history{path: path, invite: invite}
	entry, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return h, release, nil
	}
	if err != nil {
		release()
		return nil, nil, err
	}
	if !entry.Mode().IsRegular() || entry.Mode().Perm()&0077 != 0 {
		release()
		return nil, nil, &agentroom.Failure{Code: "ACCESS_DENIED"}
	}
	f, err := os.Open(path)
	if err != nil {
		release()
		return nil, nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !os.SameFile(entry, info) || info.Mode().Perm()&0077 != 0 {
		release()
		return nil, nil, &agentroom.Failure{Code: "ACCESS_DENIED"}
	}
	data, err := io.ReadAll(io.LimitReader(f, agentroom.MaxBody+1))
	if err != nil || len(data) > agentroom.MaxBody {
		release()
		return nil, nil, &agentroom.Failure{Code: "IO_ERROR"}
	}
	record, err := invite.OpenUndo(data)
	if err != nil {
		release()
		return nil, nil, err
	}
	h.record = &record
	return h, release, nil
}

func (h *history) save(record agentroom.UndoRecord) error {
	sealed, err := h.invite.SealUndo(record)
	if err != nil {
		return err
	}
	if len(sealed) > agentroom.MaxBody {
		return &agentroom.Failure{Code: "LIMIT_EXCEEDED"}
	}
	file, err := os.CreateTemp(filepath.Dir(h.path), ".agent-history-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, writeErr := file.Write(sealed)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), h.path)
}

func trackedApply(client *agentroom.Client, invite agentroom.Invite, batch agentroom.Batch, file string) (response, error) {
	h, release, err := lockHistory(file, invite)
	if err != nil {
		return nil, err
	}
	defer release()
	if h.record != nil {
		if err := invite.CheckUndoReplay(*h.record, batch); err != nil {
			return response{"request_id": batch.ID}, err
		}
	}
	if h.record != nil && h.record.Request != batch.ID {
		receipt, err := client.Status(invite, h.record.Request)
		if err != nil || !h.record.Matches(receipt) {
			return response{"request_id": h.record.Request}, &agentroom.Failure{Code: "UNCONFIRMED"}
		}
	}
	saved := false
	receipt, change, repeated, err := client.ApplyTracked(invite, batch, func(record agentroom.UndoRecord) error {
		if err := h.save(record); err != nil {
			return err
		}
		saved = true
		return nil
	})
	if err != nil && saved {
		var failure *agentroom.Failure
		if errors.As(err, &failure) && failure.Code != "UNCONFIRMED" {
			// A rejected proposal must leave the prior confirmed local history.
			var restoreErr error
			if h.record == nil {
				restoreErr = os.Remove(h.path)
			} else {
				restoreErr = h.save(*h.record)
			}
			if restoreErr != nil {
				return response{"request_id": batch.ID}, restoreErr
			}
		}
	}
	return mutationResult(batch.ID, false, receipt, change, repeated, err)
}

func sceneUndo(endpoint, invitePath, request, file string) (response, error) {
	client, invite, err := openRoom(endpoint, invitePath)
	if err != nil {
		return nil, err
	}
	h, release, err := lockHistory(file, invite)
	if err != nil {
		return nil, err
	}
	defer release()
	if h.record == nil {
		return nil, &agentroom.Failure{Code: "NO_UNDO"}
	}
	receipt, change, repeated, err := client.Undo(invite, request, *h.record)
	if err == nil && h.record.Undone != request {
		h.record.Undone = request
		if err := h.save(*h.record); err != nil {
			result, _ := mutationResult(request, false, receipt, change, repeated, nil)
			result["history"] = "UNSAVED"
			return result, nil
		}
	}
	return mutationResult(request, false, receipt, change, repeated, err)
}
