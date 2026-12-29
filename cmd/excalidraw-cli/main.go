// Command excalidraw-cli provides a pure Agent collaboration client.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"slices"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
	"github.com/alswl/excalidraw-room-go/pkg/version"
)

type response map[string]any

func main() {
	result, err := run(os.Args[1:])
	if result == nil {
		result = response{}
	}
	result["protocol"] = agentroom.Protocol
	code := 0
	if err != nil {
		var failure *agentroom.Failure
		if errors.As(err, &failure) {
			result["code"] = failure.Code
			code = exitCode(failure.Code)
			if code == 5 {
				result["action"] = "Read the current scene and check the affected elements before making a new request."
			}
		} else if conflict := agentroom.AsConflict(err); conflict != nil {
			result["code"] = "CONFLICT"
			result["conflict"] = conflict
			result["action"] = "Read the current scene and recheck the target and its dependencies."
			code = 5
		} else {
			result["code"] = "IO_ERROR"
			code = 7
		}
	}
	if json.NewEncoder(os.Stdout).Encode(result) != nil {
		os.Exit(7)
	}
	os.Exit(code)
}

func exitCode(code string) int {
	switch code {
	case "INVALID_INPUT", "REQUEST_ID_REUSED", "CONFIRMATION_REQUIRED", "NO_UNDO":
		return 2
	case "UNSYNCED", "DISCONNECTED", "UNSUPPORTED_PROFILE", "RESOURCE_UNAVAILABLE", "SESSION_EXPIRED", "SESSION_LEFT":
		return 3
	case "KEY_REJECTED", "ACCESS_DENIED":
		return 4
	case "CONFLICT", "TOMBSTONED", "HEAD_MOVED":
		return 5
	case "UNCONFIRMED":
		return 6
	default:
		return 7
	}
}

const usage = `excalidraw-cli version
excalidraw-cli room create --server URL --create-token-file PATH --invite-out PATH [--seed PATH]
excalidraw-cli room join --server URL --invite-file PATH [--session-out PATH]
excalidraw-cli room status|members --server URL --invite-file PATH
excalidraw-cli room reconnect --server URL --invite-file PATH --session-file PATH [--request-id ID]
excalidraw-cli room leave --server URL --invite-file PATH --session-file PATH
excalidraw-cli room watch --server URL --invite-file PATH --session-file PATH [--count N]
excalidraw-cli session serve --server URL --invite-file PATH --session-file PATH [--count N]
excalidraw-cli scene list --server URL --invite-file PATH
excalidraw-cli scene get --server URL --invite-file PATH --id ID [--include-deleted]
excalidraw-cli scene query --server URL --invite-file PATH --region X1,Y1,X2,Y2 [--include-deleted]
excalidraw-cli scene apply --server URL --invite-file PATH --input PATH [--dry-run | --confirm room [--history PATH]]
excalidraw-cli scene undo --server URL --invite-file PATH --history PATH --id ID --confirm room
excalidraw-cli scene import --server URL --invite-file PATH --input PATH --id ID [--replace] [--dry-run | --confirm TOKEN]
excalidraw-cli scene export --server URL --invite-file PATH --output PATH [--format excalidraw|png|svg]
excalidraw-cli asset add --server URL --invite-file PATH --id REQUEST --input PATH [--dry-run | --confirm room]
excalidraw-cli asset get --server URL --invite-file PATH --id FILE --output PATH
excalidraw-cli request status --server URL --invite-file PATH --id ID`

func run(args []string) (response, error) {
	if len(args) == 0 || (len(args) == 1 && (args[0] == "--help" || args[0] == "help")) {
		return response{"code": "OK", "usage": usage}, nil
	}
	if len(args) == 1 && (args[0] == "version" || args[0] == "--version") {
		return response{"code": "OK", "version": version.Version, "commit": version.Commit}, nil
	}
	if len(args) < 2 {
		return invalid()
	}
	command := args[0] + " " + args[1]
	options := flag.NewFlagSet(command, flag.ContinueOnError)
	options.SetOutput(io.Discard)
	endpoint := options.String("server", "", "")
	if command == "room create" {
		token := options.String("create-token-file", "", "")
		invite := options.String("invite-out", "", "")
		seed := options.String("seed", "", "")
		if options.Parse(args[2:]) != nil || options.NArg() != 0 || *token == "" || *invite == "" {
			return invalid()
		}
		return createRoom(*endpoint, *token, *invite, *seed)
	}
	invitePath := options.String("invite-file", "", "")
	switch command {
	case "scene get", "scene query":
		var id, region string
		if command == "scene get" {
			options.StringVar(&id, "id", "", "")
		} else {
			options.StringVar(&region, "region", "", "")
		}
		deleted := options.Bool("include-deleted", false, "")
		if options.Parse(args[2:]) != nil || options.NArg() != 0 || (id == "" && region == "") {
			return invalid()
		}
		return inspectScene(*endpoint, *invitePath, id, region, *deleted)
	case "asset add":
		request := options.String("id", "", "")
		input := options.String("input", "", "")
		dryRun := options.Bool("dry-run", false, "")
		confirm := options.String("confirm", "", "")
		if options.Parse(args[2:]) != nil || options.NArg() != 0 || *request == "" || *input == "" ||
			(*dryRun && *confirm != "") || (!*dryRun && *confirm != "room") {
			return invalid()
		}
		return addAsset(*endpoint, *invitePath, *request, *input, *dryRun)
	case "asset get":
		id := options.String("id", "", "")
		output := options.String("output", "", "")
		if options.Parse(args[2:]) != nil || options.NArg() != 0 || *id == "" || *output == "" {
			return invalid()
		}
		return getAsset(*endpoint, *invitePath, *id, *output)
	case "room join":
		session := options.String("session-out", "", "")
		if options.Parse(args[2:]) != nil || options.NArg() != 0 {
			return invalid()
		}
		if *session == "" {
			return read(*endpoint, *invitePath, command, "")
		}
		return sessionCommand(*endpoint, *invitePath, *session, "join", "", 0)
	case "room members":
		if options.Parse(args[2:]) != nil || options.NArg() != 0 {
			return invalid()
		}
		return sessionCommand(*endpoint, *invitePath, "", "members", "", 0)
	case "room reconnect", "room leave", "room watch", "session serve":
		session := options.String("session-file", "", "")
		request := options.String("request-id", "", "")
		count := options.Int("count", 0, "")
		action := command[len("room "):]
		if command == "session serve" {
			action = "watch"
		}
		if options.Parse(args[2:]) != nil || options.NArg() != 0 || *session == "" || *count < 0 ||
			(*request != "" && action != "reconnect") || (*count > 0 && action != "watch") {
			return invalid()
		}
		return sessionCommand(*endpoint, *invitePath, *session, action, *request, *count)
	case "scene undo":
		id := options.String("id", "", "")
		history := options.String("history", "", "")
		confirm := options.String("confirm", "", "")
		if options.Parse(args[2:]) != nil || options.NArg() != 0 || *id == "" || *history == "" || *confirm != "room" {
			return invalid()
		}
		return sceneUndo(*endpoint, *invitePath, *id, *history)
	case "scene import":
		input := options.String("input", "", "")
		id := options.String("id", "", "")
		replace := options.Bool("replace", false, "")
		dryRun := options.Bool("dry-run", false, "")
		confirm := options.String("confirm", "", "")
		if options.Parse(args[2:]) != nil || options.NArg() != 0 || *input == "" || *id == "" ||
			(*dryRun && *confirm != "") || (!*replace && !*dryRun && *confirm != "room") {
			return invalid()
		}
		request := agentroom.Import{ID: *id, Replace: *replace, Confirm: *confirm}
		return sceneImport(*endpoint, *invitePath, *input, request, *dryRun)
	case "scene export":
		output := options.String("output", "", "")
		format := options.String("format", "excalidraw", "")
		if options.Parse(args[2:]) != nil || options.NArg() != 0 || *output == "" ||
			!slices.Contains([]string{"excalidraw", "png", "svg"}, *format) {
			return invalid()
		}
		return sceneExport(*endpoint, *invitePath, *output, *format)
	case "scene apply":
		input := options.String("input", "", "")
		dryRun := options.Bool("dry-run", false, "")
		confirm := options.String("confirm", "", "")
		history := options.String("history", "", "")
		if options.Parse(args[2:]) != nil || options.NArg() != 0 || *input == "" ||
			(!*dryRun && *confirm != "room") || (*dryRun && *confirm != "") {
			return invalid()
		}
		return apply(*endpoint, *invitePath, *input, *history, *dryRun)
	case "room status", "scene list", "request status":
		var id string
		if command == "request status" {
			options.StringVar(&id, "id", "", "")
		}
		if options.Parse(args[2:]) != nil || options.NArg() != 0 || (command == "request status" && id == "") {
			return invalid()
		}
		return read(*endpoint, *invitePath, command, id)
	default:
		return invalid()
	}
}

func invalid() (response, error) { return nil, &agentroom.Failure{Code: "INVALID_INPUT"} }

func createRoom(endpoint, tokenPath, invitePath, seed string) (response, error) {
	client, err := agentroom.NewClient(endpoint)
	if err != nil {
		return nil, err
	}
	token, err := agentroom.ReadCreateToken(tokenPath)
	if err != nil {
		return nil, &agentroom.Failure{Code: "ACCESS_DENIED"}
	}
	doc := agentroom.EmptyDocument()
	if seed != "" {
		data, err := readInput(seed)
		if err != nil {
			return nil, err
		}
		doc, err = agentroom.ReadDocument(data)
		if err != nil {
			return nil, err
		}
	}
	invite := client.NewInvite()
	file, err := os.OpenFile(invitePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	writeErr := json.NewEncoder(file).Encode(invite)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	info, statErr := file.Stat()
	closeErr := file.Close()
	if err := errors.Join(writeErr, statErr, closeErr); err != nil {
		if info != nil {
			if cleanupErr := removeCreatedInvite(invitePath, info); cleanupErr != nil {
				return response{"invite_state": "retained"}, cleanupErr
			}
		}
		return nil, err
	}
	if err := client.Create(invite, token, doc); err != nil {
		var failure *agentroom.Failure
		if errors.As(err, &failure) {
			switch failure.Code {
			case "ACCESS_DENIED", "INVALID_INPUT", "CONFLICT", "LIMIT_EXCEEDED", "UNSUPPORTED_PROFILE":
				if cleanupErr := removeCreatedInvite(invitePath, info); cleanupErr != nil {
					return response{"invite_state": "retained", "create_error": failure.Code}, cleanupErr
				}
				return response{"invite_state": "rejected"}, err
			}
		}
		return response{"invite_state": "pending"}, err
	}
	result, err := read(endpoint, invitePath, "room status", "")
	if err != nil {
		return response{"invite_state": "pending"}, &agentroom.Failure{Code: "UNCONFIRMED"}
	}
	result["invite_state"] = "ready"
	return result, nil
}

func removeCreatedInvite(path string, created os.FileInfo) error {
	current, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !os.SameFile(created, current) || created.Size() != current.Size() ||
		!created.ModTime().Equal(current.ModTime()) {
		return &agentroom.Failure{Code: "CONFLICT"}
	}
	return os.Remove(path)
}

func openRoom(endpoint, invitePath string) (*agentroom.Client, agentroom.Invite, error) {
	var invite agentroom.Invite
	client, err := agentroom.NewClient(endpoint)
	if err != nil {
		return nil, invite, err
	}
	data, err := agentroom.ReadPrivate(invitePath)
	if err != nil {
		return nil, invite, &agentroom.Failure{Code: "ACCESS_DENIED"}
	}
	if agentroom.Decode(bytes.NewReader(data), &invite) != nil {
		return nil, invite, &agentroom.Failure{Code: "INVALID_INPUT"}
	}
	if err := client.ValidateInvite(invite); err != nil {
		return nil, invite, err
	}
	return client, invite, nil
}

func read(endpoint, invitePath, command, id string) (response, error) {
	client, invite, err := openRoom(endpoint, invitePath)
	if err != nil {
		return nil, err
	}
	root, doc, err := client.Read(invite)
	if err != nil {
		return nil, err
	}
	elements, err := doc.Elements()
	if err != nil {
		return nil, err
	}
	result := response{"code": "OK", "state": sceneState(elements), "revision": root.Revision, "room": invite.Room}
	switch command {
	case "scene list":
		result["document"] = doc
		result["tokens"] = agentroom.Tokens(elements)
	case "request status":
		result["request_id"] = id
		receipt, err := client.Status(invite, id)
		if err != nil {
			return result, err
		}
		result["code"] = "COMMITTED"
		result["receipt"] = receipt
	}
	return result, nil
}

func sceneState(elements []agentroom.Element) string {
	if slices.ContainsFunc(elements, func(element agentroom.Element) bool {
		return string(element["isDeleted"]) != "true"
	}) {
		return "ready"
	}
	return "ready_empty"
}

func apply(endpoint, invitePath, input, history string, dryRun bool) (response, error) {
	client, invite, err := openRoom(endpoint, invitePath)
	if err != nil {
		return nil, err
	}
	data, err := readInput(input)
	if err != nil {
		return nil, err
	}
	var batch agentroom.Batch
	if agentroom.Decode(bytes.NewReader(data), &batch) != nil {
		return invalid()
	}
	if err := batch.Validate(); err != nil {
		return nil, err
	}
	if history != "" && !dryRun {
		return trackedApply(client, invite, batch, history)
	}
	receipt, change, repeated, err := client.Apply(invite, batch, dryRun)
	return mutationResult(batch.ID, dryRun, receipt, change, repeated, err)
}

func mutationResult(id string, dryRun bool, receipt agentroom.Receipt, change agentroom.Change, repeated bool, err error) (response, error) {
	result := response{"request_id": id}
	if err != nil {
		return result, err
	}
	if dryRun {
		result["code"] = "PREVIEW"
		result["change"] = change
	} else {
		result["code"] = "COMMITTED"
		result["confirmation"] = "room"
		result["receipt"] = receipt
		result["repeated"] = repeated
		if !repeated {
			result["change"] = change
		}
	}
	return result, nil
}

func readInput(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("invalid input file")
	}
	data, err := io.ReadAll(io.LimitReader(file, agentroom.MaxBody+1))
	if len(data) > agentroom.MaxBody {
		return nil, &agentroom.Failure{Code: "LIMIT_EXCEEDED"}
	}
	return data, err
}
