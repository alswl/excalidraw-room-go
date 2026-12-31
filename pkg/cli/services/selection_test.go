package services

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
	"github.com/alswl/excalidraw-room-go/pkg/cli/common"
	"github.com/alswl/excalidraw-room-go/pkg/config"
	"github.com/alswl/excalidraw-room-go/pkg/server"
)

type hostOffer struct {
	State      string                       `json:"state"`
	Challenge  string                       `json:"challenge_id"`
	Candidates []agentroom.CandidateSummary `json:"candidates"`
}

func TestNativeDecisionFallbackFixture(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	room := server.New(config.Config{CORSOrigin: "*", StaticDir: "../../../public"})
	relay := httptest.NewServer(room.Handler)
	t.Cleanup(func() { _ = room.Close(); relay.Close() })
	invite, err := agentroom.ParseInvite(agentroom.NewInvite())
	if err != nil {
		t.Fatal(err)
	}
	var seed []agentroom.Element
	for i, name := range []string{"decision-arrow", "timeout-arrow", "fallback-arrow", "racing-arrow",
		"fast-arrow", "fast-local-arrow", "fast-failure-arrow", "fast-openai-arrow", "fast-override-arrow", "fast-openai-default"} {
		data, err := json.Marshal(map[string]any{"id": name, "index": fmt.Sprintf("a%d", i), "type": "arrow", "x": 100, "y": 100 + i*180,
			"width": 440, "height": 0, "angle": 0, "points": [][]int{{0, 0}, {440, 0}}, "version": 1, "versionNonce": i + 1, "isDeleted": false})
		if err != nil {
			t.Fatal(err)
		}
		seed = append(seed, decode[agentroom.Element](t, data))
	}
	a, err := agentroom.StartSession(ctx, relay.URL, invite, true, seed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	ready := func(session *agentroom.Session, members int) agentroom.Snapshot {
		t.Helper()
		for {
			view, err := session.Snapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if view.State == "ready" && len(view.Members) == members {
				return view
			}
			select {
			case <-ctx.Done():
				t.Fatal("room did not become ready")
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	ready(a, 1)
	b, err := agentroom.StartSession(ctx, relay.URL, invite, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	ready(b, 2)
	ready(a, 2)
	s := &service{session: a, journal: t.TempDir(), plans: make(map[string]agentroom.Plan)}
	makeRequest := func(op, arrow string, flags common.SelectionFlags) common.Request {
		view, err := a.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(agentroom.LayoutRequest{Operation: op, Drawing: "synthetic", Arrow: arrow, Label: "LOCAL-ONLY",
			Depends: map[string]string{arrow: view.Tokens()[arrow]}})
		if err != nil {
			t.Fatal(err)
		}
		return common.Request{Command: "layout", Input: data, Selection: flags}
	}
	asTrace := func(result common.Response) agentroom.SelectionResult {
		if result.Code != "OK" {
			t.Fatalf("layout did not finish: %+v", result)
		}
		payload, err := json.Marshal(result.Data)
		if err != nil {
			t.Fatal(err)
		}
		return decode[struct{ Selection agentroom.SelectionResult }](t, payload).Selection
	}
	hostFallbackFlags := common.SelectionFlags{Decision: "openai", Host: true, FallbackAgent: true}
	checkFallbackOffer := func(t *testing.T, result common.Response, reason, excluded string) hostOffer {
		t.Helper()
		wire, err := json.Marshal(result.Data)
		if err != nil {
			t.Fatal(err)
		}
		offer := decode[struct {
			hostOffer
			Selection agentroom.SelectionResult `json:"selection"`
		}](t, wire)
		t.Logf("explicit fallback for %s: code=%s state=%s candidates=%d model_calls=%d fallback=%v",
			reason, result.Code, offer.State, len(offer.Candidates), offer.Selection.ModelCalls, offer.Selection.Fallback)
		if result.Code != "OK" || offer.State != "awaiting_host" || offer.Challenge == "" || len(offer.Candidates) < 2 ||
			offer.Selection.ModelCalls != 0 || !slices.Equal(offer.Selection.Fallback, []string{reason}) {
			t.Fatalf("explicit fallback did not offer the host a choice: %+v", offer)
		}
		for _, c := range offer.Candidates {
			if c.ID == excluded {
				t.Fatalf("blocked candidate %s was offered", c.ID)
			}
		}
		return offer.hostOffer
	}
	answerFallback := func(t *testing.T, svc *service, offer hostOffer, reason string) {
		t.Helper()
		choice := offer.Candidates[1].ID
		body, err := json.Marshal(map[string]string{"challenge_id": offer.Challenge, "candidate_id": choice})
		if err != nil {
			t.Fatal(err)
		}
		result := asTrace(svc.handle(ctx, common.Request{Command: "choose", Input: body}))
		if result.Selector != "agent" || result.Choice != choice || result.ModelCalls != 1 ||
			!slices.Equal(result.Fallback, []string{reason}) {
			t.Fatalf("fallback choice was not accepted: %+v", result)
		}
		t.Logf("host accepted %s after %s without retrying OpenAI", choice, reason)
	}
	s.decision = func(context.Context, []agentroom.CandidateSummary, bool) (agentroom.DecisionReply, error) {
		return agentroom.DecisionReply{Choice: "c2", Usage: &agentroom.DecisionUsage{InputTokens: 75}}, nil
	}
	trace := asTrace(s.handle(ctx, makeRequest("decide-once", "decision-arrow", common.SelectionFlags{Decision: "openai"})))
	if trace.Selector != "decision" || trace.Choice != "c2" || trace.ModelCalls != 1 || trace.Attempts[0].Usage.InputTokens != 75 {
		t.Fatalf("Decision selection trace: %+v", trace)
	}
	s.decision = func(ctx context.Context, _ []agentroom.CandidateSummary, _ bool) (agentroom.DecisionReply, error) {
		<-ctx.Done()
		return agentroom.DecisionReply{}, ctx.Err()
	}
	trace = asTrace(s.handle(ctx, makeRequest("timeout-once", "timeout-arrow", common.SelectionFlags{Decision: "openai", DecisionMS: 10, BudgetMS: 100})))
	if trace.Selector != "local" || trace.ModelCalls != 1 || !slices.Contains(trace.Fallback, "timeout") {
		t.Fatalf("Decision timeout: %+v", trace)
	}

	s.decision = func(context.Context, []agentroom.CandidateSummary, bool) (agentroom.DecisionReply, error) {
		return agentroom.DecisionReply{}, agentroom.SelectionFailure("throttled")
	}
	result := s.handle(ctx, makeRequest("fallback-once", "fallback-arrow", common.SelectionFlags{Decision: "openai", Host: true, FallbackAgent: true}))
	offerData, err := json.Marshal(result.Data)
	if err != nil {
		t.Fatal(err)
	}
	offer := decode[hostOffer](t, offerData)
	if result.Code != "OK" || offer.State != "awaiting_host" || offer.Challenge == "" || strings.Contains(string(offerData), "LOCAL-ONLY") {
		t.Fatalf("fallback host offer: %s", offerData)
	}
	answer, err := json.Marshal(map[string]string{"challenge_id": offer.Challenge})
	if err != nil {
		t.Fatal(err)
	}
	trace = asTrace(s.handle(ctx, common.Request{Command: "choose", Input: answer}))
	if trace.Selector != "local" || !slices.Equal(trace.Fallback, []string{"throttled", "abstained"}) || len(trace.Attempts) != 2 {
		t.Fatalf("Decision to host to local: %+v", trace)
	}

	var jevCalls, openAICalls int
	s.jev = func(_ context.Context, candidates []agentroom.CandidateSummary, preview bool) (agentroom.DecisionReply, error) {
		jevCalls++
		if len(candidates) < 2 || preview || candidates[0].Placeholder != "LABEL" {
			t.Error("invalid fast disclosure")
		}
		return agentroom.DecisionReply{Choice: "c2"}, nil
	}
	s.decision = func(context.Context, []agentroom.CandidateSummary, bool) (agentroom.DecisionReply, error) {
		openAICalls++
		return agentroom.DecisionReply{Choice: "c2"}, nil
	}
	trace = asTrace(s.handle(ctx, makeRequest("default-offline", "fast-local-arrow", common.SelectionFlags{})))
	if trace.Selector != "local" || trace.ModelCalls != 0 || openAICalls != 0 || jevCalls != 0 {
		t.Fatalf("default fast disclosed without configuration: %+v", trace)
	}
	s.fastProvider = "typesafe"
	trace = asTrace(s.handle(ctx, makeRequest("configured-fast", "fast-arrow", common.SelectionFlags{})))
	if trace.Selector != "decision" || trace.Choice != "c2" || trace.ModelCalls != 1 || jevCalls != 1 || openAICalls != 0 {
		t.Fatalf("fast Jev selection: %+v", trace)
	}
	trace = asTrace(s.handle(ctx, makeRequest("reuse-fast", "fast-arrow", hostFallbackFlags)))
	if trace.Selector != "reused" || trace.ModelCalls != 0 || jevCalls != 1 {
		t.Fatalf("fast reuse called a provider: %+v", trace)
	}
	trace = asTrace(s.handle(ctx, makeRequest("force-local", "fast-override-arrow", common.SelectionFlags{Mode: "local"})))
	if trace.Selector != "local" || trace.ModelCalls != 0 || !slices.Equal(trace.Fallback, []string{"local_requested"}) ||
		jevCalls != 1 || openAICalls != 0 {
		t.Fatalf("local override called a provider: %+v", trace)
	}
	if result := s.handle(ctx, makeRequest("jev-preview", "fast-openai-arrow", common.SelectionFlags{
		Decision: "typesafe", Preview: true,
	})); result.Code != "INVALID_SELECTION_OPTIONS" || jevCalls != 1 {
		t.Fatalf("Jev image disclosure was not rejected: %+v", result)
	}
	trace = asTrace(s.handle(ctx, makeRequest("override-provider", "fast-openai-arrow", common.SelectionFlags{Decision: "openai"})))
	if trace.Selector != "decision" || trace.ModelCalls != 1 || jevCalls != 1 || openAICalls != 1 {
		t.Fatalf("explicit provider did not override session: %+v", trace)
	}
	s.jev = func(context.Context, []agentroom.CandidateSummary, bool) (agentroom.DecisionReply, error) {
		jevCalls++
		return agentroom.DecisionReply{}, agentroom.SelectionFailure("throttled")
	}
	trace = asTrace(s.handle(ctx, makeRequest("fast-local-fallback", "fast-failure-arrow", common.SelectionFlags{Mode: "fast"})))
	if trace.Selector != "local" || trace.ModelCalls != 1 || jevCalls != 2 || openAICalls != 1 ||
		!slices.Equal(trace.Fallback, []string{"throttled"}) {
		t.Fatalf("fast must fall back directly to local: %+v", trace)
	}
	s.fastProvider = "openai"
	trace = asTrace(s.handle(ctx, makeRequest("fast-openai", "fast-openai-default", common.SelectionFlags{})))
	if trace.Selector != "decision" || trace.ModelCalls != 1 || jevCalls != 2 || openAICalls != 2 {
		t.Fatalf("fast OpenAI selection: %+v", trace)
	}
	t.Log("fast: zero calls without authorization, one selected provider, legal reuse and local opt-out, direct local fallback")
	s.fastProvider = ""

	started, release := make(chan struct{}), make(chan struct{})
	s.fastProvider = "openai"
	s.decision = func(context.Context, []agentroom.CandidateSummary, bool) (agentroom.DecisionReply, error) {
		close(started)
		<-release
		return agentroom.DecisionReply{Choice: "c2"}, nil
	}
	resultCh := make(chan common.Response, 1)
	wire := makeRequest("racing-choice", "racing-arrow", common.SelectionFlags{Mode: "fast", BudgetMS: 1500, DecisionMS: 1500})
	go func() { resultCh <- s.handle(ctx, wire) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("selector did not start")
	}
	var released bool
	defer func() {
		if !released {
			close(release)
		}
	}()
	peer := ready(b, 2)
	dy := 10.0
	operation := agentroom.NativeEdit{Operation: "peer-race", Kind: "move", ID: "racing-arrow", DY: &dy,
		Depends: map[string]string{"racing-arrow": peer.Tokens()["racing-arrow"]}}
	draft, _, err := operation.Draft(peer, b.RoomTag())
	if err != nil {
		t.Fatal(err)
	}
	plan, err := b.Preview(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	sent, err := b.Commit(ctx, plan, func(agentroom.Outcome) error { return nil })
	if err != nil || sent.Frames != 1 {
		t.Fatalf("peer edit: %+v %v", sent, err)
	}
	for {
		view, err := a.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if view.Tokens()["racing-arrow"] == sent.Effects[0].Token {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(release)
	released = true
	outcome := <-resultCh
	conflict, ok := outcome.Data.(map[string]any)
	if outcome.Code != "CONFLICT" || !ok || conflict["write_frames"] != 0 {
		t.Fatalf("stale Decision answer: %+v", outcome)
	}
	view, err := a.Snapshot(ctx)
	if err != nil || view.WriteFrames != 0 {
		t.Fatalf("selection wrote room state: %+v %v", view, err)
	}
	t.Log("loopback: Decision choice, timeout, and Decision → host → local; stale provider reply returned CONFLICT with zero writes")

	t.Run("same intent after conflict", func(t *testing.T) {
		var retryCalls int
		restarted := &service{session: a, journal: s.journal, plans: make(map[string]agentroom.Plan), fastProvider: "typesafe",
			jev: func(context.Context, []agentroom.CandidateSummary, bool) (agentroom.DecisionReply, error) {
				retryCalls++
				return agentroom.DecisionReply{Choice: "c2"}, nil
			},
		}
		restarted.decision = restarted.jev
		fallback := checkFallbackOffer(t, restarted.handle(ctx, makeRequest("racing-host-fallback", "racing-arrow", hostFallbackFlags)),
			"intent_attempted", "")
		if retryCalls != 0 {
			t.Fatal("explicit host fallback retried the provider")
		}
		host := restarted.handle(ctx, makeRequest("racing-explicit-host", "racing-arrow", common.SelectionFlags{Mode: "agent", Host: true}))
		body, err := json.Marshal(host.Data)
		if err != nil {
			t.Fatal(err)
		}
		offer := decode[hostOffer](t, body)
		if host.Code != "OK" || offer.State != "awaiting_host" || offer.Challenge == "" || len(offer.Candidates) < 2 || retryCalls != 0 {
			t.Fatalf("intent marker suppressed explicit host selection: %+v", host)
		}
		retry := makeRequest("racing-retry", "racing-arrow", common.SelectionFlags{})
		result := asTrace(restarted.handle(ctx, retry))
		t.Logf("same intent with refreshed dependencies and a different operation and provider: model_calls=%d provider_calls=%d selector=%s fallback=%v",
			result.ModelCalls, retryCalls, result.Selector, result.Fallback)
		if result.ModelCalls != 0 || retryCalls != 0 || result.Selector != "local" || !slices.Contains(result.Fallback, "intent_attempted") {
			t.Fatal("same intent repeated provider selection after conflict")
		}
		answer, err := json.Marshal(map[string]string{"challenge_id": offer.Challenge, "candidate_id": offer.Candidates[1].ID})
		if err != nil {
			t.Fatal(err)
		}
		result = asTrace(restarted.handle(ctx, common.Request{Command: "choose", Input: answer}))
		if result.Selector != "agent" || result.Choice != offer.Candidates[1].ID || retryCalls != 0 {
			t.Fatalf("explicit host selection changed: %+v", result)
		}
		answerFallback(t, restarted, fallback, "intent_attempted")
		changed := makeRequest("racing-changed-intent", "racing-arrow", common.SelectionFlags{})
		var input agentroom.LayoutRequest
		if err := json.Unmarshal(changed.Input, &input); err != nil {
			t.Fatal(err)
		}
		input.Label = "Changed"
		changed.Input, err = json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		result = asTrace(restarted.handle(ctx, changed))
		if result.ModelCalls != 1 || retryCalls != 1 || result.Selector != "decision" || result.Choice != "c2" {
			t.Fatalf("changed intent did not use its authorized provider: %+v", result)
		}
		t.Logf("changed label: model_calls=%d provider_calls=%d selector=%s", result.ModelCalls, retryCalls, result.Selector)
	})

	t.Run("blocked saved choice", func(t *testing.T) {
		obstacleData := []byte(`{"id":"cache-obstacle","index":"b00","type":"rectangle","x":202,"y":816,"width":16,"height":16}`)
		obstacle := decode[agentroom.Element](t, obstacleData)
		plan, err := b.Preview(ctx, agentroom.Draft{Operation: "block-cached-choice", Edits: []agentroom.Edit{
			{ID: "cache-obstacle", Create: obstacle},
		}})
		if err != nil {
			t.Fatal(err)
		}
		written, err := b.Commit(ctx, plan, func(agentroom.Outcome) error { return nil })
		if err != nil || written.Frames != 1 {
			t.Fatalf("create obstacle: %+v %v", written, err)
		}
		for {
			view, err = a.Snapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if view.Tokens()["cache-obstacle"] == written.Effects[0].Token {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		req := makeRequest("after-cache-obstacle", "fast-arrow", common.SelectionFlags{Decision: "typesafe"})
		var input agentroom.LayoutRequest
		if err := json.Unmarshal(req.Input, &input); err != nil {
			t.Fatal(err)
		}
		set, _, err := input.Build(view, a.RoomTag())
		_, legal := set.Choice("c2")
		if err != nil || legal || len(set.Candidates) < 2 {
			t.Fatalf("fixture must block saved c2 and leave multiple choices: legal=%t choices=%d err=%v", legal, len(set.Candidates), err)
		}
		for _, tc := range []struct {
			name  string
			flags common.SelectionFlags
		}{
			{"no-host-flag", common.SelectionFlags{Decision: "openai", FallbackAgent: true}},
			{"no-fallback-flag", common.SelectionFlags{Decision: "openai", Host: true}},
		} {
			local := &service{session: a, journal: t.TempDir(), plans: make(map[string]agentroom.Plan)}
			var calls int
			local.decision = func(context.Context, []agentroom.CandidateSummary, bool) (agentroom.DecisionReply, error) {
				calls++
				return agentroom.DecisionReply{Choice: "c1"}, nil
			}
			if err := local.saveChoice(input, "c2"); err != nil {
				t.Fatal(err)
			}
			result := asTrace(local.handle(ctx, makeRequest(tc.name, "fast-arrow", tc.flags)))
			if result.Selector != "local" || result.ModelCalls != 0 || calls != 0 ||
				!slices.Equal(result.Fallback, []string{"saved_position_unavailable"}) {
				t.Fatalf("%s unexpectedly selected externally: %+v calls=%d", tc.name, result, calls)
			}
		}
		callsBefore := jevCalls
		openAICallsBefore := openAICalls
		fallback := checkFallbackOffer(t, s.handle(ctx, makeRequest("blocked-host-fallback", "fast-arrow", hostFallbackFlags)),
			"saved_position_unavailable", "c2")
		if jevCalls != callsBefore || openAICalls != openAICallsBefore {
			t.Fatal("blocked position caused a provider call")
		}
		trace := asTrace(s.handle(ctx, req))
		t.Logf("blocked cached c2: alternatives=%d selector=%s choice=%s model_calls=%d provider_calls=%d fallback=%v",
			len(set.Candidates), trace.Selector, trace.Choice, trace.ModelCalls, jevCalls-callsBefore, trace.Fallback)
		if trace.Selector != "local" || trace.Choice != "c1" || trace.ModelCalls != 0 || jevCalls != callsBefore || openAICalls != openAICallsBefore ||
			!slices.Contains(trace.Fallback, "saved_position_unavailable") {
			t.Fatal("blocked cached position did not reselect locally")
		}
		answerFallback(t, s, fallback, "saved_position_unavailable")
		result := s.handle(ctx, common.Request{Command: "commit", Input: json.RawMessage(`{"operation_id":"after-cache-obstacle"}`)})
		wire, err := json.Marshal(result.Data)
		if err != nil {
			t.Fatal(err)
		}
		sent := decode[agentroom.Outcome](t, wire)
		if result.Code != "UNCONFIRMED" || sent.Frames != 1 || sent.ModelCalls != 0 {
			t.Fatalf("local reselection commit: %+v", result)
		}
		for {
			seen, err := b.Readback(ctx, sent, nil)
			if err != nil {
				t.Fatal(err)
			}
			if seen.Code == "OBSERVED" {
				t.Logf("local reselection: commit=%s frames=%d independent_readback=%s", result.Code, sent.Frames, seen.Code)
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
	})
}
