package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
	"github.com/alswl/excalidraw-room-go/pkg/config"
	"github.com/alswl/excalidraw-room-go/pkg/server"
)

func TestStrictCLIEdges(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	bin := filepath.Join(dir, "excalidraw-cli")
	sha := buildTestCLI(t, ctx, bin)
	operator := strings.Repeat("P", 43)
	app := server.New(config.Config{AgentRoomCreateToken: operator, StaticDir: t.TempDir()})
	defer func() { _ = app.Close() }()
	var requests, writes, polls atomic.Int32
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method == http.MethodPut {
			writes.Add(1)
		}
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/applications/") {
			polls.Add(1)
		}
		app.Handler.ServeHTTP(w, r)
	}))
	defer svc.Close()

	invite := filepath.Join(dir, "room.invite")
	history := filepath.Join(dir, "room.history")
	write := func(name, contents string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	secrets := []string{operator}
	run := func(wantExit int, wantCode string, args ...string) testResult {
		t.Helper()
		if args[0] != "version" {
			args = append(args, "--server", svc.URL)
			if args[1] != "create" {
				args = append(args, "--invite-file", invite)
			}
		}
		out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
		exit := 0
		if err != nil {
			var process *exec.ExitError
			if !errors.As(err, &process) {
				t.Fatalf("CLI execution: %v", err)
			}
			exit = process.ExitCode()
		}
		for _, secret := range secrets {
			if bytes.Contains(out, []byte(secret)) {
				t.Fatal("CLI output contained a credential")
			}
		}
		t.Logf("excalidraw-cli %s\nexit=%d\n%s", strings.Join(args, " "), exit, out)
		var result testResult
		if err := json.Unmarshal(out, &result); err != nil || exit != wantExit || result.Code != wantCode {
			t.Fatalf("expected %d %s, got %d %s (decode=%v)", wantExit, wantCode, exit, result.Code, err)
		}
		return result
	}
	if run(0, "OK", "version").Commit != sha {
		t.Fatal("CLI commit was not stamped")
	}
	seed := write("seed.excalidraw", `{"type":"excalidraw","version":2,"files":{},"elements":[
		{"id":"box","type":"rectangle","x":10,"y":20,"width":240,"height":80,"version":1,
		 "boundElements":[{"id":"fixed","type":"text","futureRef":true}],"futureBox":{"keep":true}},
		{"id":"fixed","type":"text","containerId":"box","x":40,"y":47.5,"width":180,"height":25,
		 "fontSize":20,"lineHeight":1.25,"autoResize":false,"version":1,"text":"Original label",
		 "future":{"number":9007199254740993}},
		{"id":"auto","type":"text","x":300,"y":20,"width":180,"height":25,"fontSize":20,"lineHeight":1.25,
		 "autoResize":true,"version":1,"text":"Original label","future":{"keep":true}}]}`)
	run(0, "OK", "room", "create", "--invite-out", invite, "--create-token-file", write("operator", operator), "--seed", seed)
	var credential agentroom.Invite
	if err := agentroom.Decode(bytes.NewReader(fileBytes(t, invite)), &credential); err != nil {
		t.Fatal(err)
	}
	secrets = append(secrets, credential.Token, credential.Key)
	rectangle := func(request string) string {
		t.Helper()
		return write(request+".json", `{"protocol":1,"id":"`+request+`","ops":[{"op":"rectangle","id":"node","x":420,"y":120,"width":80,"height":60}]}`)
	}
	tracked := run(0, "COMMITTED", "scene", "apply", "--confirm", "room", "--history", history, "--input", rectangle("tracked"))
	digest := agentroom.AssetID(fileBytes(t, history))
	input := rectangle("preview")
	p0, w0, r0 := polls.Load(), writes.Load(), requests.Load()
	run(2, "INVALID_INPUT", "request", "status", "--id", "tracked", "--browser-target", "display", "--timeout", "0s")
	run(2, "INVALID_INPUT", "scene", "apply", "--input", rectangle("zero"), "--confirm", "browser", "--browser-target", "display", "--timeout", "0s")
	run(2, "INVALID_INPUT", "scene", "apply", "--input", input, "--dry-run", "--history", history)
	t.Logf("explicit zero and history preview: HTTP requests=%d, PUT=%d, application GET=%d", requests.Load()-r0, writes.Load()-w0, polls.Load()-p0)
	if requests.Load() != r0 {
		t.Fatal("invalid flags contacted the coordinator")
	}
	if after := agentroom.AssetID(fileBytes(t, history)); after != digest {
		t.Fatal("preview changed the history file")
	} else {
		t.Logf("history SHA-256 before=%s after=%s", digest, after)
	}
	run(0, "PREVIEW", "scene", "apply", "--input", input, "--dry-run")
	r0 = requests.Load()
	run(2, "INVALID_INPUT", "request", "status", "--id", "tracked", "--browser-target", "display", "--timeout", "99ms")
	run(2, "INVALID_INPUT", "scene", "apply", "--input", input, "--confirm", "browser", "--browser-target", "display", "--timeout", "30.001s")
	if requests.Load() != r0 {
		t.Fatal("out-of-range timeouts contacted the coordinator")
	}
	p0 = polls.Load()
	run(6, "UNCONFIRMED", "request", "status", "--id", "tracked", "--browser-target", "display", "--timeout", "100ms")
	if polls.Load() == p0 {
		t.Fatal("100ms did not reach application lookup")
	}
	run(6, "UNCONFIRMED", "request", "status", "--id", "missing", "--browser-target", "display", "--timeout", "30s")
	p0 = polls.Load()
	start := time.Now()
	run(6, "UNCONFIRMED", "request", "status", "--id", "tracked", "--browser-target", "display")
	elapsed := time.Since(start)
	if elapsed < 4500*time.Millisecond || polls.Load()-p0 < 2 {
		t.Fatal("omitted timeout did not wait for the default")
	}
	t.Logf("omitted timeout elapsed=%s and application GET=%d", elapsed.Round(time.Millisecond), polls.Load()-p0)
	if writes.Load() != w0 {
		t.Fatal("preview or request status wrote to the room")
	}

	before := run(0, "OK", "scene", "list")
	batch, err := json.Marshal(agentroom.Batch{Protocol: 1, ID: "text-edit", Expect: before.Tokens, Ops: []agentroom.Operation{
		{Op: "set-text", ID: "fixed", Text: new("short")}, {Op: "set-text", ID: "auto", Text: new("short")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	run(0, "COMMITTED", "scene", "apply", "--confirm", "room", "--input", write("text.json", string(batch)))
	after := run(0, "OK", "scene", "list")
	original, err := before.Document.Elements()
	if err != nil {
		t.Fatal(err)
	}
	edited, err := after.Document.Elements()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("fixed width %s -> %s, auto width %s -> %s",
		original[1]["width"], edited[1]["width"], original[2]["width"], edited[2]["width"])
	if string(edited[1]["width"]) != "180" || string(edited[1]["x"]) != "40" ||
		string(edited[2]["width"]) != "60" || string(edited[1]["autoResize"]) != "false" ||
		string(edited[2]["autoResize"]) != "true" || string(edited[1]["containerId"]) != `"box"` ||
		string(edited[1]["text"]) != `"short"` || string(edited[2]["text"]) != `"short"` ||
		!reflect.DeepEqual(original[0], edited[0]) || before.Tokens["box"] != after.Tokens["box"] ||
		!bytes.Equal(original[1]["future"], edited[1]["future"]) || !bytes.Equal(original[2]["future"], edited[2]["future"]) {
		t.Fatal("unexpected width, binding or unknown field after editing text")
	}
	undone := run(0, "COMMITTED", "scene", "undo", "--history", history, "--id", "undo-tracked", "--confirm", "room")
	if !reflect.DeepEqual(undone.Change.Affected, []string{tracked.Change.IDs["node"]}) {
		t.Fatal("undo did not use the original tracked commit")
	}
}
