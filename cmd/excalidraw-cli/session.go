package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
)

const commandTimeout = 10 * time.Second

var errLocalReply = errors.New("no valid reply from the local session")

type request struct {
	Command   string          `json:"command"`
	Input     json.RawMessage `json:"input,omitempty"`
	After     uint64          `json:"after,omitempty"`
	AllowLast bool            `json:"allow_last,omitempty"`
	Selection selectionFlags  `json:"selection,omitempty"`
}

type service struct {
	session       *agentroom.Session
	socket        string
	departing     atomic.Bool
	journal       string
	mu            sync.Mutex
	leaveApproved bool
	plans         map[string]agentroom.Plan
	intentPlans   map[string]stagedIntent
	selections    map[string]*selectionJob
	decision      agentroom.DecisionAttempt
	jev           agentroom.DecisionAttempt
	fastProvider  string
}

func runClient(ctx context.Context, io commandIO, command string, opts clientOptions) int {
	if command == "export" && opts.socket == "" {
		return exportLocal(ctx, io, opts.input, opts.format, opts.output, opts.preview)
	}
	if opts.socket == "" {
		return argumentError(io.err, "Provide --socket and the command flags.")
	}
	req := request{Command: command, After: opts.after, AllowLast: opts.allowLast, Selection: opts.selection}
	if opts.payload {
		var err error
		req.Input, err = readCommandJSON[json.RawMessage](ctx, io.in, opts.input)
		if ctx.Err() != nil {
			return writeLocalError(io.err, "Command input was cancelled.")
		}
		if err != nil {
			return writeLocalError(io.err, "Provide a valid JSON command input.")
		}
	}
	raw, err := exchangeLocal(ctx, opts.socket, req)
	if err != nil {
		if req.Command == "commit" && errors.Is(err, errLocalReply) {
			return unconfirmedCommitReply(io, req.Input)
		}
		return writeLocalError(io.err, err.Error())
	}
	var result struct {
		Code string          `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &result) != nil || result.Code == "" {
		if req.Command == "commit" {
			return unconfirmedCommitReply(io, req.Input)
		}
		return writeLocalError(io.err, errLocalReply.Error())
	}
	if req.Command == "export" && opts.output != "" {
		if result.Code == "OK" {
			return saveDrawing(io, result.Data, opts.format, opts.output, opts.preview)
		}
	}
	if req.Command == "export" && (opts.format != "excalidraw" || opts.preview) && opts.output == "" {
		return writeLocalError(io.err, "Provide --output for a rendered export.")
	}
	_, _ = fmt.Fprintln(io.out, string(raw))
	return exitCode(result.Code)
}

func exchangeLocal(ctx context.Context, path string, req request) (json.RawMessage, error) {
	if !privateDirectory(filepath.Dir(path)) {
		return nil, errors.New("use a private session socket directory")
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("session socket is unavailable")
	}
	connection, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, errors.New("cannot connect to the local session")
	}
	defer func() { _ = connection.Close() }()
	defer context.AfterFunc(ctx, func() { _ = connection.Close() })()
	deadline := time.Now().Add(commandTimeout + time.Second)
	if limit, ok := ctx.Deadline(); ok && limit.Before(deadline) {
		deadline = limit
	}
	_ = connection.SetDeadline(deadline)
	if err := json.NewEncoder(connection).Encode(req); err != nil {
		return nil, errLocalReply
	}
	if err := connection.(*net.UnixConn).CloseWrite(); err != nil {
		return nil, errLocalReply
	}
	var raw json.RawMessage
	if readJSON(connection, &raw) != nil {
		return nil, errLocalReply
	}
	return raw, nil
}

func unconfirmedCommitReply(io commandIO, raw json.RawMessage) int {
	var input struct {
		Operation string `json:"operation_id"`
	}
	if exactJSON(raw, &input) != nil || !journalID.MatchString(input.Operation) {
		return writeLocalError(io.err, errLocalReply.Error())
	}
	const message = "The local commit reply was lost. Recover the original operation ID or independently reread before making a new edit."
	return writeResponse(io.out, response{Code: "UNCONFIRMED", Message: message,
		Data: map[string]string{"operation_id": input.Operation}})
}

func serve(parent context.Context, io commandIO, opts serveOptions) int {
	if opts.socket == "" || opts.relay == "" || !privateDirectory(filepath.Dir(opts.socket)) ||
		(opts.create && opts.inviteOut == "") || (!opts.create && opts.invite == "") {
		return writeLocalError(io.err, "Provide --relay, a socket in a private directory, and either --invite or --create with --invite-out.")
	}
	var input string
	var err error
	if opts.create {
		input = agentroom.NewInvite()
	} else {
		input, err = readInvite(parent, io.in, opts.invite)
	}
	if err != nil {
		if parent.Err() != nil {
			return writeLocalError(io.err, "Invitation input was cancelled.")
		}
		return writeLocalError(io.err, "Read the invitation from stdin or an owner-only regular file.")
	}
	invite, err := agentroom.ParseInvite(input)
	if err != nil {
		return writeResponse(io.out, responseError(err))
	}
	var storage *agentroom.HTTPStorage
	if opts.storageURL != "" {
		storage, err = agentroom.NewHTTPStorage(opts.storageURL)
		if err != nil {
			return writeResponse(io.out, responseError(err))
		}
	}
	if opts.create {
		if _, err := os.Lstat(opts.inviteOut); !errors.Is(err, os.ErrNotExist) {
			return writeLocalError(io.err, "Choose a new private invitation path.")
		}
	}
	var seed agentroom.SeedDrawing
	if opts.seed != "" {
		source := opts.seed
		if source == "-" {
			source = "./-"
		}
		seed, err = readCommandJSON[agentroom.SeedDrawing](parent, io.in, source)
		if parent.Err() != nil {
			return writeLocalError(io.err, "Seed input was cancelled.")
		}
		if err != nil || seed.Elements == nil {
			return writeLocalError(io.err, "Provide a drawing with an elements array.")
		}
	}

	journal := opts.socket + ".operations"
	if err := os.Mkdir(journal, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return writeLocalError(io.err, "Cannot create the operation journal.")
	}
	if !privateDirectory(journal) {
		return writeLocalError(io.err, "Operation journal must be private.")
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: opts.socket, Net: "unix"})
	if err != nil {
		return writeLocalError(io.err, "Cannot open the session socket. Use a separate path for each participant.")
	}
	defer func() { _ = listener.Close() }()
	if err := os.Chmod(opts.socket, 0600); err != nil {
		return writeLocalError(io.err, "Cannot restrict the session socket.")
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()
	session, err := agentroom.StartSessionWithStorage(ctx, opts.relay, invite, opts.create, seed, storage)
	if err != nil {
		result := responseError(err)
		if result.Code == "IMAGE_STORAGE_UNVERIFIED" {
			result.Message = "Configure --storage-url with the compatible self-hosted HTTP API base to seed image references."
		}
		return writeResponse(io.out, result)
	}
	defer session.Close()
	if opts.create {
		if err := privateWrite(opts.inviteOut, []byte(input+"\n")); err != nil {
			return writeLocalError(io.err, "Cannot create the private invitation file.")
		}
	}
	server := &service{session: session, socket: opts.socket, journal: journal, plans: make(map[string]agentroom.Plan),
		fastProvider: opts.fastProvider,
		decision:     agentroom.NewOpenAIDecision(func() string { return os.Getenv("OPENAI_API_KEY") }),
		jev:          agentroom.NewTypeSafeJev(func() string { return os.Getenv("TYPESAFE_API_KEY") })}
	writeResponse(io.out, response{Code: "OK", Message: "Local session is listening. Use status to check online readiness."})
	var clients sync.WaitGroup
	defer clients.Wait()
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			cancel()
			return 0
		}
		clients.Go(func() {
			defer func() { _ = conn.Close() }()
			_ = conn.SetDeadline(time.Now().Add(commandTimeout))
			var req request
			if readJSON(conn, &req) != nil {
				writeResponse(conn, response{Code: "INVALID_INPUT"})
				return
			}
			commandCtx, stop := context.WithTimeout(ctx, commandTimeout-500*time.Millisecond)
			defer stop()
			result := server.handle(commandCtx, req)
			writeResponse(conn, result)
			if req.Command == "leave" && result.Code == "OK" {
				cancel()
			}
		})
	}
}

func (s *service) handle(ctx context.Context, req request) response {
	switch req.Command {
	case "draw":
		return s.draw(ctx, req)
	case "preview", "commit", "intent", "verify", "edit", "undo", "import", "layout", "choose", "reconnect":
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.leaveApproved {
			return response{Code: "LEAVE_IN_PROGRESS"}
		}
		switch req.Command {
		case "reconnect":
			if err := s.session.Reconnect(ctx); err != nil {
				return responseError(err)
			}
			return response{Code: "OK", Message: "Reconnecting. Wait for a fresh initial scene."}
		case "intent":
			return s.previewIntent(ctx, req.Input)
		case "layout":
			return s.layout(ctx, req)
		case "choose":
			return s.choose(ctx, req.Input)
		case "verify":
			return s.verifyIntent(ctx, req.Input)
		case "edit", "undo", "import":
			return s.nativePreview(ctx, req)
		default:
			return s.write(ctx, req)
		}
	case "readback":
		return s.readback(ctx, req.Input)
	case "initial-handoff-proof":
		return s.initialHandoffProof(ctx, req.Input)
	case "complete-scene-proof":
		return s.completeSceneProof(ctx, req.Input)
	case "leave":
		return s.leave(ctx, req.AllowLast)
	case "asset":
		var assetRequest struct {
			ID string `json:"file_id"`
		}
		if exactJSON(req.Input, &assetRequest) != nil || assetRequest.ID == "" {
			return response{Code: "INVALID_INPUT", Message: "Provide a live image's file_id from inspect or query."}
		}
		evidence, err := s.session.ReadAsset(ctx, assetRequest.ID)
		if err != nil {
			return responseError(err)
		}
		return response{Code: "OK", Message: "Verified cold storage bytes for a live image reference.", Data: evidence}
	}
	status, err := s.session.Snapshot(ctx)
	if err != nil {
		return responseError(err)
	}
	switch req.Command {
	case "watch":
		for status.Revision <= req.After {
			select {
			case <-ctx.Done():
				return response{Code: "WATCH_TIMEOUT", Data: status.Revision}
			case <-time.After(30 * time.Millisecond):
			}
			status, err = s.session.Snapshot(ctx)
			if err != nil {
				return responseError(err)
			}
		}
		return response{Code: "OK", Data: status}
	case "members":
		return response{Code: "OK", Data: map[string]any{"connection": status.Connection, "members": status.Members, "state": status.State}}
	case "inspect":
		return queryScene(status, json.RawMessage("{}"))
	case "query":
		return queryScene(status, req.Input)
	case "export":
		if !status.HasCompleteScene {
			return response{Code: "UNSYNCED", Message: "Wait for a complete room scene before exporting."}
		}
		appState := make(map[string]string)
		if status.Background != "" {
			appState["viewBackgroundColor"] = status.Background
		}
		drawing := map[string]any{"type": "excalidraw", "version": 2, "elements": status.Elements, "appState": appState, "files": map[string]any{}}
		files, err := s.session.ExportFiles(ctx, status)
		if err != nil {
			return response{Code: "UNCONFIRMED", Message: "Image bytes are unavailable for export (" + agentroom.Code(err) + ").", Data: drawing}
		}
		drawing["files"] = files
		encoded, err := json.Marshal(drawing)
		if err != nil || len(encoded) > 8<<20-256 {
			return response{Code: "LIMIT_EXCEEDED"}
		}
		return response{Code: "OK", Data: json.RawMessage(encoded)}

	case "status":
		status.Elements = nil
		return response{Code: "OK", Data: status}
	default:
		return response{Code: "UNKNOWN_COMMAND"}
	}
}

var journalID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)

func (s *service) write(ctx context.Context, req request) response {
	var draft agentroom.Draft
	if req.Command == "commit" {
		var input struct {
			Operation string `json:"operation_id"`
		}
		if exactJSON(req.Input, &input) != nil {
			return response{Code: "INVALID_INPUT", Message: "Commit accepts only a previewed operation ID."}
		}
		draft.Operation = input.Operation
	} else if json.Unmarshal(req.Input, &draft) != nil {
		return response{Code: "INVALID_INPUT"}
	}
	if !journalID.MatchString(draft.Operation) {
		return response{Code: "INVALID_INPUT"}
	}
	intentResult, handled := s.intentWrite(ctx, req.Command, draft)
	if handled {
		return intentResult
	}
	record := filepath.Join(s.journal, draft.Operation+".json")
	if file, err := os.Open(record); err == nil {
		defer func() { _ = file.Close() }()
		if req.Command != "commit" {
			return conflictIntent("This operation ID already has a submission record.")
		}
		var result agentroom.Outcome
		if readJSON(file, &result) != nil || result.Operation != draft.Operation || result.Code == "" {
			const message = "Operation journal entry is incomplete. Reread before previewing a new operation."
			return response{Code: "UNCONFIRMED", Message: message, Data: map[string]string{"operation_id": draft.Operation}}
		}
		if result.RoomTag != s.session.RoomTag() {
			return response{Code: "CONFLICT", Message: "This operation ID belongs to a different room in this journal."}
		}
		return recoveredOperation(result)
	} else if !errors.Is(err, os.ErrNotExist) {
		return journalUnavailable(draft.Operation)
	}
	attempt := record + ".storage"
	if _, err := os.Stat(attempt); err == nil {
		if req.Command != "commit" {
			return conflictIntent("This operation ID already belongs to a storage attempt.")
		}
		return response{Code: "UNCONFIRMED", Data: agentroom.Outcome{Code: "UNCONFIRMED", Operation: draft.Operation, Gap: "Storage was already attempted for this operation. Reconcile its result before submitting further edits."}}
	} else if !errors.Is(err, os.ErrNotExist) {
		return journalUnavailable(draft.Operation)
	}
	if _, exists, err := s.loadNativeMove(draft.Operation); err != nil {
		return journalUnavailable(draft.Operation)
	} else if exists && (req.Command == "preview" || s.plans[draft.Operation].Operation == "") {
		return response{Code: "PREVIEW_REQUIRED", Message: "Preview the original relative edit to recover its fixed target."}
	}
	if job := s.selections[draft.Operation]; req.Command == "commit" && job != nil && job.State.Challenge != nil &&
		!time.Now().Before(job.State.Challenge.Deadline) {
		job.State = job.State.Answer("", time.Now())
		job.Challenge = ""
		result := s.finishSelection(ctx, job)
		if result.Code == "OK" {
			result.Code = "PREVIEW_REQUIRED"
			result.Message = "The host wait expired. Review the local fallback before committing."
		}
		return result
	}
	if job := s.selections[draft.Operation]; job != nil && (req.Command == "preview" || job.Plan == nil) {
		return response{Code: "PREVIEW_REQUIRED", Message: "Finish the layout selection before committing its operation."}
	}
	if _, err := os.Stat(s.selectionPath(draft.Operation)); err == nil && s.plans[draft.Operation].Operation == "" {
		return response{Code: "PREVIEW_REQUIRED", Message: "The earlier selection is unavailable. Do not replay the operation; use a fresh preview."}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return journalUnavailable(draft.Operation)
	}
	if req.Command == "preview" {
		return s.stage(ctx, draft)
	}
	plan, ok := s.plans[draft.Operation]
	if !ok {
		return response{Code: "PREVIEW_REQUIRED"}
	}
	ready, err := s.session.PrepareNativeAssets(ctx, &plan, func() error {
		return privateWrite(attempt, []byte(draft.Operation+"\n"))
	})
	if err != nil {
		result := responseError(err)
		ready.Code = result.Code
		result.Data = ready
		if result.Code == "IMAGE_STORAGE_UNVERIFIED" {
			result.Message = "Configure the compatible HTTP file store with --storage-url before submitting image references."
		}
		return result
	}
	if ready.Code != "OK" {
		delete(s.plans, draft.Operation)
		delete(s.selections, draft.Operation)
		if err := saveOutcome(record, ready); err != nil {
			return response{Code: "JOURNAL_UNAVAILABLE", Data: ready}
		}
		return response{Code: ready.Code, Data: ready}
	}
	recorded, pending, reserveFailed := false, false, false
	result, err := s.session.Commit(ctx, plan, func(outcome agentroom.Outcome) error {
		err := saveOutcome(record, outcome)
		recorded = err == nil
		reserveFailed = err != nil
		pending = recorded && outcome.QueuePending
		return err
	})
	delete(s.plans, draft.Operation)
	delete(s.selections, draft.Operation)
	if err != nil {
		code := agentroom.Code(err)
		if reserveFailed {
			code = "JOURNAL_UNAVAILABLE"
		}
		return response{Code: code, Data: result}
	}
	if !recorded {
		if err := saveOutcome(record, result); err != nil {
			return response{Code: "JOURNAL_UNAVAILABLE", Data: result}
		}
	} else if pending {
		payload, err := json.Marshal(result)
		if err != nil || replacePrivate(record, payload) != nil {
			return response{Code: "UNCONFIRMED", Message: "The submission remains reserved. Reread before previewing another edit.", Data: result}
		}
	}
	return response{Code: result.Code, Data: result}
}

func journalUnavailable(operation string) response {
	return response{Code: "JOURNAL_UNAVAILABLE", Data: map[string]string{"operation_id": operation}}
}

func replacePrivate(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".operation-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, err = file.Write(data)
	if err = errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func saveOutcome(path string, outcome agentroom.Outcome) error {
	payload, err := json.Marshal(outcome)
	if err != nil {
		return err
	}
	return privateWrite(path, payload)
}

func privateDirectory(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir() && info.Mode().Perm()&0077 == 0
}

func privateWrite(path string, payload []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	written := false
	defer func() {
		if !written {
			_ = os.Remove(path)
		}
	}()
	_, err = file.Write(payload)
	err = errors.Join(err, file.Sync(), file.Close())
	written = err == nil
	return err
}

func (s *service) stage(ctx context.Context, draft agentroom.Draft) response {
	plan, err := s.session.Preview(ctx, draft)
	if err != nil {
		return response{Code: agentroom.Code(err), Data: plan}
	}
	if len(s.plans) >= 128 {
		if _, exists := s.plans[draft.Operation]; !exists {
			return response{Code: "PLAN_LIMIT"}
		}
	}
	if previous, exists := s.plans[draft.Operation]; exists && !reflect.DeepEqual(previous, plan) {
		return response{Code: "CONFLICT", Message: "The operation ID already names a different preview. Use a new operation ID."}
	}
	s.plans[draft.Operation] = plan
	return response{Code: "OK", Data: plan}
}
