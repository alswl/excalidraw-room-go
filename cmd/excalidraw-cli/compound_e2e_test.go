package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
)

func exerciseCompoundEdits(
	t *testing.T,
	run func(int, string, ...string) testResult,
	batch func(string, map[string]string, ...map[string]any) string,
	read func(string) testResult,
	dir, tokenPath string,
) {
	t.Helper()
	a := filepath.Join(dir, "compound-a.invite")
	b := filepath.Join(dir, "compound-b.invite")
	run(0, "OK", "room", "create", "--create-token-file", tokenPath, "--invite-out", a)
	if err := os.WriteFile(b, fileBytes(t, a), 0600); err != nil {
		t.Fatal(err)
	}
	run(0, "OK", "room", "join", "--invite-file", b)
	apply := func(invite string, exit int, code, id string, prior testResult, ops ...map[string]any) testResult {
		t.Helper()
		input := batch(id, prior.Tokens, ops...)
		return run(exit, code, "scene", "apply", "--invite-file", invite, "--input", input, "--confirm", "room")
	}
	state := read(a)
	rect := func(id string, x int) map[string]any {
		return map[string]any{"op": "rectangle", "id": id, "x": x, "y": 20, "width": 40, "height": 30}
	}
	bind := func(id, slot, target string) map[string]any {
		return map[string]any{"op": "bind", "id": id, "slot": slot, "target": target}
	}
	seed := apply(a, 0, "COMMITTED", "compound-seed", state,
		rect("node-a", 10), rect("node-b", 90), rect("external", 210), rect("original", 310),
		map[string]any{"op": "frame", "id": "frame", "x": 0, "y": 0, "width": 300, "height": 180},
		map[string]any{"op": "arrow", "id": "connector", "x": 40, "y": 80, "points": [][]int{{0, 0}, {100, 0}}},
		map[string]any{"op": "text", "id": "label", "x": 10, "y": 100, "text": "FLOW"},
		map[string]any{"op": "group", "id": "inner", "members": []string{"node-a", "node-b"}},
		map[string]any{"op": "group", "id": "outer", "members": []string{"node-a", "node-b", "external"}},
		map[string]any{"op": "set-frame", "id": "connector", "frame": "frame"})
	ids := seed.Change.IDs
	left, right, external, arrow, label := ids["node-a"], ids["node-b"], ids["external"], ids["connector"], ids["label"]
	state = read(b)
	linked := apply(b, 0, "COMMITTED", "bind-separate", state, bind(arrow, "start", left), bind(arrow, "end", right), bind(label, "container", arrow))
	if linked.Receipt.Revision != state.Revision+1 {
		t.Fatal("binding batch did not commit once")
	}
	state = read(a)
	index := byID(t, state.Document)
	if bindingTarget(index[arrow], "startBinding") != left || bindingTarget(index[arrow], "endBinding") != right ||
		!referenceExists(index[left], arrow, "arrow") || !referenceExists(index[right], arrow, "arrow") ||
		!referenceExists(index[arrow], label, "text") || !bytes.Equal(index[label]["containerId"], index[arrow]["id"]) {
		t.Fatal("the independent bind did not write both directions")
	}

	apply(a, 0, "COMMITTED", "retarget", state, bind(arrow, "end", external), bind(label, "container", right))
	state = read(b)
	index = byID(t, state.Document)
	if bindingTarget(index[arrow], "startBinding") != left || bindingTarget(index[arrow], "endBinding") != external ||
		referenceExists(index[right], arrow, "arrow") || !referenceExists(index[external], arrow, "arrow") ||
		referenceExists(index[arrow], label, "text") || !referenceExists(index[right], label, "text") || !bytes.Equal(index[right]["groupIds"], index[label]["groupIds"]) {
		t.Fatal("retarget did not remove the old and install the new reverse relations")
	}
	apply(b, 0, "COMMITTED", "detach-start", state, map[string]any{"op": "unbind", "id": arrow, "slot": "start"})
	state = read(a)
	index = byID(t, state.Document)
	if bindingTarget(index[arrow], "startBinding") != "" || bindingTarget(index[arrow], "endBinding") != external ||
		referenceExists(index[left], arrow, "arrow") {
		t.Fatal("detaching one endpoint did not preserve the other")
	}
	apply(a, 0, "COMMITTED", "restore-start", state, bind(arrow, "start", left))
	state = read(b)
	index = byID(t, state.Document)

	// External retention preserves the existing objects and adds only the
	// reciprocal records required by the new arrow.
	copied := apply(b, 0, "COMMITTED", "retain-external", state,
		map[string]any{"op": "copy", "id": "kept", "members": []string{arrow}, "external": "retain"})
	copyID := copied.Change.Copies["kept"][arrow]
	retained := read(a)
	retainedIndex := byID(t, retained.Document)
	if copyID == "" || bindingTarget(retainedIndex[copyID], "startBinding") != left ||
		bindingTarget(retainedIndex[copyID], "endBinding") != external ||
		!bytes.Equal(retainedIndex[copyID]["frameId"], index[arrow]["frameId"]) ||
		!referenceExists(retainedIndex[left], copyID, "arrow") || !referenceExists(retainedIndex[external], copyID, "arrow") ||
		state.Tokens[arrow] != retained.Tokens[arrow] || state.Tokens[ids["frame"]] != retained.Tokens[ids["frame"]] ||
		state.Tokens[ids["original"]] != retained.Tokens[ids["original"]] {
		t.Fatal("retained copy lost a valid reference or modified unrelated content")
	}
	for _, target := range []string{left, external} {
		for key, value := range index[target] {
			if slices.Contains([]string{"boundElements", "version", "versionNonce", "updated"}, key) {
				continue
			}
			if !bytes.Equal(retainedIndex[target][key], value) {
				t.Fatalf("retained copy changed target field %s", key)
			}
		}
	}
	detached := apply(a, 0, "COMMITTED", "detach-external", retained,
		map[string]any{"op": "copy", "id": "detached", "members": []string{arrow}, "external": "detach"})
	state = read(b)
	index = byID(t, state.Document)
	detachedID := detached.Change.Copies["detached"][arrow]
	if detachedID == "" || bindingTarget(index[detachedID], "startBinding") != "" || bindingTarget(index[detachedID], "endBinding") != "" ||
		string(index[detachedID]["frameId"]) != "null" || state.Tokens[left] != retained.Tokens[left] || state.Tokens[external] != retained.Tokens[external] {
		t.Fatal("detached copy wrote an external reference")
	}

	rejected := func(id string, exit int, code string, ops ...map[string]any) {
		t.Helper()
		apply(a, exit, code, id, state, ops...)
		run(6, "UNCONFIRMED", "request", "status", "--invite-file", b, "--id", id)
		after := read(b)
		if after.Revision != state.Revision || !equalDocument(after.Document, state.Document) {
			t.Fatal("a rejected composite operation changed the room")
		}
	}
	rejected("occupied-external-label", 5, "CONFLICT", map[string]any{"op": "copy", "id": "occupied", "members": []string{label}, "external": "retain"})
	rejected("invalid-late-binding", 2, "INVALID_INPUT",
		map[string]any{"op": "style", "id": external, "style": map[string]any{"opacity": 80}}, bind(arrow, "end", copyID))
	rejected("incomplete-group-members", 5, "CONFLICT", map[string]any{"op": "group-move", "id": ids["inner"], "members": []string{left}, "x": 20, "y": 10})

	group := ids["inner"]
	members := []string{left, right}
	ops := []map[string]any{
		{"op": "group-move", "id": group, "members": members, "x": 20, "y": 10},
		{"op": "group-resize", "id": group, "members": members, "scale": 2, "x": 0, "y": 0},
		{"op": "group-rotate", "id": group, "members": members, "angle": 1.5707963267948966, "x": 0, "y": 0},
		{"op": "group-layer", "id": group, "members": members, "direction": "front"},
	}
	input := batch("compound-transform", state.Tokens, ops...)
	preview := run(0, "PREVIEW", "scene", "apply", "--invite-file", b, "--input", input, "--dry-run")
	if !slices.Contains(preview.Change.Affected, arrow) || !slices.Contains(preview.Change.Affected, label) ||
		preview.Change.Dependencies[external] != state.Tokens[external] ||
		read(a).Revision != state.Revision {
		t.Fatal("preview omitted changed binding dependencies or wrote the batch")
	}
	journal := filepath.Join(dir, "compound.history")
	changed := run(0, "COMMITTED", "scene", "apply", "--invite-file", b, "--input", input, "--history", journal, "--confirm", "room")
	after := read(a)
	final := byID(t, after.Document)
	if after.Revision != state.Revision+1 || changed.Receipt.Revision != after.Revision ||
		string(final[left]["width"]) != "80" || !near(final[left]["x"], -130) ||
		!near(final[left]["y"], 70) || string(final[label]["fontSize"]) != "40" ||
		bindingTarget(final[arrow], "startBinding") != left || bindingTarget(final[arrow], "endBinding") != external ||
		bytes.Equal(final[arrow]["points"], index[arrow]["points"]) || state.Tokens[ids["original"]] != after.Tokens[ids["original"]] {
		t.Fatal("compound transform, relation closure or unrelated token was incorrect")
	}
	order, _ := after.Document.Elements()
	var withinOuter []string
	for _, element := range order {
		id := elementString(element, "id")
		if slices.Contains([]string{left, right, external}, id) {
			withinOuter = append(withinOuter, id)
		}
	}
	if !slices.Equal(withinOuter, []string{external, left, right}) {
		t.Fatalf("layering a nested group did not preserve its order inside its parent: %v", withinOuter)
	}
	inside := run(0, "OK", "scene", "query", "--invite-file", b, "--region=-119,65,-115,70")
	outside := run(0, "OK", "scene", "query", "--invite-file", b, "--region=-129,75,-125,80")
	if !slices.ContainsFunc(inside.Matches, func(item agentroom.Inspection) bool { return elementString(item.Element, "id") == left }) ||
		slices.ContainsFunc(outside.Matches, func(item agentroom.Inspection) bool { return elementString(item.Element, "id") == left }) {
		t.Fatal("region queries did not use the rotated bounds")
	}
	run(0, "COMMITTED", "scene", "undo", "--invite-file", b, "--history", journal, "--id", "undo-compound", "--confirm", "room")
	undone := read(a)
	restored := byID(t, undone.Document)
	if !bytes.Equal(restored[left]["x"], index[left]["x"]) ||
		!bytes.Equal(restored[arrow]["points"], index[arrow]["points"]) ||
		!bytes.Equal(restored[label]["fontSize"], index[label]["fontSize"]) ||
		undone.Tokens[ids["original"]] != state.Tokens[ids["original"]] {
		t.Fatal("undo failed to restore compound geometry and preserve the original")
	}
	newLabel := apply(a, 0, "COMMITTED", "create-group-label", undone,
		map[string]any{"op": "text", "id": "new-label", "container": left, "text": "L"})
	leftLabel := newLabel.Change.IDs["new-label"]
	current := read(b)
	withoutLabel := read(b)
	delete(withoutLabel.Tokens, leftLabel)
	apply(b, 5, "CONFLICT", "ungroup-without-label-token", withoutLabel, map[string]any{"op": "ungroup", "id": group})
	if unchanged := read(a); unchanged.Revision != current.Revision || !equalDocument(unchanged.Document, current.Document) {
		t.Fatal("ungroup with a missing label token changed the scene")
	}
	for _, tc := range []struct {
		id, suffix string
		want       []string
	}{
		{group, "inner", []string{ids["outer"]}},
		{ids["outer"], "outer", []string{}},
	} {
		apply(b, 0, "COMMITTED", "ungroup-with-labels-"+tc.suffix, current, map[string]any{"op": "ungroup", "id": tc.id})
		current = read(a)
		elements := byID(t, current.Document)
		expected, _ := json.Marshal(tc.want)
		for _, id := range []string{left, right, leftLabel, label} {
			if !bytes.Equal(elements[id]["groupIds"], expected) {
				t.Fatalf("group %s left inconsistent membership on %s", tc.suffix, id)
			}
		}
		if !referenceExists(elements[left], leftLabel, "text") || !referenceExists(elements[right], label, "text") {
			t.Fatal("ungroup removed a bound label")
		}
	}
	t.Log("created and rebound labels share nested membership and both ungroup operations preserve reciprocal bindings")

	mixed := apply(a, 0, "COMMITTED", "mixed-group-seed", current,
		map[string]any{"op": "ellipse", "id": "oval", "x": 600, "y": 40, "width": 100, "height": 30},
		map[string]any{"op": "diamond", "id": "kite", "x": 780, "y": 50, "width": 90, "height": 70},
		map[string]any{"op": "polyline", "id": "path", "x": 710, "y": 66, "points": [][]int{{0, 0}, {44, -19}, {57, 7}}},
		map[string]any{"op": "rotate", "id": "oval", "angle": .42},
		map[string]any{"op": "rotate", "id": "kite", "angle": .72},
		map[string]any{"op": "rotate", "id": "path", "angle": .18},
		map[string]any{"op": "group", "id": "mixed", "members": []string{"oval", "kite", "path"}})
	mixedIDs := mixed.Change.IDs
	mixedMembers := []string{mixedIDs["oval"], mixedIDs["kite"], mixedIDs["path"]}
	box := [4]float64{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
	queried := run(0, "OK", "scene", "query", "--invite-file", b, "--region=550,-20,920,150")
	originalBounds := make(map[string][4]float64)
	for _, item := range queried.Matches {
		id := elementString(item.Element, "id")
		if slices.Contains(mixedMembers, id) {
			originalBounds[id] = item.Bounds
			box = [4]float64{min(box[0], item.Bounds[0]), min(box[1], item.Bounds[1]),
				max(box[2], item.Bounds[2]), max(box[3], item.Bounds[3])}
		}
	}
	if len(originalBounds) != len(mixedMembers) {
		t.Fatal("query missed a mixed geometry member")
	}
	pivot := [2]float64{(box[0] + box[2]) / 2, (box[1] + box[3]) / 2}
	apply(b, 0, "COMMITTED", "mixed-group-resize", read(a),
		map[string]any{"op": "group-resize", "id": mixedIDs["mixed"], "members": mixedMembers, "scale": 1.5})
	for _, id := range mixedMembers {
		got := run(0, "OK", "scene", "get", "--invite-file", a, "--id", id).Match.Bounds
		for i, coord := range originalBounds[id] {
			want := pivot[i%2] + (coord-pivot[i%2])*1.5
			if math.Abs(got[i]-want) > 1e-6 {
				t.Fatalf("default pivot disagreed with query for %s: got %v expected coordinate %g", id, got, want)
			}
		}
	}
	t.Logf("mixed rotated ellipse, diamond and polyline resize used query bounds center %v", pivot)
	exerciseAssetCommands(t, run, batch, read, a, b, dir)
}

func exerciseAssetCommands(t *testing.T, run func(int, string, ...string) testResult,
	batch func(string, map[string]string, ...map[string]any) string,
	read func(string) testResult, a, b, dir string,
) {
	t.Helper()
	fixture, err := agentroom.ReadDocument(fileBytes(t, filepath.Join("testdata", "core-render.excalidraw")))
	if err != nil {
		t.Fatal(err)
	}
	var files map[string]struct {
		URL string `json:"dataURL"`
	}
	if err := json.Unmarshal(fixture["files"], &files); err != nil {
		t.Fatal(err)
	}
	encoded, ok := strings.CutPrefix(files["owned-checker"].URL, "data:image/png;base64,")
	if !ok {
		t.Fatal("render fixture has no embedded PNG")
	}
	source, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(dir, "standalone-asset.png")
	if err := os.WriteFile(input, source, 0600); err != nil {
		t.Fatal(err)
	}
	before := read(b)
	preview := run(0, "PREVIEW", "asset", "add", "--invite-file", a, "--id", "stage-image", "--input", input, "--dry-run")
	id := preview.Change.FileIDs["asset"]
	output := filepath.Join(dir, "asset-readback.png")
	run(3, "RESOURCE_UNAVAILABLE", "asset", "get", "--invite-file", b, "--id", id, "--output", output)
	if got := read(b); got.Revision != before.Revision || !equalDocument(got.Document, before.Document) {
		t.Fatal("asset preview changed the room")
	}
	committed := run(0, "COMMITTED", "asset", "add", "--invite-file", a, "--id", "stage-image", "--input", input, "--confirm", "room")
	if committed.Change.FileIDs["asset"] != id {
		t.Fatal("asset allocation changed after preview")
	}
	run(0, "OK", "asset", "get", "--invite-file", b, "--id", id, "--output", output)
	if !bytes.Equal(fileBytes(t, output), source) {
		t.Fatal("standalone asset round trip changed the image bytes")
	}
	run(7, "IO_ERROR", "asset", "get", "--invite-file", b, "--id", id, "--output", output)
	image := batch("placed-staged-image", nil,
		map[string]any{"op": "image", "id": "image", "x": 500, "y": 500, "width": 40, "height": 40, "fileId": id})
	placed := run(0, "COMMITTED", "scene", "apply", "--invite-file", b, "--input", image, "--confirm", "room")
	elementID := placed.Change.IDs["image"]
	single := run(0, "OK", "scene", "get", "--invite-file", a, "--id", elementID)
	if single.Match.Asset != "embedded" || elementString(single.Match.Element, "fileId") != id {
		t.Fatal("element inspection did not report the staged asset")
	}
	remove := batch("delete-staged-image", map[string]string{elementID: single.Match.Token},
		map[string]any{"op": "delete", "id": elementID})
	run(0, "COMMITTED", "scene", "apply", "--invite-file", b, "--input", remove, "--confirm", "room")
	run(3, "RESOURCE_UNAVAILABLE", "scene", "get", "--invite-file", a, "--id", elementID)
	deleted := run(0, "OK", "scene", "get", "--invite-file", a, "--id", elementID, "--include-deleted")
	if string(deleted.Match.Element["isDeleted"]) != "true" {
		t.Fatal("including deleted elements did not expose the tombstone")
	}
}

func equalDocument(a, b agentroom.Document) bool {
	if len(a) != len(b) {
		return false
	}
	for key, data := range a {
		if !bytes.Equal(data, b[key]) {
			return false
		}
	}
	return true
}

func elementString(e agentroom.Element, key string) string {
	var value string
	_ = json.Unmarshal(e[key], &value)
	return value
}

func bindingTarget(e agentroom.Element, key string) string {
	var binding agentroom.Element
	_ = json.Unmarshal(e[key], &binding)
	return elementString(binding, "elementId")
}

func referenceExists(e agentroom.Element, id, kind string) bool {
	var refs []agentroom.Element
	_ = json.Unmarshal(e["boundElements"], &refs)
	return slices.ContainsFunc(refs, func(ref agentroom.Element) bool {
		return elementString(ref, "id") == id && elementString(ref, "type") == kind
	})
}

func near(raw json.RawMessage, want float64) bool {
	var value float64
	return json.Unmarshal(raw, &value) == nil && value > want-0.0001 && value < want+0.0001
}
