package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image/color"
	"image/png"
	"math"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
	"github.com/alswl/excalidraw-room-go/pkg/config"
	"github.com/alswl/excalidraw-room-go/pkg/server"
)

func TestAgentRoomGeometryP1(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "excalidraw-cli")
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	commit := buildTestCLI(t, ctx, bin)
	token := strings.Repeat("Q", 43)
	app := server.New(config.Config{AgentRoomCreateToken: token, StaticDir: dir})
	defer func() { _ = app.Close() }()
	svc := httptest.NewServer(app.Handler)
	defer svc.Close()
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
	write := func(t *testing.T, name string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	encode := func(t *testing.T, value any) []byte {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	provision := write(t, "create.token", []byte(token))
	room := func(t *testing.T, name string, seed []byte) (string, string) {
		t.Helper()
		a := filepath.Join(dir, name+"-a.invite")
		run(t, 0, "OK", "room", "create", "--create-token-file", provision, "--invite-out", a,
			"--seed", write(t, name+".excalidraw", seed))
		b := write(t, name+"-b.invite", fileBytes(t, a))
		run(t, 0, "OK", "room", "join", "--invite-file", b)
		return a, b
	}
	read := func(t *testing.T, invite string) testResult {
		t.Helper()
		return run(t, 0, "OK", "scene", "list", "--invite-file", invite)
	}
	edit := func(t *testing.T, invite, request string, before testResult, exit int, code string, ops ...map[string]any) testResult {
		t.Helper()
		input := encode(t, map[string]any{"protocol": 1, "id": request, "expect": before.Tokens, "ops": ops})
		return run(t, exit, code, "scene", "apply", "--invite-file", invite,
			"--input", write(t, request+".json", input), "--confirm", "room")
	}
	t.Run("layer_moves_container_and_label_in_render_order", func(t *testing.T) {
		a, b := room(t, "layer", []byte(`{"type":"excalidraw","elements":[
			{"id":"card","type":"rectangle","x":0,"y":0,"width":100,"height":70,"backgroundColor":"#2255aa","index":"a0","boundElements":[{"id":"caption","type":"text"}]},
			{"id":"caption","type":"text","containerId":"card","x":23,"y":23,"width":50,"height":20,"fontSize":20,"strokeColor":"#f9a825","index":"a1","text":"NOTE"},
			{"id":"cover","type":"rectangle","x":0,"y":0,"width":100,"height":70,"backgroundColor":"#888888","index":"a2"},
			{"id":"unrelated","type":"rectangle","x":150,"y":0,"width":50,"height":50,"backgroundColor":"#44aa55","index":"a3"}]}`))
		before := read(t, a)
		hidden := filepath.Join(dir, "hidden.png")
		run(t, 0, "OK", "scene", "export", "--invite-file", b, "--output", hidden, "--format", "png")
		if n := amberPixels(t, hidden); n != 0 {
			t.Fatalf("fixture did not start with an occluded label, pixels=%d", n)
		}
		receipt := edit(t, a, "layer-forward", before, 0, "COMMITTED", map[string]any{"op": "layer", "id": "card", "direction": "forward"})
		after := read(t, b)
		elements, _ := after.Document.Elements()
		var order []string
		for _, e := range elements {
			order = append(order, elementString(e, "id"))
		}
		if !slices.Equal(order, []string{"cover", "card", "caption", "unrelated"}) ||
			!slices.Equal(receipt.Change.Affected, []string{"caption", "card"}) {
			t.Fatalf("incorrect layer block or change list: order=%v affected=%v", order, receipt.Change.Affected)
		}
		for _, id := range []string{"cover", "unrelated"} {
			if before.Tokens[id] != after.Tokens[id] {
				t.Fatalf("crossed element %s lost its original token", id)
			}
		}
		visible := filepath.Join(dir, "visible.png")
		svg := filepath.Join(dir, "visible.svg")
		run(t, 0, "OK", "scene", "export", "--invite-file", b, "--output", visible, "--format", "png")
		run(t, 0, "OK", "scene", "export", "--invite-file", b, "--output", svg, "--format", "svg")
		paths := fileBytes(t, svg)
		labelPath := bytes.Index(paths, []byte(`fill="#f9a825"`))
		cardPath := bytes.Index(paths, []byte(`fill="#2255aa"`))
		coverPath := bytes.Index(paths, []byte(`fill="#888888"`))
		pixels := amberPixels(t, visible)
		if pixels < 20 || coverPath < 0 || cardPath <= coverPath || labelPath <= cardPath {
			t.Fatalf("label was not visible in both renderers: PNG amber=%d, SVG layer offsets=%d,%d,%d", pixels, coverPath, cardPath, labelPath)
		}
		t.Logf("visible PNG label pixels: %d; SVG order: cover, card, caption", pixels)
	})
	for _, kind := range []string{"folded", "elbow", "rotated"} {
		t.Run("move_and_rebind_"+kind, func(t *testing.T) {
			a, b := room(t, kind, routeFixture(t, kind, encode))
			before := read(t, a)
			prior := byID(t, before.Document)
			old := testWorldRoute(t, prior["connector"])
			edit(t, a, "move-"+kind, before, 0, "COMMITTED", map[string]any{"op": "move", "id": "left", "x": 0, "y": 65})
			moved := read(t, b)
			movedElements := byID(t, moved.Document)
			movedRoute := testWorldRoute(t, movedElements["connector"])
			if pointNear(old[0], movedRoute[0]) || !pointNear(old[len(old)-1], movedRoute[len(movedRoute)-1]) {
				t.Fatal("moving source did not move only its bound endpoint")
			}
			checkRoute(t, kind, old, movedRoute, 1)
			checkLabel(t, movedElements, movedRoute)
			edit(t, b, "rebind-"+kind, moved, 0, "COMMITTED", map[string]any{"op": "bind", "id": "connector", "slot": "end", "target": "new-right"})
			afterA, afterB := read(t, a), read(t, b)
			if afterA.Revision != before.Revision+2 || afterA.Revision != afterB.Revision || !reflect.DeepEqual(afterA.Document, afterB.Document) {
				t.Fatal("peers did not read back the same routed arrow")
			}
			after := byID(t, afterA.Document)
			final := testWorldRoute(t, after["connector"])
			last := len(final) - 1
			if !pointNear(movedRoute[0], final[0]) || pointNear(movedRoute[last], final[last]) ||
				bindingTarget(after["connector"], "startBinding") != "left" ||
				bindingTarget(after["connector"], "endBinding") != "new-right" ||
				!referenceExists(after["left"], "connector", "arrow") ||
				!referenceExists(after["new-right"], "connector", "arrow") || referenceExists(after["right"], "connector", "arrow") ||
				!bytes.Equal(prior["connector"]["angle"], after["connector"]["angle"]) {
				t.Fatal("rebind changed the source, angle, or reciprocal IDs")
			}
			checkRoute(t, kind, movedRoute, final, last-1)
			checkLabel(t, after, final)

			edit(t, a, "reverse-"+kind, afterA, 5, "CONFLICT",
				map[string]any{"op": "move", "id": "left", "x": 90, "y": 0})
			unchanged := read(t, b)
			if unchanged.Revision != afterB.Revision || !reflect.DeepEqual(unchanged.Tokens, afterB.Tokens) ||
				!reflect.DeepEqual(unchanged.Document, afterB.Document) {
				t.Fatal("rejecting a reversed arm changed the scene")
			}
			if kind == "elbow" {
				var beforeFixed, finalFixed []agentroom.Element
				_ = json.Unmarshal(prior["connector"]["fixedSegments"], &beforeFixed)
				_ = json.Unmarshal(after["connector"]["fixedSegments"], &finalFixed)
				if len(beforeFixed) != 1 || len(finalFixed) != 1 ||
					!bytes.Equal(beforeFixed[0]["note"], finalFixed[0]["note"]) ||
					!pointNear(old[2], final[2]) || !pointNear(old[3], final[3]) {
					t.Fatal("fixed segment did not stay pinned")
				}
				var binding agentroom.Element
				_ = json.Unmarshal(after["connector"]["endBinding"], &binding)
				if len(binding["fixedPoint"]) == 0 {
					t.Fatal("new elbow binding did not persist its fixed point")
				}
			}
		})
	}
	t.Run("nearby_nodes_reduce_gap_and_overlap_is_atomic", func(t *testing.T) {
		a, b := room(t, "near", []byte(`{"type":"excalidraw","elements":[
			{"id":"left","type":"rectangle","x":10,"y":10,"width":40,"height":40,"boundElements":[{"id":"connector","type":"arrow"}]},
			{"id":"right","type":"rectangle","x":110,"y":10,"width":40,"height":40,"boundElements":[{"id":"connector","type":"arrow"}]},
			{"id":"overlap","type":"rectangle","x":42,"y":10,"width":40,"height":40},
			{"id":"connector","type":"arrow","x":54,"y":30,"points":[[0,0],[52,0]],"endArrowhead":"arrow",
			"startBinding":{"elementId":"left","gap":4},"endBinding":{"elementId":"right","gap":4}}]}`))
		edit(t, a, "move-near", read(t, a), 0, "COMMITTED", map[string]any{"op": "move", "id": "right", "x": 53, "y": 10})
		near := read(t, b)
		route := testWorldRoute(t, byID(t, near.Document)["connector"])
		if !(50 < route[0][0] && route[0][0] < route[1][0] && route[1][0] < 53) {
			t.Fatalf("nearby arrow overlapped or reversed: %v", route)
		}
		t.Logf("three-pixel node separation, forward arrow endpoints: %v", route)
		edit(t, b, "move-overlap", near, 5, "CONFLICT", map[string]any{"op": "move", "id": "right", "x": 48, "y": 10})
		edit(t, a, "rebind-overlap", near, 5, "CONFLICT", map[string]any{"op": "bind", "id": "connector", "slot": "end", "target": "overlap"})
		for _, request := range []string{"move-overlap", "rebind-overlap"} {
			run(t, 6, "UNCONFIRMED", "request", "status", "--invite-file", a, "--id", request)
		}
		for _, invite := range []string{a, b} {
			after := read(t, invite)
			if after.Revision != near.Revision || !reflect.DeepEqual(after.Document, near.Document) || !reflect.DeepEqual(after.Tokens, near.Tokens) {
				t.Fatal("an invalid route changed the room or versions")
			}
		}
	})
}

func amberPixels(t *testing.T, path string) int {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(fileBytes(t, path)))
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for y := range img.Bounds().Dy() {
		for x := range img.Bounds().Dx() {
			if color.NRGBAModel.Convert(img.At(x, y)) == (color.NRGBA{249, 168, 37, 255}) {
				count++
			}
		}
	}
	return count
}

func routeFixture(t *testing.T, kind string, encode func(*testing.T, any) []byte) []byte {
	t.Helper()
	nodes := []map[string]any{
		{"id": "left", "type": "rectangle", "x": 10, "y": 55, "width": 30, "height": 30, "boundElements": []map[string]string{{"id": "connector", "type": "arrow"}}},
		{"id": "right", "type": "rectangle", "x": 150, "y": 55, "width": 30, "height": 30, "boundElements": []map[string]string{{"id": "connector", "type": "arrow"}}},
		{"id": "new-right", "type": "rectangle", "x": 172, "y": 63, "width": 30, "height": 30},
	}
	points := [][2]float64{{44, 70}, {68, 35}, {115, 35}, {146, 70}}
	angle := 0.0
	if kind == "rotated" {
		angle = 0.37
	}
	if kind == "elbow" {
		points = [][2]float64{{44, 70}, {65, 70}, {65, 35}, {122, 35}, {122, 70}, {146, 70}}
	}
	c, s := math.Cos(angle), math.Sin(angle)
	var local [][2]float64
	for _, p := range points {
		x, y := p[0]-points[0][0], p[1]-points[0][1]
		local = append(local, [2]float64{x*c + y*s, -x*s + y*c})
	}
	box := routeBox(local)
	u, v := (box[0]+box[2])/2, (box[1]+box[3])/2
	startBinding := map[string]any{"elementId": "left", "focus": 0, "gap": 4, "extension": "keep"}
	endBinding := map[string]any{"elementId": "right", "focus": 0, "gap": 4}
	arrow := map[string]any{
		"id": "connector", "type": "arrow", "angle": angle, "points": local, "endArrowhead": "arrow",
		"x": points[0][0] - u + u*c - v*s, "y": points[0][1] - v + u*s + v*c,
		"width": box[2] - box[0], "height": box[3] - box[1],
		"startBinding": startBinding, "endBinding": endBinding,
		"boundElements": []map[string]string{{"id": "label", "type": "text"}},
	}
	if kind == "elbow" {
		arrow["elbowed"] = true
		arrow["fixedSegments"] = []map[string]any{{"index": 3, "start": local[2], "end": local[3], "note": "keep"}}
		startBinding["fixedPoint"], endBinding["fixedPoint"] = [2]float64{1, .5}, [2]float64{0, .5}
	}
	label := map[string]any{"id": "label", "type": "text", "containerId": "connector", "text": "FLOW",
		"x": 70, "y": 30, "width": 50, "height": 24, "fontSize": 20}
	return encode(t, map[string]any{"type": "excalidraw", "elements": append(nodes, arrow, label)})
}

func testWorldRoute(t *testing.T, arrow agentroom.Element) [][2]float64 {
	t.Helper()
	var local [][2]float64
	var x, y, angle float64
	if json.Unmarshal(arrow["points"], &local) != nil || len(local) < 2 ||
		json.Unmarshal(arrow["x"], &x) != nil || json.Unmarshal(arrow["y"], &y) != nil {
		t.Fatal("could not decode the committed arrow geometry")
	}
	_ = json.Unmarshal(arrow["angle"], &angle)
	box := routeBox(local)
	u, v := (box[0]+box[2])/2, (box[1]+box[3])/2
	c, s := math.Cos(angle), math.Sin(angle)
	for i, p := range local {
		dx, dy := p[0]-u, p[1]-v
		local[i] = [2]float64{x + u + dx*c - dy*s, y + v + dx*s + dy*c}
	}
	return local
}

func routeBox(points [][2]float64) [4]float64 {
	first := points[0]
	box := [4]float64{first[0], first[1], first[0], first[1]}
	for _, p := range points[1:] {
		box = [4]float64{min(box[0], p[0]), min(box[1], p[1]), max(box[2], p[0]), max(box[3], p[1])}
	}
	return box
}

func pointNear(a, b [2]float64) bool {
	return math.Abs(a[0]-b[0]) < .0001 && math.Abs(a[1]-b[1]) < .0001
}

func checkRoute(t *testing.T, kind string, old, next [][2]float64, elbowCorner int) {
	t.Helper()
	if len(old) != len(next) {
		t.Fatal("the arrow lost its turns")
	}
	for i := 1; i < len(next); i++ {
		if i < len(next)-1 && (kind != "elbow" || i != elbowCorner) && !pointNear(old[i], next[i]) {
			t.Fatalf("unchanged turn %d moved", i)
		}
		u, v := old[i][0]-old[i-1][0], old[i][1]-old[i-1][1]
		x, y := next[i][0]-next[i-1][0], next[i][1]-next[i-1][1]
		if u*x+v*y <= 0 || (kind == "elbow" && math.Abs(u*y-v*x) > .0001) {
			t.Fatalf("segment %d reversed or lost orthogonality: old=%v new=%v", i, old, next)
		}
	}
}

func checkLabel(t *testing.T, elements map[string]agentroom.Element, points [][2]float64) {
	t.Helper()
	label, arrow := elements["label"], elements["connector"]
	if elementString(label, "containerId") != "connector" || !referenceExists(arrow, "label", "text") ||
		elementString(label, "text") != "FLOW" {
		t.Fatal("the arrow lost the label or its reciprocal binding")
	}
	var length float64
	for i := 1; i < len(points); i++ {
		length += math.Hypot(points[i][0]-points[i-1][0], points[i][1]-points[i-1][1])
	}
	left := length / 2
	for i := 1; i < len(points); i++ {
		x, y := points[i][0]-points[i-1][0], points[i][1]-points[i-1][1]
		n := math.Hypot(x, y)
		if left <= n {
			if !near(label["x"], points[i-1][0]+x*left/n-25) || !near(label["y"], points[i-1][1]+y*left/n-12) {
				t.Fatal("label is not centered on the routed path")
			}
			return
		}
		left -= n
	}
	t.Fatal("label route has no midpoint")
}
