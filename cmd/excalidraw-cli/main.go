// Command excalidraw-cli provides Agent room collaboration and legacy observation.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
	"github.com/alswl/excalidraw-room-go/pkg/version"
)

type response map[string]any

func main() {
	os.Exit(execute(os.Args[1:]))
}

func execute(args []string) int {
	output := &cliOutput{encoder: json.NewEncoder(os.Stdout)}
	defer output.close()
	result, err := run(args, output)
	if help, ok := result["usage"].(string); ok && err == nil {
		if _, err := fmt.Fprint(os.Stdout, help); err != nil {
			return 7
		}
		return 0
	}
	var diagnostic *argumentError
	if errors.As(err, &diagnostic) {
		fmt.Fprintln(os.Stderr, diagnostic)
	}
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
			var decision *agentroom.RecordedConflict
			if errors.As(err, &decision) {
				result["decision"] = "rejected"
				result["checked_revision"] = decision.Revision
			}
		} else {
			result["code"] = "IO_ERROR"
			code = 7
		}
	}
	if output.finish(result) != nil {
		return 7
	}
	return code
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
excalidraw-cli room join --legacy --server URL --invite-file PATH [--timeout DURATION]
excalidraw-cli room status --server URL --invite-file PATH
excalidraw-cli room members --server URL --invite-file PATH
excalidraw-cli room members --legacy --server URL --invite-file PATH [--timeout DURATION]
excalidraw-cli room reconnect --server URL --invite-file PATH --session-file PATH [--request-id ID [--request-scope room|actor]]
excalidraw-cli room leave --server URL --invite-file PATH --session-file PATH
excalidraw-cli room watch --server URL --invite-file PATH --session-file PATH [--count N]
excalidraw-cli room watch --legacy --server URL --invite-file PATH [--timeout DURATION] [--count N]
excalidraw-cli session serve --server URL --invite-file PATH --session-file PATH [--count N]
excalidraw-cli scene list --server URL --invite-file PATH
excalidraw-cli scene list --legacy --server URL --invite-file PATH [--timeout DURATION] [--updates N]
excalidraw-cli scene list --legacy --source storage --storage-origin URL --invite-file PATH [--timeout DURATION]
excalidraw-cli scene get --server URL --invite-file PATH --id ID [--include-deleted]
excalidraw-cli scene get --legacy --server URL --invite-file PATH --id ID [--include-deleted] [--timeout DURATION] [--updates N]
excalidraw-cli scene get --legacy --source storage --storage-origin URL --invite-file PATH --id ID [--include-deleted] [--timeout DURATION]
excalidraw-cli scene query --server URL --invite-file PATH --region X1,Y1,X2,Y2 [--include-deleted]
excalidraw-cli scene apply --server URL --invite-file PATH --input PATH [--session-file PATH] [--dry-run | --confirm room [--history PATH]]
excalidraw-cli scene apply --server URL --invite-file PATH --input PATH [--session-file PATH] --confirm browser --browser-target TARGET [--timeout DURATION] [--history PATH]
excalidraw-cli scene apply --legacy --server URL --invite-file PATH --input PATH [--dry-run | --confirm peer --attempt-dir DIR] [--storage-origin URL] [--timeout DURATION]
excalidraw-cli scene undo --server URL --invite-file PATH --history PATH --id ID --confirm room [--session-file PATH]
excalidraw-cli scene import --server URL --invite-file PATH --input PATH --id ID (--dry-run | --confirm room)
excalidraw-cli scene import --server URL --invite-file PATH --input PATH --id ID --replace (--dry-run | --confirm TOKEN)
excalidraw-cli scene export --server URL --invite-file PATH --output PATH [--format excalidraw|png|svg]
excalidraw-cli scene export --legacy --server URL --invite-file PATH --output PATH [--format excalidraw] [--storage-origin URL] [--timeout DURATION]
excalidraw-cli scene export --legacy --source storage --storage-origin URL --invite-file PATH --output PATH [--timeout DURATION]
excalidraw-cli asset add --server URL --invite-file PATH --id REQUEST --input PATH [--dry-run | --confirm room]
excalidraw-cli asset add --legacy --server URL --invite-file PATH --storage-origin URL --id REQUEST --input PATH --confirm storage --attempt-dir DIR
excalidraw-cli asset get --server URL --invite-file PATH --id FILE --output PATH
excalidraw-cli asset get --legacy --server URL --invite-file PATH --storage-origin URL --id FILE --output PATH
excalidraw-cli asset get --legacy --source storage --storage-origin URL --invite-file PATH --id FILE --output PATH [--timeout DURATION]
excalidraw-cli request status --server URL --invite-file PATH --id ID [--session-file PATH] [--browser-target TARGET [--timeout DURATION]]`

func run(args []string, stdout *cliOutput) (result response, err error) {
	var topic, diagnostic string
	var parseErr error
	defer func() {
		switch {
		case errors.Is(parseErr, flag.ErrHelp):
			result, err = helpResponse(topic), nil
		case err != nil && (diagnostic != "" || errors.Is(err, invalidInput)):
			if diagnostic == "" {
				diagnostic = argumentDiagnostic(parseErr)
			}
			err = &argumentError{topic: topic, message: diagnostic, cause: err}
		}
	}()

	if len(args) == 0 || (len(args) == 1 && helpFlag(args[0])) {
		return helpResponse(""), nil
	}
	if args[0] == "help" {
		requested := strings.Join(args[1:], " ")
		if requested != "" && (len(args) > 3 || !knownHelpTopic(requested)) {
			return invalid()
		}
		return helpResponse(requested), nil
	}
	if len(args) == 1 && (args[0] == "version" || args[0] == "--version") {
		return response{"code": "OK", "version": version.Version, "commit": version.Commit}, nil
	}
	if len(args) < 2 {
		return invalid()
	}
	if len(args) == 2 && helpFlag(args[1]) && knownHelpTopic(args[0]) {
		return helpResponse(args[0]), nil
	}
	command := args[0] + " " + args[1]
	if knownHelpTopic(command) {
		topic = command
	}
	options := flag.NewFlagSet(command, flag.ContinueOnError)
	options.SetOutput(io.Discard)
	endpoint := options.String("server", "", "")
	var legacy bool
	source := "peer"
	var storageOrigin string
	parse := func() bool {
		parseErr = options.Parse(args[2:])
		if parseErr != nil || options.NArg() != 0 {
			return false
		}
		if flagProvided(options, "storage-origin") && agentroom.ValidateEndpoint(storageOrigin) != nil {
			diagnostic = "Invalid --storage-origin. Use HTTPS or literal loopback HTTP."
		}
		if legacy && source == "storage" {
			return true
		}
		if *endpoint == "" {
			diagnostic = "--server is required."
			return false
		}
		if agentroom.ValidateEndpoint(*endpoint) != nil {
			diagnostic = "Invalid --server origin. Use HTTPS or literal loopback HTTP."
			return false
		}
		return true
	}
	if command == "room create" {
		token := options.String("create-token-file", "", "")
		invite := options.String("invite-out", "", "")
		seed := options.String("seed", "", "")
		if !parse() || *token == "" || *invite == "" {
			return invalid()
		}
		return createRoom(*endpoint, *token, *invite, *seed)
	}
	invitePath := options.String("invite-file", "", "")
	var timeout time.Duration
	var target, sessionFile string
	if command == "room join" || command == "room members" || command == "room watch" || command == "scene list" ||
		command == "scene get" || command == "scene apply" || command == "scene export" || command == "asset get" || command == "asset add" {
		options.BoolVar(&legacy, "legacy", false, "")
	}
	if command == "room join" || command == "room members" || command == "room watch" || command == "scene list" ||
		command == "scene get" || command == "scene apply" || command == "scene export" || command == "asset get" || command == "request status" {
		options.DurationVar(&timeout, "timeout", 0, "")
	}
	if command == "scene apply" || command == "request status" {
		options.Func("browser-target", "", func(value string) error {
			if !browserTargetPattern.MatchString(value) {
				return &agentroom.Failure{Code: "INVALID_INPUT"}
			}
			target = value
			return nil
		})
	}
	if command == "scene apply" || command == "scene undo" || command == "request status" {
		options.StringVar(&sessionFile, "session-file", "", "")
	}
	switch command {
	case "scene list", "scene get", "scene export", "asset get":
		options.StringVar(&source, "source", "peer", "")
	}
	switch command {
	case "scene list", "scene get", "scene export", "asset get", "scene apply", "asset add":
		options.StringVar(&storageOrigin, "storage-origin", "", "")
	}
	legacyReader := func(updates int) legacyReadOptions {
		return legacyReadOptions{endpoint: *endpoint, inviteFile: *invitePath, storage: storageOrigin,
			timeout: timeout, updates: updates, stored: source == "storage"}
	}
	validLegacySource := func(peerUsesStorage bool) bool {
		switch source {
		case "peer":
			return peerUsesStorage || !flagProvided(options, "storage-origin")
		case "storage":
			return storageOrigin != "" && !flagProvided(options, "updates") &&
				(timeout != 0 || !flagProvided(options, "timeout"))
		default:
			return false
		}
	}
	switch command {
	case "scene get", "scene query":
		var id, region string
		var updates int
		if command == "scene get" {
			options.StringVar(&id, "id", "", "")
			options.IntVar(&updates, "updates", 0, "")
		} else {
			options.StringVar(&region, "region", "", "")
		}
		deleted := options.Bool("include-deleted", false, "")
		if !parse() || (id == "" && region == "") {
			return invalid()
		}
		if legacy {
			if !validLegacySource(false) {
				return invalid()
			}
			return getLegacyElement(legacyReader(updates), id, *deleted)
		}
		if flagProvided(options, "timeout") || flagProvided(options, "updates") ||
			flagProvided(options, "source") || flagProvided(options, "storage-origin") {
			return invalid()
		}
		return inspectScene(*endpoint, *invitePath, id, region, *deleted)
	case "asset add":
		request := options.String("id", "", "")
		input := options.String("input", "", "")
		dryRun := options.Bool("dry-run", false, "")
		confirm := options.String("confirm", "", "")
		attemptDir := options.String("attempt-dir", "", "")
		if !parse() || *request == "" || *input == "" {
			return invalid()
		}
		if legacy {
			if *dryRun || *confirm != "storage" || storageOrigin == "" || *attemptDir == "" {
				return invalid()
			}
			return addLegacyAsset(*endpoint, *invitePath, storageOrigin, *request, *input, *attemptDir)
		}
		if storageOrigin != "" || *attemptDir != "" || (*dryRun && *confirm != "") || (!*dryRun && *confirm != "room") {
			return invalid()
		}
		return addAsset(*endpoint, *invitePath, *request, *input, *dryRun)
	case "asset get":
		id := options.String("id", "", "")
		output := options.String("output", "", "")
		if !parse() || *id == "" || *output == "" {
			return invalid()
		}
		if legacy {
			if !validLegacySource(true) || (source != "storage" && flagProvided(options, "timeout")) {
				return invalid()
			}
			return getLegacyAsset(legacyReader(0), *id, *output)
		}
		if storageOrigin != "" || flagProvided(options, "source") || flagProvided(options, "timeout") {
			return invalid()
		}
		return getAsset(*endpoint, *invitePath, *id, *output)
	case "room join":
		session := options.String("session-out", "", "")
		if !parse() {
			return invalid()
		}
		if legacy {
			if *session != "" {
				return invalid()
			}
			return readLegacy(legacyReader(0))
		}
		if timeout != 0 {
			return invalid()
		}
		if *session == "" {
			return read(*endpoint, *invitePath, command, "", "")
		}
		return sessionCommand(*endpoint, *invitePath, *session, "join", "", false)
	case "room members":
		if !parse() {
			return invalid()
		}
		if legacy {
			if timeout == 0 && flagProvided(options, "timeout") {
				return invalid()
			}
			return legacyMembers(*endpoint, *invitePath, timeout)
		}
		if flagProvided(options, "timeout") {
			return invalid()
		}
		return sessionCommand(*endpoint, *invitePath, "", "members", "", false)
	case "room reconnect", "room leave", "room watch", "session serve":
		session := options.String("session-file", "", "")
		request := options.String("request-id", "", "")
		count := options.Int("count", 0, "")
		requestScope := options.String("request-scope", "room", "")
		action := command[len("room "):]
		if command == "session serve" {
			action = "watch"
		}
		if !parse() || *count < 0 {
			return invalid()
		}
		if legacy {
			if flagProvided(options, "session-file") || flagProvided(options, "request-id") ||
				flagProvided(options, "request-scope") || (timeout == 0 && flagProvided(options, "timeout")) {
				return invalid()
			}
			return watchLegacyRoom(stdout, *endpoint, *invitePath, timeout, *count)
		}
		if *session == "" || flagProvided(options, "timeout") ||
			(*request != "" && action != "reconnect") || (*count > 0 && action != "watch") ||
			(*requestScope != "room" && (*requestScope != "actor" || *request == "")) {
			return invalid()
		}
		if action == "watch" {
			return watchRoom(stdout, *endpoint, *invitePath, *session, *count)
		}
		return sessionCommand(*endpoint, *invitePath, *session, action, *request, *requestScope == "actor")
	case "scene undo":
		id := options.String("id", "", "")
		history := options.String("history", "", "")
		confirm := options.String("confirm", "", "")
		if !parse() || *id == "" || *history == "" || *confirm != "room" {
			return invalid()
		}
		return sceneUndo(*endpoint, *invitePath, *id, *history, sessionFile)
	case "scene import":
		input := options.String("input", "", "")
		id := options.String("id", "", "")
		replace := options.Bool("replace", false, "")
		dryRun := options.Bool("dry-run", false, "")
		confirm := options.String("confirm", "", "")
		if !parse() || *input == "" || *id == "" ||
			(*dryRun && *confirm != "") || (!*replace && !*dryRun && *confirm != "room") {
			return invalid()
		}
		request := agentroom.Import{ID: *id, Replace: *replace, Confirm: *confirm}
		return sceneImport(*endpoint, *invitePath, *input, request, *dryRun)
	case "scene export":
		output := options.String("output", "", "")
		format := options.String("format", "excalidraw", "")
		if !parse() || *output == "" ||
			!slices.Contains([]string{"excalidraw", "png", "svg"}, *format) {
			return invalid()
		}
		if legacy {
			if *format != "excalidraw" {
				return response{"profile": "legacy"}, &agentroom.Failure{Code: "UNSUPPORTED_PROFILE"}
			}
			if !validLegacySource(true) || (timeout == 0 && flagProvided(options, "timeout")) {
				return invalid()
			}
			return exportLegacy(legacyReader(0), *output)
		}
		if flagProvided(options, "storage-origin") || flagProvided(options, "timeout") || flagProvided(options, "source") {
			return invalid()
		}
		return sceneExport(*endpoint, *invitePath, *output, *format)
	case "scene apply":
		input := options.String("input", "", "")
		dryRun := options.Bool("dry-run", false, "")
		confirm := options.String("confirm", "", "")
		history := options.String("history", "", "")
		attemptDir := options.String("attempt-dir", "", "")
		if !parse() {
			return invalid()
		}
		if legacy {
			if sessionFile != "" || target != "" || (*confirm != "" && *confirm != "peer") {
				return response{"profile": "legacy"}, &agentroom.Failure{Code: "UNSUPPORTED_PROFILE"}
			}
			if *input == "" || *history != "" ||
				(*dryRun && (*confirm != "" || *attemptDir != "")) ||
				(!*dryRun && (*confirm != "peer" || *attemptDir == "")) {
				return invalid()
			}
			return applyLegacy(*endpoint, *invitePath, storageOrigin, *input, *attemptDir, timeout, *dryRun)
		}
		if *input == "" || *attemptDir != "" || storageOrigin != "" {
			return invalid()
		}
		confirmation := browserConfirmationFromFlags(options, target, timeout)
		switch {
		case *dryRun && *confirm == "" && target == "" && timeout == 0 && !flagProvided(options, "history"):
		case !*dryRun && *confirm == "room" && target == "" && timeout == 0:
		case !*dryRun && *confirm == "browser" && confirmation.valid():
		default:
			return invalid()
		}
		return apply(*endpoint, *invitePath, *input, *history, sessionFile, *dryRun, confirmation)
	case "room status", "scene list", "request status":
		var id string
		var updates int
		if command == "scene list" {
			options.IntVar(&updates, "updates", 0, "")
		}
		if command == "request status" {
			options.StringVar(&id, "id", "", "")
		}
		if !parse() || (command == "request status" && id == "") {
			return invalid()
		}
		if legacy {
			if !validLegacySource(false) {
				return invalid()
			}
			return readLegacy(legacyReader(updates))
		}
		if flagProvided(options, "source") || flagProvided(options, "storage-origin") {
			return invalid()
		}
		if command == "request status" && target != "" {
			confirmation := browserConfirmationFromFlags(options, target, timeout)
			if !confirmation.valid() {
				return invalid()
			}
			return confirmation.status(*endpoint, *invitePath, id, sessionFile)
		}
		if timeout != 0 || updates != 0 {
			return invalid()
		}
		return read(*endpoint, *invitePath, command, id, sessionFile)
	default:
		return invalid()
	}
}

var invalidInput = &agentroom.Failure{Code: "INVALID_INPUT"}

func invalid() (response, error) { return nil, invalidInput }

func flagProvided(options *flag.FlagSet, name string) bool {
	provided := false
	options.Visit(func(option *flag.Flag) {
		provided = provided || option.Name == name
	})
	return provided
}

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
	// The caller's destination can change during the network request. Stage
	// under a private directory, then publish with a no-clobber hard link.
	if _, err := os.Lstat(invitePath); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			return nil, &agentroom.Failure{Code: "CONFLICT"}
		}
		return nil, err
	}
	dir, err := os.MkdirTemp(filepath.Dir(invitePath), ".agent-invite-*")
	if err != nil {
		return nil, err
	}
	staging, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	const name = "invite"
	recovery := filepath.Join(dir, name)
	keep, staged := false, false
	defer func() {
		if !keep && staged {
			_ = staging.Remove(name)
		}
		_ = staging.Close()
		if !keep {
			_ = os.Remove(dir)
		}
	}()
	invite := client.NewInvite()
	file, err := staging.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	staged = true
	writeErr := json.NewEncoder(file).Encode(invite)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return nil, err
	}
	createErr := client.Create(invite, token, doc)
	var failure *agentroom.Failure
	if errors.As(createErr, &failure) {
		switch failure.Code {
		case "ACCESS_DENIED", "INVALID_INPUT", "CONFLICT", "LIMIT_EXCEEDED", "UNSUPPORTED_PROFILE":
			if _, err := os.Lstat(invitePath); err == nil {
				return response{"invite_state": "retained", "create_error": failure.Code}, &agentroom.Failure{Code: "CONFLICT"}
			}
			return response{"invite_state": "rejected"}, createErr
		}
	}
	if err := os.Link(recovery, invitePath); err != nil {
		keep = true
		result := response{"invite_state": "pending", "invite_recovery_path": recovery}
		if errors.Is(err, os.ErrExist) {
			return result, &agentroom.Failure{Code: "CONFLICT"}
		}
		return result, err
	}
	if createErr != nil {
		return response{"invite_state": "pending"}, createErr
	}
	root, current, err := client.Read(invite)
	if err != nil {
		return response{"invite_state": "pending"}, &agentroom.Failure{Code: "UNCONFIRMED"}
	}
	elements, _ := current.Elements()
	return response{"code": "OK", "state": sceneState(elements), "revision": root.Revision,
		"room": invite.Room, "invite_state": "ready"}, nil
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

func read(endpoint, invitePath, command, id, sessionPath string) (response, error) {
	client, invite, err := openScopedRoom(endpoint, invitePath, sessionPath)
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
		receipt, change, err := client.Outcome(invite, id)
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

func sceneState(elements []agentroom.Element) string {
	if slices.ContainsFunc(elements, func(element agentroom.Element) bool {
		return string(element["isDeleted"]) != "true"
	}) {
		return "ready"
	}
	return "ready_empty"
}

func apply(endpoint, invitePath, input, history, sessionPath string, dryRun bool, confirmation browserConfirmation) (response, error) {
	client, invite, err := openScopedRoom(endpoint, invitePath, sessionPath)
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
	var result response
	if history != "" && !dryRun {
		result, err = trackedApply(client, invite, batch, history)
	} else {
		receipt, change, repeated, applyErr := client.Apply(invite, batch, dryRun)
		result, err = mutationResult(batch.ID, dryRun, receipt, change, repeated, applyErr)
	}
	if err != nil || confirmation.target == "" {
		return result, err
	}
	return result, confirmation.wait(client, invite, result)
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
		if receipt.HasChange {
			result["change"] = change
		}
	}
	return result, nil
}

func readInput(path string) ([]byte, error) {
	return readInputLimit(path, agentroom.MaxBody)
}

func readInputLimit(path string, limit int) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("invalid input file")
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if len(data) > limit {
		return nil, &agentroom.Failure{Code: "LIMIT_EXCEEDED"}
	}
	return data, err
}
