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
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
	"github.com/alswl/excalidraw-room-go/pkg/config"
	"github.com/alswl/excalidraw-room-go/pkg/server"
)

func TestAgentRoomHardening(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "excalidraw-cli")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	commit := buildTestCLI(t, ctx, bin)
	token := strings.Repeat("H", 43)
	app := server.New(config.Config{AgentRoomCreateToken: token, StaticDir: dir})
	defer func() { _ = app.Close() }()
	var dropCreate atomic.Bool
	type pausedWrite struct {
		entered   chan struct{}
		abandoned chan struct{}
	}
	var hold atomic.Pointer[pausedWrite]
	var holdCreate atomic.Pointer[pausedWrite]
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == agentroom.Path && dropCreate.Swap(false) {
			app.Handler.ServeHTTP(httptest.NewRecorder(), r)
			cutConnection(t, w)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == agentroom.Path {
			if pause := holdCreate.Swap(nil); pause != nil {
				close(pause.entered)
				select {
				case <-pause.abandoned:
				case <-r.Context().Done():
					return
				}
			}
		}
		if r.Method == http.MethodPut {
			if pause := hold.Swap(nil); pause != nil {
				close(pause.entered)
				select {
				case <-pause.abandoned:
				case <-r.Context().Done():
				}
				return
			}
		}
		app.Handler.ServeHTTP(w, r)
	}))
	defer svc.Close()

	write := func(t *testing.T, name, text string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	run := func(t *testing.T, wantExit int, wantCode string, args ...string) testResult {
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
	if version := run(t, 0, "OK", "version"); version.Commit != commit {
		t.Fatalf("CLI commit=%s, want %s", version.Commit, commit)
	}
	provision := write(t, "create.token", token)
	create := func(t *testing.T, name, seed string) string {
		t.Helper()
		path := filepath.Join(dir, name+".invite")
		args := []string{"room", "create", "--create-token-file", provision, "--invite-out", path}
		if seed != "" {
			args = append(args, "--seed", seed)
		}
		run(t, 0, "OK", args...)
		return path
	}

	t.Run("import rejects broken reference graph atomically", func(t *testing.T) {
		invite := create(t, "import-room", write(t, "seed.excalidraw",
			`{"type":"excalidraw","elements":[{"id":"original","type":"rectangle","version":1}],"future":{"numbers":[1,2,3]}}`))
		before := run(t, 0, "OK", "scene", "list", "--invite-file", invite)
		cases := []struct{ name, elements string }{
			{"frame-kind", `[{"id":"f","type":"rectangle"},{"id":"x","type":"ellipse","frameId":"f"}]`},
			{"frame-deleted", `[{"id":"f","type":"frame","isDeleted":true},{"id":"x","type":"ellipse","frameId":"f"}]`},
			{"frame-cycle", `[{"id":"f","type":"frame","frameId":"g"},{"id":"g","type":"magicframe","frameId":"f"}]`},
			{"frame-missing", `[{"id":"x","type":"ellipse","frameId":"original"}]`},
			{"container-kind", `[{"id":"f","type":"frame","boundElements":[{"id":"x","type":"text"}]},{"id":"x","type":"text","containerId":"f"}]`},
			{"text-backref-missing", `[{"id":"f","type":"rectangle"},{"id":"x","type":"text","containerId":"f"}]`},
			{"arrow-target-kind", `[{"id":"f","type":"line","boundElements":[{"id":"x","type":"arrow"}]},{"id":"x","type":"arrow","startBinding":{"elementId":"f"}}]`},
			{"arrow-backref-stale", `[{"id":"f","type":"rectangle","boundElements":[{"id":"x","type":"arrow"}]},{"id":"x","type":"arrow"}]`},
			{"arrow-backref-duplicate", `[{"id":"f","type":"rectangle","boundElements":[{"id":"x","type":"arrow"},{"id":"x","type":"arrow"}]},{"id":"x","type":"arrow","startBinding":{"elementId":"f"}}]`},
			{"arrow-deleted", `[{"id":"f","type":"rectangle","isDeleted":true,"boundElements":[{"id":"x","type":"arrow"}]},{"id":"x","type":"arrow","endBinding":{"elementId":"f"}}]`},
		}
		for _, tc := range cases {
			src := write(t, tc.name+".excalidraw", `{"type":"excalidraw","elements":`+tc.elements+`}`)
			run(t, 5, "CONFLICT", "scene", "import", "--invite-file", invite, "--id", tc.name, "--input", src, "--confirm", "room")
			run(t, 6, "UNCONFIRMED", "request", "status", "--invite-file", invite, "--id", tc.name)
		}
		after := run(t, 0, "OK", "scene", "list", "--invite-file", invite)
		if before.Revision != after.Revision || !reflect.DeepEqual(before.Document, after.Document) ||
			!reflect.DeepEqual(before.Tokens, after.Tokens) {
			t.Fatal("rejected import changed the scene, original tokens or revision")
		}
		src := write(t, "valid.excalidraw", `{"type":"excalidraw","elements":[
			{"id":"f","type":"frame"},
			{"id":"nested","type":"magicframe","frameId":"f"},
			{"id":"original","type":"rectangle","frameId":"nested","boundElements":[{"id":"label","type":"text"}]},
			{"id":"label","type":"text","containerId":"original","frameId":"nested"},
			{"id":"removed-arrow","type":"arrow","isDeleted":true,"startBinding":{"elementId":"original"}}]}`)
		ok := run(t, 0, "COMMITTED", "scene", "import", "--invite-file", invite, "--id", "valid", "--input", src, "--confirm", "room")
		post := run(t, 0, "OK", "scene", "list", "--invite-file", invite)
		index := byID(t, post.Document)
		if ok.Receipt.Revision != before.Revision+1 || post.Tokens["original"] != before.Tokens["original"] ||
			ok.Change.IDs["original"] == "original" || !bytes.Equal(index["label"]["containerId"], index[ok.Change.IDs["original"]]["id"]) {
			t.Fatal("valid nested membership and reciprocal text binding were not remapped safely")
		}
	})

	t.Run("export reports unavailable embedded images", func(t *testing.T) {
		for _, tc := range []struct{ name, document string }{
			{"missing-file-table", `"files":null`},
			{"missing-file-row", `"files":{}`},
			{"missing-file-bytes", `"files":{"asset":{"id":"asset","mimeType":"image/png"}}`},
		} {
			src := write(t, tc.name+".excalidraw", `{"type":"excalidraw","elements":[{"id":"my-image","type":"image","fileId":"asset","width":80,"height":80}],`+tc.document+`}`)
			invite := create(t, tc.name, src)
			for _, format := range []string{"excalidraw", "png", "svg"} {
				output := filepath.Join(dir, tc.name+"-output."+format)
				run(t, 3, "RESOURCE_UNAVAILABLE", "scene", "export", "--invite-file", invite, "--output", output, "--format", format)
				if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unavailable image published %s output: %v", format, err)
				}
			}
		}
		deleted := write(t, "deleted-image.excalidraw", `{"type":"excalidraw","elements":[
			{"id":"gone","type":"image","fileId":"absent","frameId":"old-frame","isDeleted":true,"opaque":{"keep":true}}]}`)
		invite := create(t, "deleted-image", deleted)
		export := filepath.Join(dir, "deleted-export.excalidraw")
		run(t, 0, "OK", "scene", "export", "--invite-file", invite, "--output", export)
		// A destination file with the same ID must not satisfy a missing source reference.
		dest := create(t, "reimport-deleted", write(t, "tombstone-destination.excalidraw",
			`{"type":"excalidraw","elements":[{"id":"gone","type":"rectangle"},{"id":"old-frame","type":"frame"}],"files":{"absent":{"id":"absent","custom":"unchanged"}}}`))
		read := func() testResult { return run(t, 0, "OK", "scene", "list", "--invite-file", dest) }
		before := read()
		live := write(t, "live-missing.excalidraw", `{"type":"excalidraw","elements":[{"id":"live","type":"image","fileId":"absent"}]}`)
		run(t, 5, "CONFLICT", "scene", "import", "--invite-file", dest, "--id", "live-missing", "--input", live, "--confirm", "room")
		if after := read(); after.Revision != before.Revision || !equalDocument(before.Document, after.Document) {
			t.Fatal("missing live source image changed the destination")
		}
		merged := run(t, 0, "COMMITTED", "scene", "import", "--invite-file", dest, "--id", "tombstone", "--input", export, "--confirm", "room")
		after := read()
		newID := merged.Change.IDs["gone"]
		imported := byID(t, after.Document)[newID]
		if newID == "" || newID == "gone" || string(imported["isDeleted"]) != "true" ||
			string(imported["fileId"]) != "null" || string(imported["frameId"]) != "null" ||
			string(imported["opaque"]) != `{"keep":true}` ||
			!bytes.Equal(before.Document["files"], after.Document["files"]) ||
			after.Tokens["gone"] != before.Tokens["gone"] || after.Tokens["old-frame"] != before.Tokens["old-frame"] {
			t.Fatal("reimported tombstone captured a destination reference or modified the original drawing")
		}
		t.Log("tombstone reimport detached only missing historical links and preserved destination bytes and tokens")
	})

	t.Run("invite distinguishes rejected and pending creation", func(t *testing.T) {
		rejected := filepath.Join(dir, "rejected.invite")
		wrong := write(t, "wrong.token", strings.Repeat("A", 43))
		failure := run(t, 4, "ACCESS_DENIED", "room", "create", "--create-token-file", wrong, "--invite-out", rejected)
		if _, err := os.Stat(rejected); failure.InviteState != "rejected" || !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("rejected invite remained: %v", err)
		}

		pending := filepath.Join(dir, "pending.invite")
		dropCreate.Store(true)
		unknown := run(t, 6, "UNCONFIRMED", "room", "create", "--create-token-file", provision, "--invite-out", pending)
		info, err := os.Stat(pending)
		if err != nil || unknown.InviteState != "pending" || info.Mode().Perm() != 0600 {
			t.Fatalf("unknown creation did not keep private recovery credentials: %v", err)
		}
		status := run(t, 0, "OK", "room", "status", "--invite-file", pending)
		if status.Revision != 1 || status.State != "ready_empty" {
			t.Fatal("the retained invite did not recover the committed room")
		}

		for _, tc := range []struct {
			name, tokenPath, state string
		}{
			{"rejected-create-occupied-target", wrong, "retained"},
			{"committed-create-occupied-target", provision, "pending"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				path := filepath.Join(dir, tc.name)
				pause := &pausedWrite{entered: make(chan struct{}), abandoned: make(chan struct{})}
				holdCreate.Store(pause)
				var output bytes.Buffer
				process := exec.CommandContext(ctx, bin, "room", "create", "--create-token-file", tc.tokenPath,
					"--invite-out", path, "--server", svc.URL)
				process.Stdout = &output
				if err := process.Start(); err != nil {
					t.Fatal(err)
				}
				defer func() {
					if process.ProcessState == nil {
						_ = process.Process.Kill()
						_ = process.Wait()
					}
				}()
				select {
				case <-pause.entered:
				case <-time.After(5 * time.Second):
					t.Fatal("creation never reached the paused request")
				}
				other := "another process's file"
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("creation published a credential before receiving a decision: %v", err)
				}
				if err := os.Rename(write(t, tc.name+".other", other), path); err != nil {
					t.Fatal(err)
				}
				close(pause.abandoned)
				var exit *exec.ExitError
				err := process.Wait()
				t.Logf("excalidraw-cli room create with occupied target\nexit=%v\n%s", err, output.Bytes())
				var conflict struct {
					testResult
					Recovery string `json:"invite_recovery_path"`
				}
				current, readErr := os.ReadFile(path)
				if !errors.As(err, &exit) || exit.ExitCode() != 5 ||
					json.Unmarshal(output.Bytes(), &conflict) != nil || conflict.Code != "CONFLICT" ||
					conflict.InviteState != tc.state || readErr != nil || string(current) != other {
					t.Fatal("creation removed or changed another process's file")
				}
				if tc.state == "pending" {
					info, err := os.Stat(conflict.Recovery)
					if err != nil || info.Mode().Perm() != 0600 {
						t.Fatalf("no private invite for recovery: %v", err)
					}
					run(t, 0, "OK", "room", "status", "--invite-file", conflict.Recovery)
				}
			})
		}
	})

	t.Run("history lock survives live writer and releases on process death", func(t *testing.T) {
		switch runtime.GOOS {
		case "darwin", "dragonfly", "freebsd", "linux", "netbsd", "openbsd":
		default:
			t.Skip("requires kernel flock history locking")
		}
		invite := create(t, "locking", "")
		journal := filepath.Join(dir, "locking.history")
		input := write(t, "locked-batch.json", `{"protocol":1,"id":"locked","ops":[{"op":"rectangle","id":"owned","x":10,"y":10,"width":30,"height":30}]}`)
		args := []string{"scene", "apply", "--invite-file", invite, "--input", input, "--history", journal, "--confirm", "room"}
		pause := &pausedWrite{entered: make(chan struct{}), abandoned: make(chan struct{})}
		hold.Store(pause)
		defer close(pause.abandoned)
		process := exec.CommandContext(ctx, bin, append(append([]string(nil), args...), "--server", svc.URL)...)
		if err := process.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if process.ProcessState == nil {
				_ = process.Process.Kill()
				_ = process.Wait()
			}
		}()
		select {
		case <-pause.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("first writer never reached the paused submission")
		}
		pending, err := os.ReadFile(journal)
		if err != nil {
			t.Fatal(err)
		}
		run(t, 7, "HISTORY_BUSY", args...)
		current, err := os.ReadFile(journal)
		if err != nil || !bytes.Equal(pending, current) {
			t.Fatal("contender changed the live writer's history")
		}
		if err := process.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		if err := process.Wait(); err == nil || process.ProcessState.Success() {
			t.Fatal("writer unexpectedly exited normally")
		}
		t.Logf("terminated held writer: %s", process.ProcessState)

		result := run(t, 0, "COMMITTED", args...)
		if result.Receipt.Revision != 2 || result.Repeated {
			t.Fatal("recovered writer did not commit the pending submission once")
		}
		replay := run(t, 0, "COMMITTED", args...)
		if !replay.Repeated || replay.Receipt != result.Receipt {
			t.Fatal("replay changed the recovered receipt")
		}
		run(t, 0, "COMMITTED", "scene", "undo", "--invite-file", invite, "--history", journal, "--id", "undo-recovered", "--confirm", "room")

		legacy := filepath.Join(dir, "legacy.history")
		if err := os.Mkdir(legacy+".lock", 0700); err != nil {
			t.Fatal(err)
		}
		run(t, 7, "HISTORY_BUSY", "scene", "apply", "--invite-file", invite, "--input", input, "--history", legacy, "--confirm", "room")
		if info, err := os.Stat(legacy + ".lock"); err != nil || !info.IsDir() {
			t.Fatal("unverifiable legacy lock was replaced")
		}
	})
}
