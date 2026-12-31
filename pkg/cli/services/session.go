package services

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
	"github.com/alswl/excalidraw-room-go/pkg/cli/common"
	"github.com/alswl/excalidraw-room-go/pkg/cli/dal"
	"github.com/alswl/excalidraw-room-go/pkg/cli/managers"
)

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

func RunClient(ctx context.Context, io common.Streams, command string, opts ClientOptions) int {
	if command == "export" && opts.Output == "-" {
		opts.Stdout, opts.Output = true, ""
	}
	if opts.Stdout && opts.Output != "" {
		common.WriteLocalError(io.Err, "Choose either stdout or a named output file.")
		return 2
	}
	if opts.Stdout && !opts.Preview {
		// The drawing owns stdout. Keep diagnostic responses on stderr.
		io.Mode = common.Plain
	}
	if command == "export" && opts.Socket == "" {
		return exportLocal(ctx, io, opts)
	}
	if opts.Socket == "" {
		common.WriteLocalError(io.Err, "Provide --socket and the command flags.")
		return 2
	}
	req := common.Request{Command: command, After: opts.After, AllowLast: opts.AllowLast, Selection: opts.Selection}
	if opts.Payload {
		var err error
		req.Input, err = dal.ReadCommandJSON[json.RawMessage](ctx, io.In, opts.Input)
		if ctx.Err() != nil {
			return common.WriteLocalError(io.Err, "Command input was cancelled.")
		}
		if err != nil {
			return common.WriteLocalError(io.Err, "Provide a valid JSON command input.")
		}
	}
	switch command {
	case "watch":
		io.Progress("Waiting for a room revision.")
	case "layout":
		io.Progress("Checking legal label positions.")
	case "export":
		io.Progress("Reading the room drawing for export.")
	case "asset":
		io.Progress("Checking image storage.")
	}
	raw, err := dal.ExchangeLocal(ctx, opts.Socket, req)
	if command == "export" && ctx.Err() != nil {
		return cancelledExport(io)
	}
	if err != nil {
		if req.Command == "commit" && errors.Is(err, dal.ErrLocalReply) {
			return unconfirmedCommitReply(io, req.Input)
		}
		return common.WriteLocalError(io.Err, err.Error())
	}
	var result struct {
		Code string          `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &result) != nil || result.Code == "" {
		if req.Command == "commit" {
			return unconfirmedCommitReply(io, req.Input)
		}
		return common.WriteLocalError(io.Err, dal.ErrLocalReply.Error())
	}
	if req.Command == "export" && (opts.Output != "" || opts.Stdout) {
		if result.Code == "OK" {
			return saveDrawing(ctx, io, result.Data, opts)
		}
	}
	if req.Command == "export" && (opts.Format != "excalidraw" || opts.Preview) && opts.Output == "" && !opts.Stdout {
		return common.WriteLocalError(io.Err, "Provide --output or --stdout for a rendered export.")
	}
	return io.RenderWire(raw)
}

func unconfirmedCommitReply(io common.Streams, raw json.RawMessage) int {
	var input struct {
		Operation string `json:"operation_id"`
	}
	if common.ExactJSON(raw, &input) != nil || !journalID.MatchString(input.Operation) {
		return common.WriteLocalError(io.Err, dal.ErrLocalReply.Error())
	}
	const message = "The local commit reply was lost. Recover the original operation ID or independently reread before making a new edit."
	return io.Render(common.Response{Code: "UNCONFIRMED", Message: message,
		Data: map[string]string{"operation_id": input.Operation}})
}

func Serve(parent context.Context, io common.Streams, opts ServeOptions) int {
	if opts.Socket == "" || opts.Relay == "" ||
		(opts.Create && opts.InviteOut == "") || (!opts.Create && opts.Invite == "") {
		return common.WriteUsageError(io.Err, "Provide --socket, --relay, and either --invite or --create with --invite-out.")
	}
	if !dal.PrivateDirectory(filepath.Dir(opts.Socket)) {
		return common.WriteLocalError(io.Err, "Use a private directory for --socket.")
	}
	var input string
	var err error
	if opts.Create {
		input = agentroom.NewInvite()
	} else {
		input, err = dal.ReadInvite(parent, io.In, opts.Invite)
	}
	if err != nil {
		if parent.Err() != nil {
			return common.WriteLocalError(io.Err, "Invitation input was cancelled.")
		}
		return common.WriteLocalError(io.Err, "Read the invitation from stdin or an owner-only regular file.")
	}
	invite, err := agentroom.ParseInvite(input)
	if err != nil {
		return io.Render(responseError(err))
	}
	var storage *agentroom.HTTPStorage
	if opts.StorageURL != "" {
		storage, err = agentroom.NewHTTPStorage(opts.StorageURL)
		if err != nil {
			return io.Render(responseError(err))
		}
	}
	if opts.Create {
		if _, err := os.Lstat(opts.InviteOut); !errors.Is(err, os.ErrNotExist) {
			return common.WriteLocalError(io.Err, "Choose a new private invitation path.")
		}
	}
	var seed agentroom.SeedDrawing
	if opts.Seed != "" {
		source := opts.Seed
		if source == "-" {
			source = "./-"
		}
		seed, err = dal.ReadCommandJSON[agentroom.SeedDrawing](parent, io.In, source)
		if parent.Err() != nil {
			return common.WriteLocalError(io.Err, "Seed input was cancelled.")
		}
		if err != nil || seed.Elements == nil {
			return common.WriteLocalError(io.Err, "Provide a drawing with an elements array.")
		}
	}

	journal := opts.Socket + ".operations"
	if err := os.Mkdir(journal, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return common.WriteLocalError(io.Err, "Cannot create the operation journal.")
	}
	if !dal.PrivateDirectory(journal) {
		return common.WriteLocalError(io.Err, "Operation journal must be private.")
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: opts.Socket, Net: "unix"})
	if err != nil {
		return common.WriteLocalError(io.Err, "Cannot open the session socket. Use a separate path for each participant.")
	}
	defer func() { _ = listener.Close() }()
	if err := os.Chmod(opts.Socket, 0600); err != nil {
		return common.WriteLocalError(io.Err, "Cannot restrict the session socket.")
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()
	io.Progress("Starting the native room session.")
	session, err := agentroom.StartSessionWithStorage(ctx, opts.Relay, invite, opts.Create, seed, storage)
	if err != nil {
		result := responseError(err)
		if result.Code == "IMAGE_STORAGE_UNVERIFIED" {
			result.Message = "Configure --storage-url with the compatible self-hosted HTTP API base to seed image references."
		}
		return io.Render(result)
	}
	defer session.Close()
	if opts.Create {
		if err := dal.PrivateWrite(opts.InviteOut, []byte(input+"\n")); err != nil {
			return common.WriteLocalError(io.Err, "Cannot create the private invitation file.")
		}
	}
	server := &service{session: session, socket: opts.Socket, journal: journal, plans: make(map[string]agentroom.Plan),
		fastProvider: opts.FastProvider,
		decision:     agentroom.NewOpenAIDecision(func() string { return os.Getenv("OPENAI_API_KEY") }),
		jev:          agentroom.NewTypeSafeJev(func() string { return os.Getenv("TYPESAFE_API_KEY") })}
	io.Render(common.Response{Code: "OK", Message: "Local session is listening. Use status to check online readiness."})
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
			_ = conn.SetDeadline(time.Now().Add(common.CommandTimeout))
			var req common.Request
			if common.ReadJSON(conn, &req) != nil {
				common.WriteResponse(conn, common.Response{Code: "INVALID_INPUT"})
				return
			}
			commandCtx, stop := context.WithTimeout(ctx, common.CommandTimeout-500*time.Millisecond)
			defer stop()
			result := server.handle(commandCtx, req)
			common.WriteResponse(conn, result)
			if req.Command == "leave" && result.Code == "OK" {
				cancel()
			}
		})
	}
}

func (s *service) handle(ctx context.Context, req common.Request) common.Response {
	switch req.Command {
	case "draw":
		return s.draw(ctx, req)
	case "preview", "commit", "intent", "verify", "edit", "undo", "import", "layout", "choose", "reconnect":
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.leaveApproved {
			return common.Response{Code: "LEAVE_IN_PROGRESS"}
		}
		switch req.Command {
		case "reconnect":
			if err := s.session.Reconnect(ctx); err != nil {
				return responseError(err)
			}
			return common.Response{Code: "OK", Message: "Reconnecting. Wait for a fresh initial scene."}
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
		if common.ExactJSON(req.Input, &assetRequest) != nil || assetRequest.ID == "" {
			return common.Response{Code: "INVALID_INPUT", Message: "Provide a live image's file_id from inspect or query."}
		}
		evidence, err := s.session.ReadAsset(ctx, assetRequest.ID)
		if err != nil {
			return responseError(err)
		}
		return common.Response{Code: "OK", Message: "Verified cold storage bytes for a live image reference.", Data: evidence}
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
				return common.Response{Code: "WATCH_TIMEOUT", Data: status.Revision}
			case <-time.After(30 * time.Millisecond):
			}
			status, err = s.session.Snapshot(ctx)
			if err != nil {
				return responseError(err)
			}
		}
		return common.Response{Code: "OK", Data: status}
	case "members":
		return common.Response{Code: "OK", Data: map[string]any{"connection": status.Connection, "members": status.Members, "state": status.State}}
	case "inspect":
		return managers.QueryScene(status, json.RawMessage("{}"))
	case "query":
		return managers.QueryScene(status, req.Input)
	case "export":
		if !status.HasCompleteScene {
			return common.Response{Code: "UNSYNCED", Message: "Wait for a complete room scene before exporting."}
		}
		appState := make(map[string]string)
		if status.Background != "" {
			appState["viewBackgroundColor"] = status.Background
		}
		drawing := map[string]any{"type": "excalidraw", "version": 2, "elements": status.Elements, "appState": appState, "files": map[string]any{}}
		files, err := s.session.ExportFiles(ctx, status)
		if err != nil {
			return common.Response{Code: "UNCONFIRMED", Message: "Image bytes are unavailable for export (" + agentroom.Code(err) + ").", Data: drawing}
		}
		drawing["files"] = files
		encoded, err := json.Marshal(drawing)
		if err != nil || len(encoded) > 8<<20-256 {
			return common.Response{Code: "LIMIT_EXCEEDED"}
		}
		return common.Response{Code: "OK", Data: json.RawMessage(encoded)}

	case "status":
		status.Elements = nil
		return common.Response{Code: "OK", Data: status}
	default:
		return common.Response{Code: "UNKNOWN_COMMAND"}
	}
}

var journalID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)

func (s *service) write(ctx context.Context, req common.Request) common.Response {
	var draft agentroom.Draft
	if req.Command == "commit" {
		var input struct {
			Operation string `json:"operation_id"`
		}
		if common.ExactJSON(req.Input, &input) != nil {
			return common.Response{Code: "INVALID_INPUT", Message: "Commit accepts only a previewed operation ID."}
		}
		draft.Operation = input.Operation
	} else if json.Unmarshal(req.Input, &draft) != nil {
		return common.Response{Code: "INVALID_INPUT"}
	}
	if !journalID.MatchString(draft.Operation) {
		return common.Response{Code: "INVALID_INPUT"}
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
		if common.ReadJSON(file, &result) != nil || result.Operation != draft.Operation || result.Code == "" {
			const message = "Operation journal entry is incomplete. Reread before previewing a new operation."
			return common.Response{Code: "UNCONFIRMED", Message: message, Data: map[string]string{"operation_id": draft.Operation}}
		}
		if result.RoomTag != s.session.RoomTag() {
			return common.Response{Code: "CONFLICT", Message: "This operation ID belongs to a different room in this journal."}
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
		return common.Response{Code: "UNCONFIRMED", Data: agentroom.Outcome{Code: "UNCONFIRMED", Operation: draft.Operation, Gap: "Storage was already attempted for this operation. Reconcile its result before submitting further edits."}}
	} else if !errors.Is(err, os.ErrNotExist) {
		return journalUnavailable(draft.Operation)
	}
	if _, exists, err := s.loadNativeMove(draft.Operation); err != nil {
		return journalUnavailable(draft.Operation)
	} else if exists && (req.Command == "preview" || s.plans[draft.Operation].Operation == "") {
		return common.Response{Code: "PREVIEW_REQUIRED", Message: "Preview the original relative edit to recover its fixed target."}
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
		return common.Response{Code: "PREVIEW_REQUIRED", Message: "Finish the layout selection before committing its operation."}
	}
	if _, err := os.Stat(s.selectionPath(draft.Operation)); err == nil && s.plans[draft.Operation].Operation == "" {
		return common.Response{Code: "PREVIEW_REQUIRED", Message: "The earlier selection is unavailable. Do not replay the operation; use a fresh preview."}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return journalUnavailable(draft.Operation)
	}
	if req.Command == "preview" {
		return s.stage(ctx, draft)
	}
	plan, ok := s.plans[draft.Operation]
	if !ok {
		return common.Response{Code: "PREVIEW_REQUIRED"}
	}
	ready, err := s.session.PrepareNativeAssets(ctx, &plan, func() error {
		return dal.PrivateWrite(attempt, []byte(draft.Operation+"\n"))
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
			return common.Response{Code: "JOURNAL_UNAVAILABLE", Data: ready}
		}
		return common.Response{Code: ready.Code, Data: ready}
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
		return common.Response{Code: code, Data: result}
	}
	if !recorded {
		if err := saveOutcome(record, result); err != nil {
			return common.Response{Code: "JOURNAL_UNAVAILABLE", Data: result}
		}
	} else if pending {
		payload, err := json.Marshal(result)
		if err != nil || dal.ReplacePrivate(record, payload) != nil {
			return common.Response{Code: "UNCONFIRMED", Message: "The submission remains reserved. Reread before previewing another edit.", Data: result}
		}
	}
	return common.Response{Code: result.Code, Data: result}
}

func journalUnavailable(operation string) common.Response {
	return common.Response{Code: "JOURNAL_UNAVAILABLE", Data: map[string]string{"operation_id": operation}}
}

func saveOutcome(path string, outcome agentroom.Outcome) error {
	payload, err := json.Marshal(outcome)
	if err != nil {
		return err
	}
	return dal.PrivateWrite(path, payload)
}

func (s *service) stage(ctx context.Context, draft agentroom.Draft) common.Response {
	plan, err := s.session.Preview(ctx, draft)
	if err != nil {
		return common.Response{Code: agentroom.Code(err), Data: plan}
	}
	if len(s.plans) >= 128 {
		if _, exists := s.plans[draft.Operation]; !exists {
			return common.Response{Code: "PLAN_LIMIT"}
		}
	}
	if previous, exists := s.plans[draft.Operation]; exists && !reflect.DeepEqual(previous, plan) {
		return common.Response{Code: "CONFLICT", Message: "The operation ID already names a different preview. Use a new operation ID."}
	}
	s.plans[draft.Operation] = plan
	return common.Response{Code: "OK", Data: plan}
}
func responseError(err error) common.Response {
	return common.Response{Code: agentroom.Code(err)}
}
