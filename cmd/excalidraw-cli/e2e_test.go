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
	Commit      string                 `json:"commit"`
	Code        string                 `json:"code"`
	State       string                 `json:"state"`
	Revision    uint64                 `json:"revision"`
	Repeated    bool                   `json:"repeated"`
	Receipt     agentroom.Receipt      `json:"receipt"`
	Change      agentroom.Change       `json:"change"`
	Tokens      map[string]string      `json:"tokens"`
	Document    agentroom.Document     `json:"document"`
	Member      string                 `json:"member"`
	Presence    agentroom.Presence     `json:"presence"`
	Image       agentroom.ImageResult  `json:"image"`
	InviteState string                 `json:"invite_state"`
	Match       agentroom.Inspection   `json:"match"`
	Matches     []agentroom.Inspection `json:"matches"`
}

func buildTestCLI(t *testing.T, ctx context.Context, bin string) string {
	t.Helper()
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

	return stampedCommit
}

func TestAgentRoomCLI(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "excalidraw-cli")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	stampedCommit := buildTestCLI(t, ctx, bin)

	createToken := strings.Repeat("T", 43)
	app := server.New(config.Config{AgentRoomCreateToken: createToken, StaticDir: dir})
	defer func() { _ = app.Close() }()
	var dropReceipt atomic.Bool
	var dropBefore atomic.Bool
	var dropWatch atomic.Bool
	var gate atomic.Pointer[casGate]
	var replacement atomic.Pointer[server.Server]
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if next := replacement.Load(); next != nil {
			next.Handler.ServeHTTP(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/events") && dropWatch.Swap(false) {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.Method == http.MethodPut && dropBefore.Swap(false) {
			cutConnection(t, w)
			return
		}
		if current := gate.Load(); r.Method == http.MethodPut && current != nil {
			current.wait()
		}
		if r.Method == http.MethodPut && dropReceipt.Swap(false) {
			recorder := httptest.NewRecorder()
			app.Handler.ServeHTTP(recorder, r)
			// Deliberately end the connection after the real coordinator handles the write.
			cutConnection(t, w)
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
	exerciseEditing(t, run, batch, read, a, b, bFinal, source, target)
	exerciseAssets(t, run, write, batch, read, a, b, dir)
	exerciseRender(t, run, dir, tokenPath)
	exerciseCompoundEdits(t, run, batch, read, dir, tokenPath)
	exerciseSessions(t, ctx, run, batch, read, bin, svc.URL, a, b, dir, &dropBefore, &dropReceipt, &dropWatch, &gate)
	fresh := server.New(config.Config{AgentRoomCreateToken: createToken, StaticDir: dir})
	defer func() { _ = fresh.Close() }()
	replacement.Store(fresh)
	run(6, "UNCONFIRMED", "room", "reconnect", "--invite-file", a, "--session-file", filepath.Join(dir, "session-a"), "--request-id", "dropped-after-commit")
}

func exerciseEditing(
	t *testing.T,
	run func(int, string, ...string) testResult,
	batch func(string, map[string]string, ...map[string]any) string,
	read func(string) testResult,
	a, b string, baseline testResult, source, target string,
) {
	t.Helper()
	apply := func(path, input string, exit int, code string) testResult {
		return run(exit, code, "scene", "apply", "--invite-file", path, "--input", input, "--confirm", "room")
	}
	create := batch("element-kinds", nil,
		map[string]any{"op": "diamond", "id": "diamond", "x": 400, "y": 20, "width": 100, "height": 80},
		map[string]any{"op": "ellipse", "id": "ellipse", "x": 540, "y": 20, "width": 80, "height": 60},
		map[string]any{"op": "line", "id": "line", "x": 400, "y": 130, "points": [][]int{{0, 0}, {80, 0}}},
		map[string]any{"op": "polyline", "id": "polyline", "x": 400, "y": 145, "points": [][]int{{0, 0}, {55, 20}, {80, -10}}},
		map[string]any{"op": "freedraw", "id": "ink", "x": 400, "y": 180, "points": [][]int{{0, 0}, {8, 2}}, "pressures": []float64{0.2, 0.8}},
		map[string]any{"op": "image", "id": "image", "x": 535, "y": 150, "width": 20, "height": 20, "fileId": "pixel"},
		map[string]any{"op": "frame", "id": "frame", "x": 380, "y": 0, "width": 280, "height": 250, "text": "Example"},
		map[string]any{"op": "set-frame", "id": "image", "frame": "frame"},
		map[string]any{"op": "arrow", "id": "shape-link", "start": "diamond", "end": "ellipse"},
		map[string]any{"op": "arrow", "id": "standalone-arrow", "x": 420, "y": 195, "points": [][]int{{0, 0}, {80, 10}}},
	)
	created := apply(a, create, 0, "COMMITTED")
	ids := created.Change.IDs
	shapeScene := read(b)
	shapes := byID(t, shapeScene.Document)
	for handle, kind := range map[string]string{
		"diamond": "diamond", "ellipse": "ellipse", "line": "line", "polyline": "line",
		"ink": "freedraw", "image": "image", "frame": "frame", "shape-link": "arrow", "standalone-arrow": "arrow",
	} {
		if string(shapes[ids[handle]]["type"]) != "\""+kind+"\"" {
			t.Fatalf("%s did not round-trip as %s", handle, kind)
		}
	}
	if !bytes.Equal(shapes[ids["image"]]["frameId"], shapes[ids["frame"]]["id"]) ||
		string(shapes[ids["image"]]["fileId"]) != `"pixel"` ||
		string(shapes[ids["ink"]]["pressures"]) != `[0.2,0.8]` {
		t.Fatal("frame, image or freehand data did not round-trip")
	}

	style := batch("transform-and-group", shapeScene.Tokens,
		map[string]any{"op": "style", "id": ids["diamond"], "style": map[string]any{
			"strokeColor": "#224466", "fillStyle": "cross-hatch", "strokeStyle": "dashed", "opacity": 70,
		}},
		map[string]any{"op": "resize", "id": ids["diamond"], "width": 110, "height": 120},
		map[string]any{"op": "rotate", "id": ids["diamond"], "angle": 0.5},
		map[string]any{"op": "resize", "id": ids["line"], "width": 120, "height": 0},
		map[string]any{"op": "group", "id": "pair", "members": []string{ids["diamond"], ids["ellipse"]}},
		map[string]any{"op": "layer", "id": ids["ellipse"], "direction": "front"},
		map[string]any{"op": "lock", "id": ids["diamond"]},
	)
	styled := apply(b, style, 0, "COMMITTED")
	styledScene := read(a)
	afterStyle := byID(t, styledScene.Document)
	diamond := afterStyle[ids["diamond"]]
	if string(diamond["angle"]) != "0.5" || string(diamond["height"]) != "120" ||
		string(diamond["strokeColor"]) != `"#224466"` ||
		string(diamond["locked"]) != "true" || string(afterStyle[ids["line"]]["width"]) != "120" {
		t.Fatal("style, geometry, or locking was not applied")
	}
	if bytes.Equal(afterStyle[ids["shape-link"]]["points"], shapes[ids["shape-link"]]["points"]) {
		t.Fatal("arrow did not follow resized and rotated diamond")
	}
	groupID := styled.Change.IDs["pair"]
	if string(diamond["groupIds"]) != "[\""+groupID+"\"]" ||
		!bytes.Equal(diamond["groupIds"], afterStyle[ids["ellipse"]]["groupIds"]) {
		t.Fatal("group membership is inconsistent")
	}
	order, _ := styledScene.Document.Elements()
	if !bytes.Equal(order[len(order)-1]["id"], afterStyle[ids["ellipse"]]["id"]) {
		t.Fatal("layer command did not bring ellipse to the front")
	}

	reject := batch("atomic-rejection", styledScene.Tokens,
		map[string]any{"op": "style", "id": ids["ellipse"], "style": map[string]any{"opacity": 40}},
		map[string]any{"op": "move", "id": ids["diamond"], "x": 0, "y": 0},
	)
	apply(a, reject, 2, "INVALID_INPUT")
	if current := read(a); current.Revision != styledScene.Revision || !reflect.DeepEqual(current.Document, styledScene.Document) {
		t.Fatal("the rejected batch changed the room")
	}

	remove := batch("delete-node", styledScene.Tokens,
		map[string]any{"op": "unlock", "id": ids["diamond"]},
		map[string]any{"op": "ungroup", "id": groupID},
		map[string]any{"op": "delete", "id": source},
		map[string]any{"op": "delete", "id": ids["frame"]},
	)
	deleted := apply(a, remove, 0, "COMMITTED")
	deletedScene := read(b)
	afterDelete := byID(t, deletedScene.Document)
	if string(afterDelete[source]["isDeleted"]) != "true" ||
		string(afterDelete[ids["frame"]]["isDeleted"]) != "true" ||
		string(afterDelete[ids["image"]]["frameId"]) != "null" ||
		string(afterDelete[ids["diamond"]]["groupIds"]) != "[]" {
		t.Fatal("delete or ungroup left inconsistent state")
	}
	var detachedArrow string
	for id, element := range afterDelete {
		if bytes.Equal(element["containerId"], afterDelete[source]["id"]) && string(element["isDeleted"]) != "true" {
			t.Fatal("deleted node kept a live bound label")
		}
		if !bytes.Contains(element["endBinding"], afterDelete[target]["id"]) {
			continue
		}
		if string(element["startBinding"]) != "null" {
			t.Fatal("deleting the source should detach just its arrow endpoint")
		}
		detachedArrow = id
	}
	if detachedArrow == "" {
		t.Fatal("arrow with the surviving end binding was lost")
	}
	stale := batch("delete-race", styledScene.Tokens, map[string]any{"op": "move", "id": source, "x": 10, "y": 90})
	apply(b, stale, 5, "CONFLICT")
	tombstone := batch("edit-tombstone", deletedScene.Tokens, map[string]any{"op": "move", "id": source, "x": 10, "y": 90})
	apply(b, tombstone, 5, "TOMBSTONED")

	move := batch("move-surviving-endpoint", deletedScene.Tokens, map[string]any{"op": "move", "id": target, "x": 330, "y": 10})
	apply(b, move, 0, "COMMITTED")
	replayed := apply(a, remove, 0, "COMMITTED")
	if !replayed.Repeated || replayed.Receipt != deleted.Receipt {
		t.Fatal("replay after a later edit did not return the original delete receipt")
	}
	final := read(a)
	finalElements := byID(t, final.Document)
	if bytes.Equal(finalElements[detachedArrow]["points"], afterDelete[detachedArrow]["points"]) ||
		!bytes.Equal(finalElements[detachedArrow]["endBinding"], afterDelete[detachedArrow]["endBinding"]) {
		t.Fatal("detached arrow did not follow its surviving end binding")
	}
	if final.Revision != deletedScene.Revision+1 || !bytes.Equal(final.Document["files"], baseline.Document["files"]) ||
		!bytes.Equal(final.Document["future"], baseline.Document["future"]) {
		t.Fatal("replay or editing changed the original resources or extra data")
	}
	for _, id := range []string{"original-shape", "original-text", "original-image"} {
		if final.Tokens[id] != baseline.Tokens[id] {
			t.Fatalf("original element %s changed", id)
		}
	}
}

func byID(t *testing.T, document agentroom.Document) map[string]agentroom.Element {
	t.Helper()
	elements, err := document.Elements()
	if err != nil {
		t.Fatal(err)
	}
	index := make(map[string]agentroom.Element, len(elements))
	for _, element := range elements {
		var id string
		if err := json.Unmarshal(element["id"], &id); err != nil {
			t.Fatal(err)
		}
		index[id] = element
	}
	return index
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
