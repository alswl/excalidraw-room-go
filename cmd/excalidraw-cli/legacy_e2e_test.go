package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
	"github.com/alswl/excalidraw-room-go/pkg/config"
	"github.com/alswl/excalidraw-room-go/pkg/server"
)

type commandResult struct {
	Code string          `json:"code"`
	Data json.RawMessage `json:"data"`
}

type inspected struct {
	Snapshot agentroom.Snapshot `json:"snapshot"`
	Depends  map[string]string  `json:"dependencies"`
}

func TestNativeTwoCLIs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix domain sockets")
	}
	temp, err := os.MkdirTemp("/tmp", "native396-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(temp) })
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	binary := filepath.Join(temp, "cli")
	revision := strings.TrimSpace(string(testCommand(t, ctx, "git", "rev-parse", "--short", "HEAD")))
	version := strings.TrimSpace(string(testCommand(t, ctx, "cat", "../../VERSION")))
	versionPackage := "github.com/alswl/excalidraw-room-go/pkg/version"
	testCommand(t, ctx, "go", "build", "-ldflags", "-X "+versionPackage+".Version="+version+" -X "+versionPackage+".Commit="+revision, "-o", binary, ".")
	t.Logf("%s --version exit 0: %s", binary, bytes.TrimSpace(testCommand(t, ctx, binary, "--version")))

	relay := server.New(config.Config{CORSOrigin: "*", StaticDir: "../../public"})
	httpServer := httptest.NewServer(relay.Handler)
	t.Cleanup(func() { _ = relay.Close(); httpServer.Close() })
	invite := filepath.Join(temp, "invite")
	seed := filepath.Join("testdata", "native-loop.excalidraw")
	a := startParticipant(t, ctx, binary, httpServer.URL, temp, "a", "--create", "--invite-out", invite, "--seed", seed)
	a.checkReady("explicit_new_room", 1)
	b := startParticipant(t, ctx, binary, httpServer.URL, temp, "b", "--invite", invite)
	b.checkReady("scene_init", 2)
	a.checkReady("explicit_new_room", 2)
	original := b.inspect()
	if len(original.Snapshot.Elements) != 2 {
		t.Fatal("seeded fixture did not arrive on B")
	}

	a.apply(b, agentroom.Drawing{Operation: "nodes-a", Kind: "nodes", Nodes: []agentroom.Node{
		{ID: "ingress", Label: "Ingress", X: 40, Y: 120, Width: 130, Height: 65},
		{ID: "worker", Label: "Worker", X: 340, Y: 120, Width: 130, Height: 65},
	}})
	bNodes := b.command("query", 0, map[string]any{"ids": []string{"ingress", "worker"}})
	nodes := decode[inspected](t, bNodes.Data)
	if len(nodes.Snapshot.Elements) != 2 {
		t.Fatal("ID query did not find both nodes")
	}
	b.apply(a, agentroom.Drawing{Operation: "link-b", Kind: "arrow", ID: "dispatch", Start: "ingress", End: "worker", Label: "Dispatch", Depends: nodes.Depends})
	aDraw := a.inspect()
	x, y := 40.0, 215.0
	move := agentroom.Drawing{Operation: "move-a", Kind: "move", ID: "ingress", X: &x, Y: &y, Depends: map[string]string{"ingress": aDraw.Depends["ingress"]}}
	a.apply(b, move)

	finalA, finalB := a.inspect(), b.inspect()
	if !reflect.DeepEqual(finalA.Depends, finalB.Depends) {
		t.Fatal("participant tokens diverged")
	}
	for key, expected := range original.Depends {
		if finalA.Depends[key] != expected {
			t.Fatalf("original element %s changed", key)
		}
	}
	assertField(t, finalA, "ingress", "y", 215.0)
	assertField(t, finalA, "ingress-label", "y", 235.0)
	assertField(t, finalA, "dispatch", "y", 247.5)
	assertField(t, finalA, "dispatch", "points", [][]float64{{0, 0}, {158, -95}})
	assertField(t, finalA, "dispatch-label", "text", "Dispatch")
	assertField(t, finalA, "dispatch-label", "y", 187.5)
	assertField(t, finalA, "dispatch", "startBinding", map[string]any{"elementId": "ingress", "fixedPoint": []float64{1, .5}, "mode": "orbit"})
	assertField(t, finalA, "dispatch", "endBinding", map[string]any{"elementId": "worker", "fixedPoint": []float64{0, .5}, "mode": "orbit"})
	if finalA.Snapshot.WriteFrames != 2 || finalB.Snapshot.WriteFrames != 1 {
		t.Fatal("unexpected edit broadcast count")
	}
	t.Logf("geometry and reference checks passed; original elements preserved; edit frames A=%d B=%d",
		finalA.Snapshot.WriteFrames, finalB.Snapshot.WriteFrames)
	repeat := move
	repeat.Operation = "move-repeat-a"
	repeat.Depends = map[string]string{"ingress": finalA.Depends["ingress"]}
	a.command("draw", 0, repeat)
	noop := decode[agentroom.Outcome](t, a.command("commit", 0, map[string]string{"operation_id": repeat.Operation}).Data)
	if noop.Code != "NOOP" || noop.Frames != 0 || !reflect.DeepEqual(a.inspect().Depends, finalA.Depends) {
		t.Fatalf("a satisfied absolute move changed the scene: %+v", noop)
	}

	// An already previewed edit cannot write after its dependency changes.
	move.Operation = "stale-a"
	move.Depends = map[string]string{"ingress": finalA.Depends["ingress"]}
	nextY := 250.0
	move.Y = &nextY
	a.command("draw", 0, move)
	peerMove := move
	peerMove.Operation = "move-b"
	peerY := 235.0
	peerMove.Y = &peerY
	b.apply(a, peerMove)
	if got := a.command("commit", 5, map[string]string{"operation_id": move.Operation}).Code; got != "CONFLICT" {
		t.Fatalf("stale commit: %s", got)
	}
	expected := a.inspect()
	if expected.Snapshot.WriteFrames != 2 {
		t.Fatal("stale commit sent a write frame")
	}

	for _, peer := range []participant{b, a} {
		before := peer.inspect().Snapshot.Connection
		peer.command("reconnect", 0, nil)
		after := peer.checkReady("scene_init", 2)
		if before == after.Connection || !reflect.DeepEqual(peer.inspect().Depends, expected.Depends) {
			t.Fatal("staggered reconnect lost the scene or reused a connection ID")
		}
	}
	b.command("leave", 0, nil)
	a.checkReady("scene_init", 1)
	if a.command("leave", 1, nil).Code != "LAST_COMPLETE_COPY" {
		t.Fatal("missing last-copy warning")
	}
	a.command("export", 0, nil)
	a.command("leave", 0, nil, "--allow-last-copy")

	noInitial := startParticipant(t, ctx, binary, httpServer.URL, temp, "alone", "--invite", invite)
	noInitial.checkReady("awaiting_initial", 1)
	if noInitial.command("draw", 1, agentroom.Drawing{Operation: "unsafe", Kind: "nodes"}).Code != "UNSYNCED" {
		t.Fatal("first-in-room for an existing invitation authorized a write")
	}
}

func TestNativeImageSeedRequiresStorage(t *testing.T) {
	png, err := os.ReadFile("../../public/test64.png")
	if err != nil {
		t.Fatal(err)
	}
	const digest = "c26e483d464cc792f55a661d5379cd72ef534e9666b0115dd9e5d9277076841d"
	if fmt.Sprintf("%x", sha256.Sum256(png)) != digest {
		t.Fatal("PNG fixture digest changed")
	}
	t.Logf("original PNG SHA-256 %s; no compatible online storage configured", digest)
	image := decode[agentroom.Element](t, []byte(`{"id":"image","type":"image","index":"a0","version":1,"versionNonce":1,"isDeleted":false,"fileId":"original"}`))
	invite, err := agentroom.ParseInvite(agentroom.NewInvite())
	if err != nil {
		t.Fatal(err)
	}
	_, err = agentroom.StartSession(context.Background(), "http://localhost", invite, true, []agentroom.Element{image})
	if agentroom.Code(err) != "IMAGE_STORAGE_UNVERIFIED" {
		t.Fatalf("image initialization: %v", err)
	}
}

type participant struct {
	t      *testing.T
	ctx    context.Context
	binary string
	socket string
}

func startParticipant(t *testing.T, ctx context.Context, binary, relay, dir, name string, args ...string) participant {
	t.Helper()
	path := filepath.Join(dir, name+".sock")
	commandArgs := append([]string{"serve", "--socket", path, "--relay", relay}, args...)
	cmd := exec.CommandContext(ctx, binary, commandArgs...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan error, 1)
	t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case <-stopped:
		case <-time.After(2 * time.Second):
			_ = cmd.Process.Kill()
			<-stopped
		}
	})
	var started commandResult
	err = json.NewDecoder(stdout).Decode(&started)
	go func() { stopped <- cmd.Wait() }()
	if err != nil || started.Code != "OK" {
		t.Fatalf("start %v: %v (%s)", commandArgs, err, started.Code)
	}
	t.Logf("cli %v -> %s", commandArgs, started.Code)
	return participant{t, ctx, binary, path}
}

func (p participant) command(name string, want int, input any, flags ...string) commandResult {
	p.t.Helper()
	args := append([]string{name, "--socket", p.socket}, flags...)
	cmd := exec.CommandContext(p.ctx, p.binary, args...)
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			p.t.Fatal(err)
		}
		cmd.Stdin = bytes.NewReader(data)
	}
	output, err := cmd.Output()
	exit := 0
	if err != nil {
		if failure, ok := err.(*exec.ExitError); ok {
			exit = failure.ExitCode()
		} else {
			p.t.Fatal(err)
		}
	}
	if exit != want {
		p.t.Fatalf("cli %v: exit %d want %d output %s", args, exit, want, output)
	}
	result := decode[commandResult](p.t, output)
	if !slices.Contains([]string{"inspect", "status", "export"}, name) {
		p.t.Logf("cli %v exit %d: %s", args, exit, result.Code)
	}
	return result
}

func (p participant) checkReady(source string, members int) agentroom.Snapshot {
	p.t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	state := "ready"
	if source == "awaiting_initial" {
		state = source
		source = ""
	}
	for {
		status := decode[agentroom.Snapshot](p.t, p.command("status", 0, nil).Data)
		if status.State == state && status.Source == source && len(status.Members) == members {
			p.t.Logf("cli status --socket %s exit 0: state=%s source=%s members=%d", p.socket, status.State, status.Source, members)
			return status
		}
		if time.Now().After(deadline) {
			p.t.Fatalf("session state: %+v want state=%s source=%s members=%d", status, state, source, members)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (p participant) inspect() inspected {
	p.t.Helper()
	return decode[inspected](p.t, p.command("inspect", 0, nil).Data)
}

func (p participant) apply(peer participant, drawing agentroom.Drawing) {
	p.t.Helper()
	preview := p.command("draw", 0, drawing)
	plan := decode[agentroom.Plan](p.t, preview.Data)
	if len(plan.Changes) == 0 {
		p.t.Fatal("expected an edit plan")
	}
	p.t.Logf("operation %s: %d changes, %d dependencies", drawing.Operation, len(plan.Changes), len(plan.Depends))
	input := map[string]string{"operation_id": drawing.Operation}
	commit := p.command("commit", 6, input)
	sent := decode[agentroom.Outcome](p.t, commit.Data)
	if sent.Frames != 1 {
		p.t.Fatalf("commit: %+v", sent)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		view := peer.inspect()
		all := true
		for _, effect := range sent.Effects {
			all = all && view.Depends[effect.ID] == effect.Token
		}
		if all {
			break
		}
		if time.Now().After(deadline) {
			p.t.Fatalf("peer did not observe %s: %+v", drawing.Operation, view.Snapshot)
		}
		time.Sleep(20 * time.Millisecond)
	}
	read := peer.command("readback", 0, sent)
	observation := decode[agentroom.Outcome](p.t, read.Data)
	if read.Code != "OBSERVED" || len(observation.Items) != len(plan.Changes) || observation.Observer == sent.Sender {
		p.t.Fatalf("readback: %+v", observation)
	}
}

func assertField[T any](t *testing.T, view inspected, key, field string, want T) {
	t.Helper()
	for _, e := range view.Snapshot.Elements {
		if decode[string](t, e["id"]) != key {
			continue
		}
		difference, werr := json.Marshal(want)
		if werr != nil {
			t.Fatal(werr)
		}
		var got, expected any
		if json.Unmarshal(e[field], &got) != nil || json.Unmarshal(difference, &expected) != nil || !reflect.DeepEqual(got, expected) {
			t.Fatalf("%s.%s: got %s want %s", key, field, e[field], difference)
		}
		return
	}
	t.Fatalf("missing element %s", key)
}

func decode[T any](t *testing.T, input []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(input, &value); err != nil {
		t.Fatalf("decode: %v (%s)", err, input)
	}
	return value
}

func testCommand(t *testing.T, ctx context.Context, command string, args ...string) []byte {
	t.Helper()
	output, err := exec.CommandContext(ctx, command, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", command, args, err, output)
	}
	return output
}
