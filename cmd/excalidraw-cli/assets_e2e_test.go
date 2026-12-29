package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
)

func exerciseAssets(
	t *testing.T,
	run func(int, string, ...string) testResult,
	write func(string, any) string,
	batch func(string, map[string]string, ...map[string]any) string,
	read func(string) testResult,
	a, b, dir string,
) {
	t.Helper()
	before := read(a)
	pixel := image.NewRGBA(image.Rect(0, 0, 1, 1))
	pixel.SetRGBA(0, 0, color.RGBA{255, 30, 80, 255})
	var pngData bytes.Buffer
	if err := png.Encode(&pngData, pixel); err != nil {
		t.Fatal(err)
	}
	url := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngData.Bytes())
	source := write("import.excalidraw", map[string]any{
		"type": "excalidraw", "version": 2, "future": map[string]any{"imported": json.Number("9007199254741009")},
		"elements": []map[string]any{
			{"id": "original-shape", "type": "rectangle", "x": 30, "y": 35, "width": 50, "height": 50, "groupIds": []string{"imported-group"}, "future": map[string]any{"sentinel": true},
				"boundElements": []map[string]string{{"id": "import-arrow", "type": "arrow", "future": "keep"}}},
			{"id": "import-target", "type": "rectangle", "x": 180, "y": 35, "width": 50, "height": 50, "groupIds": []string{"imported-group"},
				"boundElements": []map[string]string{{"id": "import-arrow", "type": "arrow"}}},
			{"id": "import-arrow", "type": "arrow", "x": 84, "y": 60, "width": 92, "height": 0, "points": [][]int{{0, 0}, {92, 0}},
				"startBinding": map[string]any{"elementId": "original-shape", "focus": 0, "gap": 4, "future": true},
				"endBinding":   map[string]any{"elementId": "import-target", "focus": 0, "gap": 4}},
			{"id": "import-image", "type": "image", "x": 180, "y": 120, "width": 50, "height": 50, "fileId": "pixel"},
		},
		"files": map[string]any{"pixel": map[string]string{
			"id": "pixel", "mimeType": "image/png", "dataURL": url, "extension": "retain",
		}},
	})
	invalid := write("duplicate-in-source.excalidraw", map[string]any{
		"type": "excalidraw", "version": 2,
		"elements": []map[string]string{{"id": "dup", "type": "text"}, {"id": "dup", "type": "image"}},
	})
	run(2, "INVALID_INPUT", "scene", "import", "--invite-file", a, "--id", "bad", "--input", invalid, "--confirm", "room")
	importScene := func(exit int, code, id string, flags ...string) testResult {
		return run(exit, code, append([]string{"scene", "import", "--invite-file", a, "--id", id, "--input", source}, flags...)...)
	}
	preview := importScene(0, "PREVIEW", "merge-one", "--dry-run")
	if current := read(b); !reflect.DeepEqual(current.Document, before.Document) || current.Revision != before.Revision {
		t.Fatal("merge preview or invalid import mutated the room")
	}
	merged := importScene(0, "COMMITTED", "merge-one", "--confirm", "room")
	for _, pair := range [][2]any{{preview.Change.IDs, merged.Change.IDs}, {preview.Change.FileIDs, merged.Change.FileIDs}} {
		if !reflect.DeepEqual(pair[0], pair[1]) {
			t.Fatal("import preview mapping differed from commit")
		}
	}
	if merged.Change.IDs["original-shape"] == "original-shape" || merged.Change.FileIDs["pixel"] == "pixel" {
		t.Fatal("element or file collision was not remapped")
	}
	m1 := read(b)
	assertImported(t, m1.Document, before, merged.Change, url)
	collisions := importScene(0, "COMMITTED", "merge-two", "--confirm", "room")
	m2 := read(b)
	assertImported(t, m2.Document, before, collisions.Change, url)
	if collisions.Change.IDs["import-arrow"] == merged.Change.IDs["import-arrow"] ||
		collisions.Change.GroupIDs["imported-group"] == merged.Change.GroupIDs["imported-group"] ||
		collisions.Change.FileIDs["pixel"] == merged.Change.FileIDs["pixel"] {
		t.Fatal("repeated source IDs collided with a prior import")
	}
	again := importScene(0, "COMMITTED", "merge-one", "--confirm", "room")
	status := run(0, "COMMITTED", "request", "status", "--invite-file", b, "--id", "merge-one")
	replayed := read(a)
	if !again.Repeated || again.Receipt != merged.Receipt || status.Receipt != merged.Receipt ||
		!reflect.DeepEqual(again.Change, merged.Change) || !reflect.DeepEqual(status.Change, merged.Change) ||
		replayed.Revision != m2.Revision || !equalDocument(replayed.Document, m2.Document) {
		t.Fatal("repeated merge did not return the first proposal's element, group and file mappings")
	}
	t.Log("merge status and replay returned first element, group and file mappings after a second collision")

	members := []string{merged.Change.IDs["original-shape"], merged.Change.IDs["import-target"], merged.Change.IDs["import-arrow"], merged.Change.IDs["import-image"]}
	copyInput := batch("copy-imported", m2.Tokens, map[string]any{"op": "copy", "id": "selection", "members": members})
	copyResult := run(0, "COMMITTED", "scene", "apply", "--invite-file", b, "--input", copyInput, "--confirm", "room")
	copyIDs := copyResult.Change.Copies["selection"]
	copied := read(a)
	copyElements := byID(t, copied.Document)
	for _, id := range members {
		if copied.Tokens[id] != m2.Tokens[id] || copyIDs[id] == "" || copyIDs[id] == id {
			t.Fatalf("copy changed or failed to duplicate %q", id)
		}
	}
	arrow := copyElements[copyIDs[members[2]]]
	if !bytes.Contains(arrow["startBinding"], copyElements[copyIDs[members[0]]]["id"]) ||
		!bytes.Contains(arrow["endBinding"], copyElements[copyIDs[members[1]]]["id"]) ||
		!bytes.Contains(copyElements[copyIDs[members[0]]]["boundElements"], arrow["id"]) ||
		!bytes.Equal(copyElements[copyIDs[members[3]]]["fileId"], copyElements[members[3]]["fileId"]) {
		t.Fatal("copy did not retain internal bindings and asset references")
	}

	exported := filepath.Join(dir, "roundtrip.excalidraw")
	run(0, "OK", "scene", "export", "--invite-file", b, "--output", exported)
	data, err := os.ReadFile(exported)
	if err != nil {
		t.Fatal(err)
	}
	roundtrip, err := agentroom.ReadDocument(data)
	if err != nil || !reflect.DeepEqual(roundtrip, copied.Document) {
		t.Fatal("export did not round-trip the document")
	}
	run(7, "IO_ERROR", "scene", "export", "--invite-file", b, "--output", exported)
	if after, err := os.ReadFile(exported); err != nil || !bytes.Equal(after, data) {
		t.Fatal("existing export was changed")
	}

	historyA, historyB := filepath.Join(dir, "agent-a.history"), filepath.Join(dir, "agent-b.history")
	style := func(id, element, color string, state testResult) string {
		return batch(id, state.Tokens, map[string]any{"op": "style", "id": element, "style": map[string]string{"strokeColor": color}})
	}
	apply := func(invite, input, history string) {
		flags := []string{"scene", "apply", "--invite-file", invite, "--input", input, "--confirm", "room"}
		if history != "" {
			flags = append(flags, "--history", history)
		}
		run(0, "COMMITTED", flags...)
	}
	undo := func(exit int, code, id, invite, history string) testResult {
		return run(exit, code, "scene", "undo", "--invite-file", invite, "--history", history, "--id", id, "--confirm", "room")
	}
	own := members[0]
	ownInput := style("own-style", own, "#556677", copied)
	run(2, "INVALID_INPUT", "scene", "apply", "--invite-file", a, "--input", ownInput, "--history", historyA, "--dry-run")
	run(0, "PREVIEW", "scene", "apply", "--invite-file", a, "--input", ownInput, "--dry-run")
	if _, err := os.Stat(historyA); !errors.Is(err, os.ErrNotExist) || read(b).Revision != copied.Revision {
		t.Fatal("preview created history or changed the room")
	}
	apply(a, ownInput, historyA)
	undo(2, "NO_UNDO", "b-undo", b, historyB)
	apply(b, style("peer-unrelated", "original-shape", "#112233", read(b)), historyB)
	peerChanged := read(a)
	undone := undo(0, "COMMITTED", "undo-own", a, historyA)
	replay := undo(0, "COMMITTED", "undo-own", a, historyA)
	if !replay.Repeated || replay.Receipt != undone.Receipt {
		t.Fatal("undo replay did not return the original outcome")
	}
	afterUndo := read(b)
	if afterUndo.Tokens["original-shape"] != peerChanged.Tokens["original-shape"] ||
		!bytes.Equal(byID(t, afterUndo.Document)[own]["strokeColor"], copyElements[own]["strokeColor"]) {
		t.Fatal("undo did not restore the local edit while preserving the peer edit")
	}
	apply(a, style("own-before-peer", own, "#8899aa", afterUndo), historyA)
	apply(b, style("peer-same-object", own, "#bbccdd", read(b)), historyB)
	peerLast := read(a)
	undo(5, "CONFLICT", "undo-stale", a, historyA)
	afterConflict := read(b)
	if !reflect.DeepEqual(afterConflict.Document, peerLast.Document) || afterConflict.Revision != peerLast.Revision {
		t.Fatal("stale undo changed the peer's edit")
	}

	importScene(2, "CONFIRMATION_REQUIRED", "replace", "--replace")
	replacePreview := importScene(0, "PREVIEW", "replace", "--replace", "--dry-run")
	if replacePreview.Change.ReplaceToken == "" || read(a).Revision != peerLast.Revision {
		t.Fatal("replace preview changed the room or failed to bind confirmation")
	}
	apply(b, style("peer-after-replace-preview", own, "#002244", peerLast), historyB)
	importScene(2, "CONFIRMATION_REQUIRED", "replace", "--replace", "--confirm", replacePreview.Change.ReplaceToken)
	fresh := importScene(0, "PREVIEW", "replace", "--replace", "--dry-run")
	replaced := importScene(0, "COMMITTED", "replace", "--replace", "--confirm", fresh.Change.ReplaceToken)
	final := read(b)
	finalElements := byID(t, final.Document)
	if final.Revision != fresh.Change.BaseRevision+1 || string(finalElements["original-shape"]["isDeleted"]) != "true" ||
		string(finalElements[replaced.Change.IDs["original-shape"]]["isDeleted"]) == "true" {
		t.Fatal("confirmed replace did not tombstone the old elements and install the new ones")
	}
	var prior agentroom.Document
	if json.Unmarshal(final.Document["x-agentroom-prior-replace"], &prior) != nil ||
		!bytes.Equal(prior["future"], before.Document["future"]) {
		t.Fatal("replace did not retain the prior extension metadata")
	}
}

func assertImported(t *testing.T, document agentroom.Document, before testResult, change agentroom.Change, imageURL string) {
	t.Helper()
	elements := byID(t, document)
	old := byID(t, before.Document)["original-shape"]
	if !reflect.DeepEqual(elements["original-shape"], old) {
		t.Fatal("import overwrote the original element")
	}
	box, arrow, image := elements[change.IDs["original-shape"]], elements[change.IDs["import-arrow"]], elements[change.IDs["import-image"]]
	if string(box["future"]) != `{"sentinel":true}` ||
		!bytes.Contains(box["boundElements"], arrow["id"]) || !bytes.Contains(box["boundElements"], []byte(`"future":"keep"`)) ||
		!bytes.Contains(arrow["startBinding"], box["id"]) ||
		!bytes.Contains(arrow["startBinding"], []byte(`"future":true`)) {
		t.Fatal("known binding remap or unknown element fields did not survive")
	}
	var files, original map[string]map[string]string
	if json.Unmarshal(document["files"], &files) != nil || json.Unmarshal(before.Document["files"], &original) != nil {
		t.Fatal("file table is invalid")
	}
	id := change.FileIDs["pixel"]
	if string(image["fileId"]) != "\""+id+"\"" || files[id]["id"] != id || files[id]["dataURL"] != imageURL ||
		files[id]["extension"] != "retain" || !reflect.DeepEqual(files["pixel"], original["pixel"]) ||
		!bytes.Equal(document["future"], before.Document["future"]) {
		t.Fatal("image reference, data, or original metadata did not survive")
	}
}
