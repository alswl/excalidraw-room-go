package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
	"github.com/alswl/excalidraw-room-go/pkg/config"
	"github.com/alswl/excalidraw-room-go/pkg/server"
)

type nativePair struct {
	a, b  participant
	dir   string
	relay string
}

func startNativePair(t *testing.T, withStorage bool) nativePair {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix domain sockets")
	}
	dir, err := os.MkdirTemp("/tmp", "n396-matrix-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	binary := buildNativeTestCLI(t, ctx, dir)
	relay := server.New(config.Config{CORSOrigin: "*", StaticDir: "../../public"})
	web := httptest.NewServer(relay.Handler)
	t.Cleanup(func() { _ = relay.Close(); web.Close() })
	secret := filepath.Join(dir, "invite")
	aArgs := []string{"--create", "--invite-out", secret, "--seed", filepath.Join("testdata", "native-loop.excalidraw")}
	bArgs := []string{"--invite", secret}
	if withStorage {
		base := os.Getenv("EXCALIDRAW_TEST_STORAGE_URL")
		if base == "" {
			base = startFileAPIFixture(t, "").server.URL + "/api/v2"
		}
		aArgs = append(aArgs, "--storage-url", base)
		bArgs = append(bArgs, "--storage-url", base)
	}
	a := startParticipant(t, ctx, binary, web.URL, dir, "a", aArgs...)
	a.checkReady("explicit_new_room", 1)
	b := startParticipant(t, ctx, binary, web.URL, dir, "b", bArgs...)
	b.checkReady("scene_init", 2)
	a.checkReady("explicit_new_room", 2)
	return nativePair{a, b, dir, web.URL}
}

func (p nativePair) preview(command, op string, body map[string]any) agentroom.Plan {
	p.a.t.Helper()
	body["operation_id"] = op
	return decode[agentroom.Plan](p.a.t, p.a.command(command, 0, body).Data)
}

func (p nativePair) apply(op string) agentroom.Outcome {
	p.a.t.Helper()
	result := decode[agentroom.Outcome](p.a.t, p.a.command("commit", 6, map[string]string{"operation_id": op}).Data)
	if result.Frames != 1 || len(result.Effects) == 0 {
		p.a.t.Fatalf("commit %s did not emit a batch: %+v", op, result)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		view := p.b.inspect()
		matched := true
		for _, effect := range result.Effects {
			matched = matched && view.Depends[effect.ID] == effect.Token
		}
		if matched {
			break
		}
		if time.Now().After(deadline) {
			p.a.t.Fatalf("peer did not see %s", op)
		}
		time.Sleep(20 * time.Millisecond)
	}
	seen := decode[agentroom.Outcome](p.a.t, p.b.command("readback", 0, result).Data)
	if seen.Code != "OBSERVED" || len(seen.Items) != len(result.Effects) {
		p.a.t.Fatalf("incomplete %s readback", op)
	}
	p.a.t.Logf("%s: preview exit 0, commit exit 6 (%d frame), peer readback exit 0 (%d effects)", op, result.Frames, len(seen.Items))
	return result
}

func primitive(name, kind string, x, y float64) map[string]any {
	return map[string]any{"kind": "create", "id": name, "shape": kind, "x": x, "y": y, "width": 120, "height": 64}
}

func TestNativeDrawingMatrix(t *testing.T) {
	p := startNativePair(t, true)
	original := p.a.inspect()
	for i, kind := range []string{"rectangle", "diamond", "ellipse", "text", "line", "polyline", "arrow", "freedraw", "image", "frame"} {
		id := kind + "-1"
		shape := kind
		if kind == "polyline" {
			shape = "line"
		}
		body := primitive(id, shape, float64(40+(i%5)*170), float64(150+(i/5)*140))
		switch kind {
		case "rectangle", "diamond", "ellipse":
			body["text"] = "Label"
		case "text":
			body["text"] = "Standalone text"
		case "line":
			body["points"] = [][]float64{{0, 0}, {80, 20}}
		case "polyline", "freedraw":
			body["points"] = [][]float64{{0, 0}, {24, 30}, {57, -5}, {80, 20}}
			if kind == "freedraw" {
				body["pressures"] = []float64{.2, .4, .9, .5}
			}
		case "arrow":
			current := p.a.inspect().Depends
			body["start"] = "rectangle-1"
			body["end"] = "diamond-1"
			body["text"] = "Route"
			body["dependencies"] = map[string]string{"rectangle-1": current["rectangle-1"], "diamond-1": current["diamond-1"]}
		case "image":
			body["file"] = map[string]any{"mimeType": "image/png", "dataURL": "data:image/png;base64," + base64.StdEncoding.EncodeToString(fixturePNG(t))}
		case "frame":
			body["text"] = "Frame"
		}
		op := fmt.Sprintf("draw-%02d", i)
		if preview := p.preview("edit", op, body); len(preview.Changes) == 0 {
			t.Fatal("empty drawing preview")
		}
		p.apply(op)
		found := decode[inspected](t, p.b.command("query", 0, map[string]any{"ids": []string{id}}).Data)
		if len(found.Snapshot.Elements) != 1 {
			t.Fatalf("ID query did not find %s", id)
		}
		assertField(t, found, id, "type", shape)
		if kind == "image" {
			key := decode[string](t, elementField(found, id, "fileId"))
			asset := decode[agentroom.AssetEvidence](t, p.b.command("asset", 0, map[string]string{"file_id": key}).Data)
			if asset.Digest != nativePNGDigest || !reflect.DeepEqual(asset.ImageIDs, []string{id}) {
				t.Fatalf("image evidence: %+v", asset)
			}
		}
	}
	region := decode[inspected](t, p.b.command("query", 0, map[string]any{"region": []int{35, 145, 170, 220}}).Data)
	if region.Depends["rectangle-1"] == "" || region.Depends["image-1"] != "" {
		t.Fatal("region query returned the wrong shapes")
	}
	end := p.b.inspect()
	for key, expected := range original.Depends {
		if end.Depends[key] != expected {
			t.Fatalf("unrelated element changed: %s", key)
		}
	}
	assertField(t, end, "arrow-1-label", "text", "Route")
	assertField(t, end, "arrow-1", "startBinding", map[string]any{"elementId": "rectangle-1", "mode": "orbit", "fixedPoint": []float64{1, .5}})
}

func TestNativeStructureAndUndoMatrix(t *testing.T) {
	p := startNativePair(t, false)
	original := p.a.inspect()
	apply := func(op string, body map[string]any) {
		p.preview("edit", op, body)
		p.apply(op)
	}
	dep := func(keys ...string) map[string]string {
		tokens := p.a.inspect().Depends
		selected := make(map[string]string, len(keys))
		for _, key := range keys {
			selected[key] = tokens[key]
		}
		return selected
	}
	a := primitive("alpha", "rectangle", 20, 180)
	a["text"] = "Alpha"
	apply("add-alpha", a)
	apply("add-beta", primitive("beta", "diamond", 220, 180))
	apply("add-frame", primitive("frame-a", "frame", 0, 140))
	apply("group-ab", map[string]any{"kind": "group", "ids": []string{"alpha", "beta"}, "group": "test-group", "dependencies": dep("alpha", "beta")})
	assertField(t, p.b.inspect(), "alpha-label", "groupIds", []string{"test-group"})
	apply("move-group", map[string]any{"kind": "move", "group": "test-group", "dx": 10, "dependencies": dep("alpha", "alpha-label", "beta")})
	assertField(t, p.b.inspect(), "alpha", "x", 30.0)
	apply("move-group-back", map[string]any{"kind": "move", "group": "test-group", "dx": -10, "dependencies": dep("alpha", "alpha-label", "beta")})
	apply("attach-ab", map[string]any{"kind": "frame", "ids": []string{"alpha", "beta"}, "frame": "frame-a", "dependencies": dep("alpha", "beta", "frame-a")})
	assertField(t, p.b.inspect(), "alpha-label", "frameId", "frame-a")
	selected := decode[inspected](t, p.b.command("query", 0, map[string]any{"group_id": "test-group", "frame_id": "frame-a", "types": []string{"rectangle", "diamond"}}).Data)
	if len(selected.Depends) != 2 || selected.Depends["alpha"] == "" || selected.Depends["beta"] == "" {
		t.Fatal("group and frame query lost its scoped targets")
	}
	apply("move-frame", map[string]any{"kind": "move", "id": "frame-a", "dx": 40, "dy": 10, "dependencies": dep("frame-a")})
	assertField(t, p.b.inspect(), "alpha", "x", 60.0)
	assertField(t, p.b.inspect(), "beta", "x", 260.0)
	apply("ungroup-ab", map[string]any{"kind": "ungroup", "group": "test-group", "dependencies": dep("alpha", "alpha-label", "beta")})
	assertField(t, p.b.inspect(), "alpha-label", "groupIds", []string{})
	apply("resize-alpha", map[string]any{"kind": "resize", "id": "alpha", "width": 160, "height": 80, "dependencies": dep("alpha")})
	assertField(t, p.b.inspect(), "alpha", "width", 160.0)
	apply("rotate-beta", map[string]any{"kind": "rotate", "id": "beta", "angle": 0.5, "dependencies": dep("beta")})
	assertField(t, p.b.inspect(), "beta", "angle", 0.5)
	apply("style-alpha", map[string]any{"kind": "style", "id": "alpha", "style": map[string]any{"strokeColor": "#1075a9", "strokeWidth": 3, "opacity": 80}, "dependencies": dep("alpha")})
	assertField(t, p.b.inspect(), "alpha", "strokeColor", "#1075a9")
	apply("lock-alpha", map[string]any{"kind": "lock", "id": "alpha", "dependencies": dep("alpha")})
	assertField(t, p.b.inspect(), "alpha", "locked", true)
	if reject := p.a.command("edit", 5, map[string]any{"operation_id": "locked-move", "kind": "move", "id": "alpha", "dx": 4, "dependencies": dep("alpha")}); reject.Code != "CONFLICT" {
		t.Fatal("locked member was editable")
	}
	apply("unlock-alpha", map[string]any{"kind": "unlock", "id": "alpha", "dependencies": dep("alpha")})
	apply("bring-alpha-front", map[string]any{"kind": "order", "id": "alpha", "direction": "front", "dependencies": dep("alpha")})
	sorted := p.b.inspect().Snapshot.Elements
	if len(sorted) < 2 || decode[string](t, sorted[len(sorted)-2]["id"]) != "alpha" ||
		decode[string](t, sorted[len(sorted)-1]["id"]) != "alpha-label" {
		t.Fatal("layer move split the bound label")
	}

	clone := p.preview("edit", "copy-alpha", map[string]any{"kind": "duplicate", "id": "copy", "ids": []string{"alpha"}, "dependencies": dep("alpha")})
	if len(clone.Changes) != 2 {
		t.Fatal("copy omitted the bound label")
	}
	p.apply("copy-alpha")
	newID := clone.Changes[0].ID
	assertField(t, p.b.inspect(), clone.Changes[1].ID, "containerId", newID)
	apply("delete-alpha", map[string]any{"kind": "delete", "id": "alpha", "dependencies": dep("alpha")})
	assertField(t, p.b.inspect(), "alpha-label", "isDeleted", true)
	p.preview("undo", "undo-delete", map[string]any{"original_operation_id": "delete-alpha"})
	p.apply("undo-delete")
	assertField(t, p.b.inspect(), "alpha", "isDeleted", false)
	assertField(t, p.b.inspect(), "alpha-label", "isDeleted", false)

	p.preview("undo", "undo-with-stale-dependency", map[string]any{"original_operation_id": "undo-delete"})
	b := p.b.inspect()
	back := nativePair{p.b, p.a, p.dir, p.relay}
	back.preview("edit", "peer-label", map[string]any{"kind": "text", "id": "alpha-label", "text": "Peer", "dependencies": map[string]string{"alpha-label": b.Depends["alpha-label"]}})
	back.apply("peer-label")
	result := decode[agentroom.Outcome](t, p.a.command("commit", 5, map[string]string{"operation_id": "undo-with-stale-dependency"}).Data)
	if result.Frames != 0 || len(result.Conflicts) == 0 {
		t.Fatal("stale undo wrote or failed to report affected IDs")
	}
	assertField(t, p.a.inspect(), "alpha-label", "text", "Peer")
	if forbidden := p.b.command("undo", 1, map[string]any{"operation_id": "not-my-style", "original_operation_id": "style-alpha"}); forbidden.Code != "UNDO_UNAVAILABLE" {
		t.Fatal("another participant could access the owner's inverse")
	}
	if replace := p.a.command("edit", 1, map[string]any{"operation_id": "replace", "kind": "replace", "id": "alpha", "dependencies": dep("alpha")}); replace.Code != "UNKNOWN_DRAWING_OPERATION" {
		t.Fatal("existing-room replacement was accepted")
	}
	for key, value := range original.Depends {
		if value != p.b.inspect().Depends[key] {
			t.Fatalf("original unrelated element %s changed", key)
		}
	}
}

func TestNativeFrameMembershipPreflight(t *testing.T) {
	p := startNativePair(t, false)
	p.preview("edit", "new-frame", primitive("work", "frame", 40, 160))
	p.apply("new-frame")
	p.preview("edit", "new-child", primitive("child", "rectangle", 50, 170))
	p.apply("new-child")
	view := p.a.inspect()
	p.preview("edit", "stale-frame", map[string]any{"kind": "move", "id": "work", "dx": 20, "dependencies": map[string]string{"work": view.Depends["work"]}})
	back := nativePair{p.b, p.a, p.dir, p.relay}
	peer := p.b.inspect()
	back.preview("edit", "join-frame", map[string]any{"kind": "frame", "id": "child", "frame": "work",
		"dependencies": map[string]string{"work": peer.Depends["work"], "child": peer.Depends["child"]}})
	back.apply("join-frame")
	stale := decode[agentroom.Outcome](t, p.a.command("commit", 5, map[string]string{"operation_id": "stale-frame"}).Data)
	if stale.Frames != 0 || !reflect.DeepEqual(stale.Conflicts, []string{"child"}) {
		t.Fatalf("incoming frame membership was not detected: %+v", stale)
	}
}

func TestNativeRelativeEditSurvivesRestart(t *testing.T) {
	p := startNativePair(t, false)
	input := map[string]any{"kind": "move", "id": "original-shape", "dx": 12,
		"dependencies": map[string]string{"original-shape": p.a.inspect().Depends["original-shape"]}}
	first := p.preview("edit", "relative-durable", input)
	p.a.command("leave", 0, nil)
	waitSocketGone(t, p.a)
	p.a = startParticipant(t, p.a.ctx, p.a.binary, p.relay, p.dir, "a", "--invite", filepath.Join(p.dir, "invite"))
	p.a.checkReady("scene_init", 2)
	recovered := p.preview("edit", "relative-durable", input)
	if !reflect.DeepEqual(first, recovered) {
		t.Fatal("persisted relative preview changed its target")
	}
	p.apply("relative-durable")
	x := decode[float64](t, first.Changes[0].Set["x"])
	assertField(t, p.b.inspect(), "original-shape", "x", x)
	p.a.command("commit", 6, map[string]string{"operation_id": "relative-durable"})
	if p.a.inspect().Snapshot.WriteFrames != 1 {
		t.Fatal("repeating the original relative operation sent a second batch")
	}
}
