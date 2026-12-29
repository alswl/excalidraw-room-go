package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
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
	type pausedCommit struct {
		arrived chan struct{}
		release chan struct{}
		result  chan *httptest.ResponseRecorder
	}
	var hold atomic.Pointer[pausedCommit]
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gate := hold.Load(); r.Method == http.MethodPut && gate != nil {
			data, err := io.ReadAll(r.Body)
			var input agentroom.Commit
			if err != nil || json.Unmarshal(data, &input) != nil {
				t.Error("could not inspect the loopback commit")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(data))
			if input.ID == "translate-in-flight" && hold.CompareAndSwap(gate, nil) {
				close(gate.arrived)
				select {
				case <-gate.release:
				case <-r.Context().Done():
					return
				}
				result := httptest.NewRecorder()
				app.Handler.ServeHTTP(result, r)
				w.Header().Set("Content-Type", result.Header().Get("Content-Type"))
				w.WriteHeader(result.Code)
				_, _ = w.Write(result.Body.Bytes())
				gate.result <- result
				return
			}
		}
		app.Handler.ServeHTTP(w, r)
	}))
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
	t.Run("frame_translation_moves_unselected_member", func(t *testing.T) {
		rect := func(id string, x, y int) map[string]any {
			return map[string]any{"op": "rectangle", "id": id, "x": x, "y": y, "width": 30, "height": 30}
		}
		label := func(id, container string) map[string]any {
			return map[string]any{"op": "text", "id": id, "container": container, "text": "FLOW"}
		}
		arrow := func(id, start, end string) map[string]any {
			return map[string]any{"op": "arrow", "id": id, "start": start, "end": end}
		}
		created := apply(a, "create-translation-fixture", false, frame("moving-frame"), frame("nested-frame"),
			rect("moving-member", 70, 70), rect("nested-member", 130, 70), rect("peer-endpoint", 360, 70),
			setFrame("nested-frame", "moving-frame"), setFrame("moving-member", "moving-frame"),
			setFrame("nested-member", "nested-frame"), label("member-label", "moving-member"),
			arrow("internal-arrow", "moving-member", "nested-member"), label("internal-label", "internal-arrow"),
			arrow("crossing-arrow", "nested-member", "peer-endpoint"), label("crossing-label", "crossing-arrow"))
		ids := created.Change.IDs
		frameID, memberID := ids["moving-frame"], ids["moving-member"]
		move := map[string]any{"op": "move", "id": frameID, "x": 30, "y": 40}
		batch := func(id string, expect map[string]string, ops ...map[string]any) string {
			t.Helper()
			data, err := json.Marshal(map[string]any{"protocol": 1, "id": id, "expect": expect, "ops": ops})
			if err != nil {
				t.Fatal(err)
			}
			return write(id+".json", data)
		}
		applyBatch := func(input string, exit int, code string, flags ...string) testResult {
			t.Helper()
			args := []string{"scene", "apply", "--invite-file", a, "--input", input}
			return run(exit, code, append(args, flags...)...)
		}
		before := read(a)
		beforeIndex := byID(t, before.Document)
		var affected []string
		for _, handle := range []string{"moving-frame", "nested-frame", "moving-member", "nested-member",
			"member-label", "internal-arrow", "internal-label", "crossing-arrow", "crossing-label"} {
			affected = append(affected, ids[handle])
		}
		slices.Sort(affected)

		for _, handle := range []string{"nested-member", "crossing-label", "peer-endpoint"} {
			state := read(b)
			delete(state.Tokens, ids[handle])
			request := "missing-" + handle
			applyBatch(batch(request, state.Tokens, move), 5, "CONFLICT", "--confirm", "room")
			run(6, "UNCONFIRMED", "request", "status", "--invite-file", b, "--id", request)
			assertUnchanged(before)
		}
		input := batch("translate-frame", before.Tokens, move)
		preview := applyBatch(input, 0, "PREVIEW", "--dry-run")
		assertUnchanged(before)
		moved := applyBatch(input, 0, "COMMITTED", "--confirm", "room", "--history", history)
		after := read(b)
		index := byID(t, after.Document)
		if !near(index[memberID]["x"], 100) || !near(index[memberID]["y"], 110) {
			t.Fatalf("frame move committed but omitted its unselected member: affected=%v member=(%s,%s) want=(100,110)",
				moved.Change.Affected, index[memberID]["x"], index[memberID]["y"])
		}
		if after.Revision != before.Revision+1 || !slices.Equal(moved.Change.Affected, affected) ||
			!reflect.DeepEqual(preview.Change, moved.Change) ||
			!reflect.DeepEqual(after.Document, read(a).Document) {
			t.Fatal("frame preview, commit, and both reads disagree on the translation")
		}
		for _, handle := range []string{"nested-frame", "nested-member", "member-label", "internal-arrow", "internal-label"} {
			id := ids[handle]
			for coord, delta := range map[string]float64{"x": 30, "y": 40} {
				var original float64
				if json.Unmarshal(beforeIndex[id][coord], &original) != nil || !near(index[id][coord], original+delta) {
					t.Fatalf("%s did not translate once on %s", handle, coord)
				}
			}
		}
		internal, crossing := ids["internal-arrow"], ids["crossing-arrow"]
		if !bytes.Equal(index[internal]["points"], beforeIndex[internal]["points"]) ||
			bytes.Equal(index[crossing]["points"], beforeIndex[crossing]["points"]) ||
			bindingTarget(index[crossing], "startBinding") != ids["nested-member"] ||
			bindingTarget(index[crossing], "endBinding") != ids["peer-endpoint"] ||
			!referenceExists(index[ids["peer-endpoint"]], crossing, "arrow") {
			t.Fatal("frame move changed an internal route or lost a crossing binding")
		}
		for _, id := range []string{"original", ids["peer-endpoint"], oldFrame} {
			if !reflect.DeepEqual(beforeIndex[id], index[id]) || before.Tokens[id] != after.Tokens[id] {
				t.Fatalf("original element %s or its token changed", id)
			}
		}
		if !bytes.Equal(before.Document["extension"], after.Document["extension"]) {
			t.Fatal("frame movement changed the original document extension")
		}

		result := run(0, "COMMITTED", "scene", "undo", "--invite-file", a, "--history", history,
			"--id", "undo-frame-translation", "--confirm", "room")
		restored := byID(t, read(b).Document)
		if !slices.Equal(result.Change.Affected, affected) {
			t.Fatal("undo scope differed from preview and commit")
		}
		for _, id := range affected {
			for key, value := range beforeIndex[id] {
				if key == "version" || key == "versionNonce" || key == "updated" {
					continue
				}
				if !bytes.Equal(value, restored[id][key]) {
					t.Fatalf("undo did not restore %s.%s", id, key)
				}
			}
		}

		group := apply(a, "group-frame-selection", false,
			map[string]any{"op": "group", "id": "selection", "members": []string{frameID, memberID}}).Change.IDs["selection"]
		apply(a, "translate-group-selection", true, map[string]any{"op": "group-move", "id": group,
			"members": []string{frameID, memberID}, "x": 30, "y": 40})
		groupMoved := read(b)
		index = byID(t, groupMoved.Document)
		if !near(index[memberID]["x"], 100) || !near(index[memberID]["y"], 110) ||
			!near(index[ids["nested-member"]]["x"], 160) || !near(index[ids["nested-member"]]["y"], 110) {
			t.Fatal("explicit selection moved a member twice or missed an implicit descendant")
		}
		apply(b, "join-translated-frame", false, setFrame("original", frameID))
		joined := read(b)
		if joined.Tokens[frameID] != groupMoved.Tokens[frameID] {
			t.Fatal("adding a member should leave the frame's token unchanged")
		}
		undo(5, "CONFLICT", "undo-with-new-frame-member")
		assertUnchanged(joined)
		apply(b, "leave-translated-frame", false, setFrame("original", ""))
		old := read(a)
		apply(b, "peer-edits-member", false, map[string]any{"op": "style", "id": memberID,
			"style": map[string]any{"opacity": 80}})
		newer := read(b)
		if newer.Tokens[frameID] != old.Tokens[frameID] {
			t.Fatal("the peer edit unexpectedly touched the frame")
		}
		stale := batch("translate-stale-frame", old.Tokens, map[string]any{"op": "move", "id": frameID, "x": 40, "y": 50})
		applyBatch(stale, 5, "CONFLICT", "--confirm", "room")
		assertUnchanged(newer)
		undo(5, "CONFLICT", "undo-with-edited-frame-member")
		assertUnchanged(newer)
		gate := &pausedCommit{make(chan struct{}), make(chan struct{}), make(chan *httptest.ResponseRecorder, 1)}
		hold.Store(gate)
		inFlight := batch("translate-in-flight", newer.Tokens,
			map[string]any{"op": "move", "id": frameID, "x": 45, "y": 55})
		resultCh := make(chan struct {
			out []byte
			err error
		}, 1)
		go func() {
			out, err := exec.CommandContext(ctx, bin, "scene", "apply", "--invite-file", a, "--input", inFlight,
				"--confirm", "room", "--server", svc.URL).CombinedOutput()
			resultCh <- struct {
				out []byte
				err error
			}{out, err}
		}()
		select {
		case <-gate.arrived:
		case <-ctx.Done():
			t.Fatal("frame translation did not reach the commit barrier")
		}
		apply(b, "peer-edits-during-frame-submit", false, map[string]any{"op": "style", "id": ids["nested-member"],
			"style": map[string]any{"opacity": 70}})
		atBarrier := read(b)
		close(gate.release)
		select {
		case response := <-gate.result:
			var failure agentroom.Failure
			if response.Code != http.StatusConflict || json.Unmarshal(response.Body.Bytes(), &failure) != nil || failure.Code != "HEAD_MOVED" {
				t.Fatalf("stale proposal received HTTP %d %s", response.Code, response.Body.Bytes())
			}
			t.Logf("paused frame PUT returned HTTP %d %s", response.Code, response.Body.Bytes())
		case <-ctx.Done():
			t.Fatal("stale proposal did not receive a coordinator decision")
		}
		select {
		case result := <-resultCh:
			exit, ok := result.err.(*exec.ExitError)
			var response testResult
			t.Logf("excalidraw-cli scene apply --invite-file %s --input %s --confirm room --server %s\nexit=%v\n%s",
				a, inFlight, svc.URL, result.err, result.out)
			if !ok || exit.ExitCode() != 5 || json.Unmarshal(result.out, &response) != nil || response.Code != "CONFLICT" {
				t.Fatal("client failed to reject a stale descendant after CAS revalidation")
			}
		case <-ctx.Done():
			t.Fatal("moving client did not finish after CAS revalidation")
		}
		run(6, "UNCONFIRMED", "request", "status", "--invite-file", b, "--id", "translate-in-flight")
		assertUnchanged(atBarrier)
		t.Log("frame translation preserved unrelated content, verified nine affected objects, and rejected missing and concurrently changed closure tokens")
	})
}
