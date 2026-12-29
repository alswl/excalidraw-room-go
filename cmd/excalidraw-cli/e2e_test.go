package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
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

type testResult struct {
	Commit   string             `json:"commit"`
	Code     string             `json:"code"`
	State    string             `json:"state"`
	Revision uint64             `json:"revision"`
	Repeated bool               `json:"repeated"`
	Receipt  agentroom.Receipt  `json:"receipt"`
	Change   agentroom.Change   `json:"change"`
	Tokens   map[string]string  `json:"tokens"`
	Document agentroom.Document `json:"document"`
}

func TestAgentRoomCLI(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "excalidraw-cli")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	build := []string{"build", "-buildvcs=false", "-o", bin}
	stampedCommit := "unknown"
	if output, err := exec.CommandContext(ctx, "git", "rev-parse", "HEAD").Output(); err == nil {
		stampedCommit = strings.TrimSpace(string(output))
		build = append(build, "-ldflags", "-X github.com/alswl/excalidraw-room-go/pkg/version.Commit="+stampedCommit)
	}
	build = append(build, ".")
	if output, err := exec.CommandContext(ctx, "go", build...).CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v\n%s", err, output)
	}

	createToken := strings.Repeat("T", 43)
	app := server.New(config.Config{AgentRoomCreateToken: createToken, StaticDir: dir})
	defer func() { _ = app.Close() }()
	var dropReceipt atomic.Bool
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && dropReceipt.Swap(false) {
			recorder := httptest.NewRecorder()
			app.Handler.ServeHTTP(recorder, r)
			// Deliberately end the connection after the real coordinator handles the write.
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Errorf("drop receipt: %v", err)
				return
			}
			_ = conn.Close()
			return
		}
		app.Handler.ServeHTTP(w, r)
	}))
	defer svc.Close()

	write := func(name string, value any) string {
		t.Helper()
		path := filepath.Join(dir, name)
		var data []byte
		switch v := value.(type) {
		case string:
			data = []byte(v)
		default:
			var err error
			data, err = json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	var privateValues []string
	run := func(exit int, code string, args ...string) testResult {
		t.Helper()
		if args[0] != "version" {
			args = append(args, "--server", svc.URL)
		}
		cmd := exec.CommandContext(ctx, bin, args...)
		output, err := cmd.CombinedOutput()
		var processErr *exec.ExitError
		actual := 0
		if err != nil {
			if !errors.As(err, &processErr) {
				t.Fatalf("%v: %v", args, err)
			}
			actual = processErr.ExitCode()
		}
		for _, secret := range append(privateValues, createToken) {
			if bytes.Contains(output, []byte(secret)) {
				t.Fatal("CLI output contained a credential")
			}
		}
		t.Logf("excalidraw-cli %s\nexit=%d\n%s", strings.Join(args, " "), actual, output)
		var result testResult
		if parseErr := json.Unmarshal(output, &result); parseErr != nil || actual != exit || result.Code != code {
			t.Fatalf("exit=%d, want %d; code=%q, want %q; decode=%v", actual, exit, result.Code, code, parseErr)
		}
		return result
	}

	if version := run(0, "OK", "version"); version.Commit != stampedCommit {
		t.Fatalf("CLI commit=%s, want %s", version.Commit, stampedCommit)
	}
	tokenPath := write("create.token", createToken)
	empty := filepath.Join(dir, "empty.invite")
	created := run(0, "OK", "room", "create", "--create-token-file", tokenPath, "--invite-out", empty)
	if created.State != "ready_empty" || created.Revision != 1 ||
		run(0, "OK", "room", "join", "--invite-file", empty).State != "ready_empty" {
		t.Fatal("expected verified empty initial scene")
	}

	pixel := image.NewRGBA(image.Rect(0, 0, 1, 1))
	pixel.SetRGBA(0, 0, color.RGBA{14, 80, 140, 255})
	var pngBytes bytes.Buffer
	if err := png.Encode(&pngBytes, pixel); err != nil {
		t.Fatal(err)
	}
	seed := write("own-seed.excalidraw", map[string]any{
		"type": "excalidraw", "version": 2,
		"future": map[string]any{"exact": json.Number("9007199254741001")},
		"elements": []map[string]any{
			{"id": "original-shape", "type": "diamond", "version": 3, "future": map[string]any{"a": true}},
			{"id": "original-text", "type": "text", "version": 2, "text": "Existing note"},
			{"id": "original-image", "type": "image", "version": 1, "fileId": "pixel"},
		},
		"files": map[string]any{"pixel": map[string]string{
			"id": "pixel", "mimeType": "image/png",
			"dataURL": "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes.Bytes()),
		}},
	})
	a := filepath.Join(dir, "agent-a.invite")
	run(0, "OK", "room", "create", "--create-token-file", tokenPath, "--invite-out", a, "--seed", seed)
	raw, err := agentroom.ReadPrivate(a)
	if err != nil {
		t.Fatal(err)
	}
	var invite agentroom.Invite
	if err := agentroom.Decode(bytes.NewReader(raw), &invite); err != nil {
		t.Fatal(err)
	}
	privateValues = append(privateValues, invite.Key, invite.Token)
	b := write("agent-b.invite", string(raw))
	before := run(0, "OK", "scene", "list", "--invite-file", b)
	wrong := invite
	wrong.Key = base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 16))
	privateValues = append(privateValues, wrong.Key)
	run(4, "KEY_REJECTED", "room", "join", "--invite-file", write("wrong-key.invite", wrong))
	wrongToken := invite
	wrongToken.Token = strings.Repeat("U", 43)
	privateValues = append(privateValues, wrongToken.Token)
	run(4, "ACCESS_DENIED", "scene", "list", "--invite-file", write("wrong-token.invite", wrongToken))
	missing := invite
	missing.Room = "00000000000000000000"
	run(4, "ACCESS_DENIED", "room", "join", "--invite-file", write("missing-room.invite", missing))

	batch := func(id string, expect map[string]string, ops ...map[string]any) string {
		return write(id+".json", map[string]any{"protocol": 1, "id": id, "expect": expect, "ops": ops})
	}
	nodes := batch("nodes", nil,
		map[string]any{"op": "rectangle", "id": "source", "x": 0, "y": 20, "width": 110, "height": 60},
		map[string]any{"op": "rectangle", "id": "target", "x": 240, "y": 20, "width": 110, "height": 60},
		map[string]any{"op": "text", "id": "source-name", "container": "source", "text": "Source"},
		map[string]any{"op": "text", "id": "target-name", "container": "target", "text": "Target"},
	)
	preview := run(0, "PREVIEW", "scene", "apply", "--invite-file", a, "--input", nodes, "--dry-run")
	if run(0, "OK", "room", "status", "--invite-file", b).Revision != 1 {
		t.Fatal("preview changed the room")
	}
	commit := run(0, "COMMITTED", "scene", "apply", "--invite-file", a, "--input", nodes, "--confirm", "room")
	if !reflect.DeepEqual(preview.Change.IDs, commit.Change.IDs) || commit.Receipt.Revision != 2 {
		t.Fatal("preview IDs differed from committed IDs")
	}
	duplicate := run(0, "COMMITTED", "scene", "apply", "--invite-file", a, "--input", nodes, "--confirm", "room")
	if !duplicate.Repeated || duplicate.Receipt != commit.Receipt {
		t.Fatal("duplicate did not return the original receipt")
	}
	reused := batch("nodes", nil, map[string]any{"op": "text", "id": "diff", "text": "Different intent", "x": 0, "y": 0})
	run(2, "REQUEST_ID_REUSED", "scene", "apply", "--invite-file", a, "--input", reused, "--confirm", "room")
	run(6, "UNCONFIRMED", "request", "status", "--invite-file", b, "--id", "unknown")

	read := func(path string) testResult { return run(0, "OK", "scene", "list", "--invite-file", path) }
	seen := read(b)
	elements, err := seen.Document.Elements()
	if err != nil {
		t.Fatal(err)
	}
	found := make(map[string]string)
	for _, label := range elements {
		var text, container string
		_ = json.Unmarshal(label["text"], &text)
		_ = json.Unmarshal(label["containerId"], &container)
		if text != "" && container != "" {
			found[text] = container
		}
	}
	source, target := found["Source"], found["Target"]
	if source == "" || target == "" || source == target {
		t.Fatal("B could not discover the node IDs from its own read")
	}
	edge := batch("edge", seen.Tokens,
		map[string]any{"op": "arrow", "id": "edge", "start": source, "end": target},
		map[string]any{"op": "text", "id": "edge-label", "container": "edge", "text": "sends"},
	)
	dropReceipt.Store(true)
	run(6, "UNCONFIRMED", "scene", "apply", "--invite-file", b, "--input", edge, "--confirm", "room")
	edgeReceipt := run(0, "COMMITTED", "request", "status", "--invite-file", b, "--id", "edge")
	if edgeReceipt.Receipt.Revision != 3 {
		t.Fatal("did not recover the recorded edge commit")
	}
	aBeforeMove := read(a)
	move := batch("move", aBeforeMove.Tokens, map[string]any{"op": "move", "id": source, "x": 0, "y": 100})
	run(0, "COMMITTED", "scene", "apply", "--invite-file", a, "--input", move, "--confirm", "room")
	stale := batch("stale", aBeforeMove.Tokens, map[string]any{"op": "move", "id": source, "x": 10, "y": 10})
	run(5, "CONFLICT", "scene", "apply", "--invite-file", b, "--input", stale, "--confirm", "room")
	aFinal, bFinal := read(a), read(b)
	if aFinal.Revision != 4 || bFinal.Revision != 4 || !reflect.DeepEqual(aFinal.Document, bFinal.Document) {
		t.Fatal("independent clients did not converge at revision 4")
	}
	for _, key := range []string{"files", "future"} {
		if !bytes.Equal(before.Document[key], bFinal.Document[key]) {
			t.Fatalf("original document %s changed", key)
		}
	}
	for _, id := range []string{"original-shape", "original-text", "original-image"} {
		if before.Tokens[id] != bFinal.Tokens[id] {
			t.Fatalf("original element %s changed", id)
		}
	}
	verifyMovedArrow(t, aBeforeMove.Document, bFinal.Document, source, target)
}

func verifyMovedArrow(t *testing.T, before, after agentroom.Document, source, target string) {
	t.Helper()
	beforeElements, _ := before.Elements()
	afterElements, _ := after.Elements()
	find := func(elements []agentroom.Element, kind string) agentroom.Element {
		for _, element := range elements {
			if string(element["type"]) == kind {
				return element
			}
		}
		return nil
	}
	previous, next := find(beforeElements, `"arrow"`), find(afterElements, `"arrow"`)
	if next == nil || previous == nil || bytes.Equal(previous["points"], next["points"]) ||
		!bytes.Contains(next["startBinding"], []byte(source)) ||
		!bytes.Contains(next["endBinding"], []byte(target)) {
		t.Fatalf("arrow did not retain its directional bindings and follow the moved node: %s", next["points"])
	}
	for _, e := range afterElements {
		if string(e["text"]) == `"sends"` && bytes.Equal(e["containerId"], next["id"]) {
			return
		}
	}
	t.Fatal("arrow label missing")
}
