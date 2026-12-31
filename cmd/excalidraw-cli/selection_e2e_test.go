package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
)

type hostOffer struct {
	State      string                       `json:"state"`
	Challenge  string                       `json:"challenge_id"`
	Candidates []agentroom.CandidateSummary `json:"candidates"`
}

func TestNativeLayoutCLI(t *testing.T) {
	p := startNativePair(t, false)
	addTrack := func(name string, y float64) {
		t.Helper()
		left, right := name+"-left", name+"-right"
		for i, key := range []string{left, right} {
			op := "create-" + key
			p.preview("edit", op, primitive(key, "rectangle", 50+float64(i)*510, y))
			p.apply(op)
		}
		op := "create-" + name
		deps := p.a.inspect().Depends
		arrow := primitive(name, "arrow", 200, y)
		arrow["start"], arrow["end"] = left, right
		arrow["dependencies"] = map[string]string{left: deps[left], right: deps[right]}
		p.preview("edit", op, arrow)
		p.apply(op)
	}
	request := func(arrow, op string) map[string]any {
		return map[string]any{"operation_id": op, "drawing_id": "synthetic", "arrow_id": arrow, "label": "LOCAL-ONLY",
			"dependencies": map[string]string{arrow: p.a.inspect().Depends[arrow]}}
	}
	preview := func(result commandResult) agentroom.SelectionResult {
		envelope := decode[struct {
			Selection agentroom.SelectionResult `json:"selection"`
		}](t, result.Data)
		return envelope.Selection
	}

	addTrack("local-arrow", 250)
	for _, provider := range []string{"openai", "typesafe"} {
		t.Run("local rejects "+provider, func(t *testing.T) {
			client := p.a
			client.t = t
			input := request("local-arrow", "conflicting-local-"+provider)
			input["drawing_id"] = "conflicting-" + provider
			result := client.command("layout", 1, input, "--selector", "local", "--decision", provider)
			if result.Code != "INVALID_SELECTION_OPTIONS" {
				t.Fatalf("local and %s: %s", provider, result.Code)
			}
		})
	}
	ready := p.a.command("layout", 0, request("local-arrow", "local-label"))
	chosen := preview(ready)
	if chosen.Selector != "local" || chosen.Choice != "c1" || chosen.ModelCalls != 0 {
		t.Fatalf("default selection: %+v", chosen)
	}
	cached := preview(p.a.command("layout", 0, request("local-arrow", "reused-label"), "--selector", "agent", "--host"))
	if cached.Selector != "reused" || cached.Choice != chosen.Choice || cached.ModelCalls != 0 {
		t.Fatalf("legal cached choice started a selector: %+v", cached)
	}
	p.apply("local-label")
	frames := p.a.inspect().Snapshot.WriteFrames
	p.a.command("layout", 0, request("local-arrow", "already-satisfied"), "--selector", "agent", "--host")
	noOp := decode[agentroom.Outcome](t, p.a.command("commit", 0, map[string]string{"operation_id": "already-satisfied"}).Data)
	if noOp.Code != "NOOP" || noOp.ModelCalls != 0 || noOp.Frames != 0 || frames != p.a.inspect().Snapshot.WriteFrames {
		t.Fatalf("satisfied layout: %+v", noOp)
	}

	addTrack("host-arrow", 440)
	before := p.a.inspect().Snapshot.WriteFrames
	result := p.a.command("layout", 0, request("host-arrow", "host-label"), "--selector", "agent", "--host")
	host := decode[hostOffer](t, result.Data)
	if host.State != "awaiting_host" || host.Challenge == "" || len(host.Candidates) < 2 ||
		strings.Contains(string(result.Data), "LOCAL-ONLY") || strings.Contains(string(result.Data), "host-arrow") ||
		strings.Contains(string(result.Data), p.a.socket) {
		t.Fatalf("host summary did not respect disclosure: %s", result.Data)
	}
	if frames := p.a.inspect().Snapshot.WriteFrames; frames != before {
		t.Fatal("offering candidates wrote the room")
	}
	answer := map[string]string{"challenge_id": host.Challenge, "candidate_id": host.Candidates[1].ID}
	trace := preview(p.a.command("choose", 0, answer))
	if trace.Selector != "agent" || trace.Choice != host.Candidates[1].ID {
		t.Fatalf("host choice: %+v", trace)
	}
	p.a.command("choose", 1, answer)
	sent := p.apply("host-label")
	if sent.Selection == nil || sent.Selection.Selector != "agent" || sent.Frames != 1 {
		t.Fatalf("host commit: %+v", sent)
	}

	addTrack("stale-arrow", 630)
	stale := decode[hostOffer](t, p.a.command("layout", 0, request("stale-arrow", "stale-layout"), "--selector", "agent", "--host").Data)
	before = p.a.inspect().Snapshot.WriteFrames
	other := nativePair{p.b, p.a, p.dir, p.relay}
	other.preview("edit", "move-stale-peer", map[string]any{"kind": "move", "id": "stale-arrow-left", "dy": 10,
		"dependencies": map[string]string{"stale-arrow-left": p.b.inspect().Depends["stale-arrow-left"]}})
	other.apply("move-stale-peer")
	staleAnswer := p.a.command("choose", 5, map[string]string{"challenge_id": stale.Challenge, "candidate_id": "c2"})
	if !strings.Contains(string(staleAnswer.Data), "dependencies_changed") || p.a.inspect().Snapshot.WriteFrames != before {
		t.Fatalf("stale answer changed the room: %s", staleAnswer.Data)
	}

	addTrack("late-arrow", 820)
	late := decode[hostOffer](t, p.a.command("layout", 0, request("late-arrow", "late-layout"), "--selector", "agent", "--host", "--budget-ms", "60").Data)
	time.Sleep(75 * time.Millisecond)
	trace = preview(p.a.command("choose", 0, map[string]string{"challenge_id": late.Challenge, "candidate_id": "c2"}))
	if trace.Selector != "local" || trace.Choice != "c1" || !slices.Contains(trace.Fallback, "late") {
		t.Fatalf("late host choice was used: %+v", trace)
	}
	p.a.command("choose", 1, map[string]string{"challenge_id": late.Challenge, "candidate_id": "c2"})

	addTrack("empty-arrow", 1010)
	empty := request("empty-arrow", "empty-layout")
	empty["bounds"] = []int{0, 0, 1, 1}
	if result := p.a.command("layout", 1, empty, "--selector", "agent", "--host"); result.Code != "NO_LEGAL_CANDIDATES" {
		t.Fatalf("empty legal set: %s", result.Code)
	}
	sole := request("empty-arrow", "sole-layout")
	sole["bounds"] = []int{300, 1000, 430, 1080}
	trace = preview(p.a.command("layout", 0, sole, "--decision", "openai", "--fallback-agent", "--host"))
	if trace.ModelCalls != 0 || trace.Selector != "local" || trace.Choice != "c1" || len(trace.Attempts) != 0 {
		t.Fatalf("sole candidate called a selector: %+v", trace)
	}
	before = p.a.inspect().Snapshot.WriteFrames
	obstacle := primitive("late-obstacle", "rectangle", 310, 1030)
	other.preview("edit", "late-obstacle-op", obstacle)
	other.apply("late-obstacle-op")
	conflict := decode[agentroom.Outcome](t, p.a.command("commit", 5, map[string]string{"operation_id": "sole-layout"}).Data)
	if conflict.Frames != 0 || conflict.Selection == nil || conflict.Selection.Choice != "" ||
		!slices.Contains(conflict.Conflicts, "late-obstacle") || p.a.inspect().Snapshot.WriteFrames != before {
		t.Fatalf("commit accepted a newly obstructed placement: %+v", conflict)
	}
	t.Log("late host answer discarded; new obstacle before commit produced CONFLICT and zero write frames")

}
