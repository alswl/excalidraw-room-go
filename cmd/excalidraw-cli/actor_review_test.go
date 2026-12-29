package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/pkg/config"
	"github.com/alswl/excalidraw-room-go/pkg/server"
)

func TestActorReviewCLI(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	bin := filepath.Join(dir, "excalidraw-cli")
	sha := buildTestCLI(t, ctx, bin)
	operator := strings.Repeat("P", 43)
	app := server.New(config.Config{AgentRoomCreateToken: operator, StaticDir: t.TempDir()})
	defer func() { _ = app.Close() }()
	svc := httptest.NewServer(app.Handler)
	defer svc.Close()
	write := func(name, value string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	invite := filepath.Join(dir, "room.invite")
	run := func(wantExit int, wantCode string, args ...string) testResult {
		t.Helper()
		if args[0] != "version" {
			args = append(args, "--server", svc.URL)
			if args[1] != "create" {
				args = append(args, "--invite-file", invite)
			}
		}
		out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
		actual := 0
		if err != nil {
			var process *exec.ExitError
			if !errors.As(err, &process) {
				t.Fatalf("run CLI: %v", err)
			}
			actual = process.ExitCode()
		}
		if bytes.Contains(out, []byte(operator)) {
			t.Fatal("credential appeared in output")
		}
		t.Logf("excalidraw-cli %s\nexit=%d\n%s", strings.Join(args, " "), actual, out)
		var result testResult
		if json.Unmarshal(out, &result) != nil || actual != wantExit || result.Code != wantCode {
			t.Fatalf("want exit %d %s, got %d %s", wantExit, wantCode, actual, result.Code)
		}
		return result
	}
	if run(0, "OK", "version").Commit != sha {
		t.Fatal("version mismatch")
	}
	run(0, "OK", "room", "create", "--create-token-file", write("operator", operator), "--invite-out", invite, "--seed", "testdata/core-render.excalidraw")
	a, b := filepath.Join(dir, "a.session"), filepath.Join(dir, "b.session")
	memberA := run(0, "OK", "room", "join", "--session-out", a)
	memberB := run(0, "OK", "room", "join", "--session-out", b)
	initial := run(0, "OK", "scene", "list")
	firstInput := write("a.json", `{"protocol":1,"id":"same","ops":[{"op":"rectangle","id":"node","x":300,"y":200,"width":70,"height":40}]}`)
	secondInput := write("b.json", `{"protocol":1,"id":"same","ops":[{"op":"rectangle","id":"node","x":400,"y":200,"width":70,"height":40}]}`)
	history := filepath.Join(dir, "a.history")
	first := run(0, "COMMITTED", "scene", "apply", "--confirm", "room", "--session-file", a, "--history", history, "--input", firstInput)
	second := run(0, "COMMITTED", "scene", "apply", "--confirm", "room", "--session-file", b, "--input", secondInput)
	if first.Receipt.Revision != 2 || second.Receipt.Revision != 3 || first.Change.IDs["node"] == second.Change.IDs["node"] {
		t.Fatal("separate session requests were not independently committed")
	}
	rawInvite, err := agentroom.ReadPrivate(invite)
	if err != nil {
		t.Fatal(err)
	}
	var credential agentroom.Invite
	if err := agentroom.Decode(bytes.NewReader(rawInvite), &credential); err != nil {
		t.Fatal(err)
	}
	browser := agentroom.Path + "/" + credential.Room + "/browser/display"
	browserCall := func(method, path, bearer string, input, output any, want int) {
		t.Helper()
		payload, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(ctx, method, svc.URL+path, bytes.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+bearer)
		resp, err := svc.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		t.Logf("synthetic browser %s %s: HTTP %d", method, path, resp.StatusCode)
		if resp.StatusCode != want || (output != nil && agentroom.Decode(resp.Body, output) != nil) {
			t.Fatal("unexpected synthetic browser response")
		}
	}
	var grant struct {
		Epoch     string    `json:"epoch"`
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	browserCall(http.MethodPost, browser, operator, map[string]any{
		"epoch": credential.Epoch, "ttl_seconds": 60, "read": true, "attest": true,
	}, &grant, 201)
	var snapshot agentroom.ActorBrowserSnapshot
	browserCall(http.MethodGet, browser+"/actor-applications/head", grant.Token, nil, &snapshot, 200)
	if snapshot.Actor != memberB.Member || snapshot.Commit == nil || snapshot.Commit.Proposal != agentroom.AssetID(snapshot.Root.Sealed) {
		t.Fatal("browser read did not identify the committing actor")
	}
	plain, err := credential.Open(snapshot.Root)
	if err != nil {
		t.Fatal(err)
	}
	canvas, err := agentroom.ReadDocument(plain)
	if err != nil {
		t.Fatal(err)
	}
	file, err := canvas.Asset("owned-checker")
	if err != nil || agentroom.AssetID(file) != "0e2d70e1af260c51f7d59f18b9e5e2b3261cdff49c0a7fc53821028b0bf0221f" {
		t.Fatal("browser fixture could not verify the original image")
	}
	report, err := credential.SealActorBrowserApplication(memberB.Member, "display", *snapshot.Commit,
		agentroom.BrowserResult{Scene: "applied", Assets: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	browserCall(http.MethodPut, browser+"/actor-applications/"+memberA.Member+"/requests/same", grant.Token, report, nil, 409)
	browserCall(http.MethodPut, browser+"/actor-applications/"+memberB.Member+"/requests/same", grant.Token, report, nil, 201)
	gotBrowser := run(0, "COMMITTED", "request", "status", "--id", "same", "--session-file", b, "--browser-target", "display", "--timeout", "300ms")
	if gotBrowser.Receipt.Proposal != second.Receipt.Proposal {
		t.Fatal("browser application status selected the wrong actor")
	}
	run(6, "UNCONFIRMED", "request", "status", "--id", "same", "--session-file", a, "--browser-target", "display", "--timeout", "120ms")
	for index, session := range []string{a, b} {
		want := []testResult{first, second}[index]
		got := run(0, "COMMITTED", "request", "status", "--id", "same", "--session-file", session)
		reconnect := run(0, "COMMITTED", "room", "reconnect", "--session-file", session, "--request-id", "same", "--request-scope", "actor")
		if got.Receipt.Proposal != want.Receipt.Proposal || reconnect.Receipt.Proposal != want.Receipt.Proposal {
			t.Fatal("status or reconnect selected another session's result")
		}
	}
	run(6, "UNCONFIRMED", "request", "status", "--id", "same")
	run(6, "UNCONFIRMED", "room", "reconnect", "--session-file", b, "--request-id", "same")
	shared := run(0, "COMMITTED", "scene", "apply", "--confirm", "room", "--input", firstInput)
	if shared.Change.IDs["node"] == first.Change.IDs["node"] || shared.Receipt.Revision != 4 {
		t.Fatal("unscoped requests should keep their independent compatibility ledger")
	}
	run(2, "REQUEST_ID_REUSED", "scene", "apply", "--confirm", "room", "--session-file", a, "--input", secondInput)
	repeated := run(0, "COMMITTED", "scene", "apply", "--confirm", "room", "--session-file", a, "--history", history, "--input", firstInput)
	if repeated.Receipt.Proposal != first.Receipt.Proposal || !repeated.Repeated {
		t.Fatal("identical session request did not reuse its first receipt")
	}
	run(4, "ACCESS_DENIED", "scene", "undo", "--session-file", b, "--history", history, "--id", "undo", "--confirm", "room")
	run(0, "COMMITTED", "scene", "undo", "--session-file", a, "--history", history, "--id", "undo", "--confirm", "room")
	id := second.Change.IDs["node"]
	raw, _ := json.Marshal(run(0, "OK", "scene", "list").Tokens)
	move := func(request, x string) string {
		return `{"protocol":1,"id":"` + request + `","expect":` + string(raw) + `,"ops":[{"op":"move","id":"` + id + `","x":` + x + `,"y":200}]}`
	}
	run(0, "COMMITTED", "scene", "apply", "--confirm", "room", "--session-file", a, "--input", write("move.json", move("advance", "420")))
	run(5, "CONFLICT", "scene", "apply", "--confirm", "room", "--session-file", b, "--input", write("stale.json", move("stale", "445")))
	run(6, "UNCONFIRMED", "request", "status", "--id", "stale", "--session-file", b)
	run(6, "UNCONFIRMED", "room", "reconnect", "--session-file", b, "--request-id", "stale", "--request-scope", "actor")
	final := run(0, "OK", "scene", "list")
	originals, err := initial.Document.Elements()
	if err != nil {
		t.Fatal(err)
	}
	after, err := final.Document.Elements()
	if err != nil || !reflect.DeepEqual(originals, after[:len(originals)]) {
		t.Fatal("original scene elements changed")
	}
	original, err := initial.Document.Asset("owned-checker")
	if err != nil {
		t.Fatal(err)
	}
	image, err := final.Document.Asset("owned-checker")
	if err != nil || !bytes.Equal(original, image) {
		t.Fatal("original image changed")
	}
	t.Logf("original elements unchanged; PNG sha256=%s", agentroom.AssetID(image))
}
