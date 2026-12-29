package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/pkg/config"
	"github.com/alswl/excalidraw-room-go/pkg/server"
)

func TestAgentRoomFrameUndoClosure(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "excalidraw-cli")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	commit := buildTestCLI(t, ctx, bin)
	provision := strings.Repeat("P", 43)
	app := server.New(config.Config{AgentRoomCreateToken: provision, StaticDir: dir})
	defer func() { _ = app.Close() }()
	svc := httptest.NewServer(app.Handler)
	defer svc.Close()

	write := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	run := func(wantExit int, wantCode string, args ...string) testResult {
		t.Helper()
		if args[0] != "version" {
			args = append(args, "--server", svc.URL)
		}
		out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
		exit := 0
		if err != nil {
			if result, ok := err.(*exec.ExitError); ok {
				exit = result.ExitCode()
			} else {
				t.Fatal(err)
			}
		}
		t.Logf("excalidraw-cli %s\nexit=%d\n%s", strings.Join(args, " "), exit, out)
		var result testResult
		if err := json.Unmarshal(out, &result); err != nil || exit != wantExit || result.Code != wantCode {
			t.Fatalf("exit=%d want %d, code=%q want %q, JSON error=%v", exit, wantExit, result.Code, wantCode, err)
		}
		return result
	}
	if version := run(0, "OK", "version"); version.Commit != commit {
		t.Fatalf("CLI commit=%s, want %s", version.Commit, commit)
	}
	// Use the same room from two processes using independent private invites.
	a := filepath.Join(dir, "a.invite")
	history := filepath.Join(dir, "a.history")
	seed := write("seed.excalidraw", []byte(`{"type":"excalidraw","version":2,"extension":{"preserve":[1,2,3]},"elements":[{"id":"original","type":"ellipse","x":10,"y":20,"width":40,"height":50,"version":1}]}`))
	run(0, "OK", "room", "create", "--create-token-file", write("create.token", []byte(provision)), "--invite-out", a, "--seed", seed)
	raw, err := os.ReadFile(a)
	if err != nil {
		t.Fatal(err)
	}
	b := write("b.invite", raw)
	run(0, "OK", "room", "join", "--invite-file", b)

	read := func(invite string) testResult {
		return run(0, "OK", "scene", "list", "--invite-file", invite)
	}
	apply := func(invite, id string, tracked bool, operations ...map[string]any) testResult {
		t.Helper()
		data, err := json.Marshal(map[string]any{"protocol": 1, "id": id, "expect": read(invite).Tokens, "ops": operations})
		if err != nil {
			t.Fatal(err)
		}
		args := []string{"scene", "apply", "--invite-file", invite, "--input", write(id+".json", data), "--confirm", "room"}
		if tracked {
			args = append(args, "--history", history)
		}
		return run(0, "COMMITTED", args...)
	}
	undo := func(exit int, code, id string) {
		t.Helper()
		run(exit, code, "scene", "undo", "--invite-file", a, "--history", history, "--id", id, "--confirm", "room")
	}
	assertUnchanged := func(state testResult) {
		t.Helper()
		got := read(b)
		if got.Revision != state.Revision || !reflect.DeepEqual(got.Document, state.Document) || !reflect.DeepEqual(got.Tokens, state.Tokens) {
			t.Fatal("rejected undo changed the scene, membership, revision or element tokens")
		}
	}
	frame := func(id string) map[string]any {
		return map[string]any{"op": "frame", "id": id, "x": 0, "y": 0, "width": 200, "height": 200}
	}
	setFrame := func(id, parent string) map[string]any {
		return map[string]any{"op": "set-frame", "id": id, "frame": parent}
	}

	t.Log("A creates a frame and its own member, then B adds an existing element to the frame")
	created := apply(a, "create-owned-frame", true, frame("new-frame"),
		map[string]any{"op": "rectangle", "id": "owned-member", "x": 70, "y": 70, "width": 30, "height": 30},
		setFrame("owned-member", "new-frame"))
	frameID, memberID := created.Change.IDs["new-frame"], created.Change.IDs["owned-member"]
	withoutPeer := read(a)
	apply(b, "add-peer-member", false, setFrame("original", frameID))
	withPeer := read(a)
	if withPeer.Tokens[frameID] != withoutPeer.Tokens[frameID] ||
		!bytes.Equal(byID(t, withPeer.Document)["original"]["frameId"], byID(t, withPeer.Document)[frameID]["id"]) {
		t.Fatal("test needs a new incoming frame reference without changing the target's version")
	}
	undo(5, "CONFLICT", "undo-new-frame")
	assertUnchanged(withPeer)

	t.Log("Once B removes its reference, A may undo its frame and its own member atomically")
	apply(b, "remove-peer-member", false, setFrame("original", ""))
	detached := read(a)
	undo(0, "COMMITTED", "undo-new-frame")
	undone := read(b)
	after := byID(t, undone.Document)
	if undone.Revision != detached.Revision+1 || undone.Tokens["original"] != detached.Tokens["original"] ||
		string(after[frameID]["isDeleted"]) != "true" || string(after[memberID]["isDeleted"]) != "true" {
		t.Fatal("valid undo did not remove only A's frame and its own member")
	}

	t.Log("A detaches an element, then B deletes the now empty target frame before A tries to undo")
	oldFrame := apply(b, "create-old-frame", false, frame("old-frame")).Change.IDs["old-frame"]
	apply(b, "place-original", false, setFrame("original", oldFrame))
	apply(a, "detach-original", true, setFrame("original", ""))
	beforeDelete := read(a)
	apply(b, "delete-old-frame", false, map[string]any{"op": "delete", "id": oldFrame})
	deletedFrame := read(a)
	if deletedFrame.Tokens["original"] != beforeDelete.Tokens["original"] ||
		string(byID(t, deletedFrame.Document)[oldFrame]["isDeleted"]) != "true" {
		t.Fatal("test needs the undo target to be deleted without touching the detached member")
	}
	undo(5, "CONFLICT", "undo-detach-original")
	assertUnchanged(deletedFrame)
}
