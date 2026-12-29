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
	data   agentroom.UndoHistory
	actor  string
}

const maxHistoryBytes = 4 * agentroom.MaxBody

func lockHistory(path string, invite agentroom.Invite, actor string) (*history, func(), error) {
	release, err := acquireHistoryLock(path + ".lock")
	if err != nil {
		return nil, nil, err
	}
	h := &history{path: path, invite: invite, actor: actor}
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
	data, err := io.ReadAll(io.LimitReader(f, maxHistoryBytes+1))
	if err != nil || len(data) > maxHistoryBytes {
		release()
		return nil, nil, &agentroom.Failure{Code: "IO_ERROR"}
	}
	current, err := invite.OpenUndo(data)
	if err != nil {
		release()
		return nil, nil, err
	}
	if current.Actor != actor {
		release()
		return nil, nil, &agentroom.Failure{Code: "ACCESS_DENIED"}
	}
	h.data = current
	return h, release, nil
}

func (h *history) save(next agentroom.UndoHistory) error {
	if next.Confirmed == nil && next.Pending == nil {
		if err := os.Remove(h.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		h.data = next
		return nil
	}
	next.Actor = h.actor
	sealed, err := h.invite.SealUndo(next)
	if err != nil {
		return err
	}
	if len(sealed) > maxHistoryBytes {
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
	if err := os.Rename(file.Name(), h.path); err != nil {
		return err
	}
	h.data = next
	return nil
}

func (h *history) reconcile(receipt agentroom.Receipt) error {
	next := h.data
	if next.Pending == nil || next.Pending.Record.Request != receipt.ID {
		return nil
	}
	if next.Pending.Record.Matches(receipt) {
		next.Confirmed = &next.Pending.Record
	}
	next.Pending = nil
	return h.save(next)
}

func (h *history) resolve(client *agentroom.Client) error {
	if pending := h.data.Pending; pending != nil {
		receipt, found, err := client.LookupReceipt(h.invite, pending.Record.Request)
		if err != nil {
			var conflict *agentroom.RecordedConflict
			if errors.As(err, &conflict) && conflict.Digest == pending.Record.Digest {
				next := h.data
				next.Pending = nil
				return h.save(next)
			}
			return err
		}
		if found {
			return h.reconcile(receipt)
		}
	}
	return nil
}

func (h *history) result(id string, receipt agentroom.Receipt, change agentroom.Change, repeated bool, err error) (response, error) {
	if err == nil {
		if h.reconcile(receipt) != nil {
			result, _ := mutationResult(id, false, receipt, change, repeated, nil)
			result["history"] = "UNSAVED"
			return result, nil
		}
	} else if h.data.Pending != nil {
		var failure *agentroom.Failure
		var conflict *agentroom.RecordedConflict
		if (errors.As(err, &conflict) && conflict.Digest == h.data.Pending.Record.Digest) ||
			(errors.As(err, &failure) && (failure.Code == "HEAD_MOVED" || failure.Code == "REQUEST_ID_REUSED" ||
				failure.Code == "INVALID_INPUT" || failure.Code == "LIMIT_EXCEEDED")) {
			next := h.data
			next.Pending = nil
			if saveErr := h.save(next); saveErr != nil {
				return response{"request_id": id}, saveErr
			}
		}
	}
	return mutationResult(id, false, receipt, change, repeated, err)
}

func trackedApply(client *agentroom.Client, invite agentroom.Invite, batch agentroom.Batch, file string) (response, error) {
	h, release, err := lockHistory(file, invite, client.ActorID())
	if err != nil {
		return nil, err
	}
	defer release()
	if err := h.resolve(client); err != nil {
		return response{"request_id": batch.ID}, err
	}
	if h.data.Confirmed != nil {
		if err := client.CheckUndoReplay(invite, *h.data.Confirmed, batch); err != nil {
			return response{"request_id": batch.ID}, err
		}
	}
	if pending := h.data.Pending; pending != nil {
		if pending.Record.Request != batch.ID {
			return response{"request_id": pending.Record.Request}, &agentroom.Failure{Code: "UNCONFIRMED"}
		}
		if err := client.CheckUndoReplay(invite, pending.Record, batch); err != nil {
			return response{"request_id": batch.ID}, err
		}
		receipt, change, repeated, err := client.ResumeTracked(invite, *pending)
		var failure *agentroom.Failure
		if !errors.As(err, &failure) || failure.Code != "HEAD_MOVED" {
			return h.result(batch.ID, receipt, change, repeated, err)
		}
		// The exact old candidate lost CAS and cannot land after this head.
		next := h.data
		next.Pending = nil
		if err := h.save(next); err != nil {
			return nil, err
		}
	}
	receipt, change, repeated, err := client.ApplyTracked(invite, batch, func(pending agentroom.PendingUndo) error {
		next := h.data
		next.Pending = &pending
		return h.save(next)
	})
	return h.result(batch.ID, receipt, change, repeated, err)
}

func sceneUndo(endpoint, invitePath, request, file, sessionPath string) (response, error) {
	client, invite, err := openScopedRoom(endpoint, invitePath, sessionPath)
	if err != nil {
		return nil, err
	}
	h, release, err := lockHistory(file, invite, client.ActorID())
	if err != nil {
		return nil, err
	}
	defer release()
	if err := h.resolve(client); err != nil {
		return nil, err
	}
	if h.data.Pending != nil {
		return response{"request_id": h.data.Pending.Record.Request}, &agentroom.Failure{Code: "UNCONFIRMED"}
	}
	if h.data.Confirmed == nil {
		return nil, &agentroom.Failure{Code: "NO_UNDO"}
	}
	receipt, change, repeated, err := client.Undo(invite, request, *h.data.Confirmed)
	if err == nil && h.data.Confirmed.Undone != request {
		next, confirmed := h.data, *h.data.Confirmed
		confirmed.Undone = request
		next.Confirmed = &confirmed
		if err := h.save(next); err != nil {
			result, _ := mutationResult(request, false, receipt, change, repeated, nil)
			result["history"] = "UNSAVED"
			return result, nil
		}
	}
	return mutationResult(request, false, receipt, change, repeated, err)
}
