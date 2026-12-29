package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
	"github.com/alswl/excalidraw-room-go/pkg/config"
	"github.com/alswl/excalidraw-room-go/pkg/server"
)

type orderedProposals struct {
	count     atomic.Int32
	first     chan struct{}
	second    chan struct{}
	committed chan struct{}
}

type observedProposal struct {
	status   int
	proposal string
	applied  string
}

func TestAgentRoomReceiptReconciliation(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "excalidraw-cli")
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	commit := buildTestCLI(t, ctx, bin)
	provision := strings.Repeat("R", 43)
	app := server.New(config.Config{AgentRoomCreateToken: provision, StaticDir: dir})
	defer func() { _ = app.Close() }()
	var gate atomic.Pointer[orderedProposals]
	var dropBefore, dropAfter, dropReplay atomic.Bool
	var mu sync.Mutex
	observed := make(map[string][]observedProposal)
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			app.Handler.ServeHTTP(w, r)
			return
		}
		raw, err := io.ReadAll(r.Body)
		var submitted agentroom.Commit
		if err != nil || json.Unmarshal(raw, &submitted) != nil {
			t.Error("could not read test submission")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		hash := sha256.Sum256(submitted.Sealed)
		entry := observedProposal{proposal: hex.EncodeToString(hash[:])}
		defer func() {
			mu.Lock()
			defer mu.Unlock()
			observed[submitted.ID] = append(observed[submitted.ID], entry)
			t.Logf("request=%s proposed_revision=%d http=%d proposal=%s applied=%s",
				submitted.ID, submitted.Revision, entry.status, entry.proposal, entry.applied)
		}()
		if dropBefore.Swap(false) {
			cutConnection(t, w)
			return
		}
		if order := gate.Load(); order != nil {
			var wait <-chan struct{}
			switch order.count.Add(1) {
			case 1:
				close(order.first)
				wait = order.second
				defer close(order.committed)
			case 2:
				close(order.second)
				wait = order.committed
			}
			if wait != nil {
				select {
				case <-wait:
				case <-ctx.Done():
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
			}
		}
		response := httptest.NewRecorder()
		app.Handler.ServeHTTP(response, r)
		entry.status = response.Code
		entry.applied = response.Header().Get("X-Agent-Applied-Proposal")
		if dropAfter.Swap(false) || (entry.status == http.StatusOK && dropReplay.Swap(false)) {
			cutConnection(t, w)
			return
		}
		for key, values := range response.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(response.Code)
		_, _ = w.Write(response.Body.Bytes())
	}))
	defer svc.Close()
	defer cancel()

	write := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	type output struct {
		args []string
		blob []byte
		err  error
	}
	call := func(args ...string) output {
		if args[0] != "version" {
			args = append(args, "--server", svc.URL)
		}
		blob, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
		return output{args, blob, err}
	}
	check := func(out output, wantExit int, wantCode string) testResult {
		t.Helper()
		exit := 0
		if out.err != nil {
			if failure, ok := out.err.(*exec.ExitError); ok {
				exit = failure.ExitCode()
			} else {
				t.Fatal(out.err)
			}
		}
		t.Logf("excalidraw-cli %s\nexit=%d\n%s", strings.Join(out.args, " "), exit, out.blob)
		var result testResult
		if err := json.Unmarshal(out.blob, &result); err != nil || exit != wantExit || result.Code != wantCode {
			t.Fatalf("exit=%d want %d, code=%q want %q, JSON error=%v", exit, wantExit, result.Code, wantCode, err)
		}
		return result
	}
	run := func(exit int, code string, args ...string) testResult {
		t.Helper()
		return check(call(args...), exit, code)
	}
	if version := run(0, "OK", "version"); version.Commit != commit {
		t.Fatalf("CLI commit=%s, want %s", version.Commit, commit)
	}
	a := filepath.Join(dir, "a.invite")
	run(0, "OK", "room", "create", "--create-token-file", write("create.token", []byte(provision)), "--invite-out", a)
	raw, err := os.ReadFile(a)
	if err != nil {
		t.Fatal(err)
	}
	b := write("b.invite", raw)
	ah, bh := filepath.Join(dir, "a.history"), filepath.Join(dir, "b.history")
	read := func() testResult { return run(0, "OK", "scene", "list", "--invite-file", a) }
	input := func(file, id string, x int) string {
		t.Helper()
		xCoord, yCoord := float64(x), 25.0
		body, err := json.Marshal(agentroom.Batch{
			Protocol: 1, ID: id,
			Ops: []agentroom.Operation{{Op: "rectangle", ID: "box", X: &xCoord, Y: &yCoord, Width: 40, Height: 50}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return write(file+".json", body)
	}
	apply := func(invite, file, history string) []string {
		args := []string{"scene", "apply", "--invite-file", invite, "--input", file, "--confirm", "room"}
		if history != "" {
			args = append(args, "--history", history)
		}
		return args
	}
	undo := func(invite, history, id string) []string {
		return []string{"scene", "undo", "--invite-file", invite, "--history", history, "--id", id, "--confirm", "room"}
	}
	race := func(first, second []string, exit int, code string) (testResult, testResult) {
		t.Helper()
		order := &orderedProposals{first: make(chan struct{}), second: make(chan struct{}), committed: make(chan struct{})}
		gate.Store(order)
		defer gate.Store(nil)
		result := make(chan output, 1)
		go func() { result <- call(first...) }()
		select {
		case <-order.first:
		case early := <-result:
			t.Fatalf("first proposal never reached coordinator: %s", early.blob)
		case <-ctx.Done():
			t.Fatal("timed out waiting for first proposal")
		}
		other := call(second...)
		winner := <-result
		if order.count.Load() < 2 {
			t.Fatal("test did not produce two competing proposals")
		}
		return check(winner, 0, "COMMITTED"), check(other, exit, code)
	}
	saw := func(id string, statuses ...int) []observedProposal {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		got := append([]observedProposal(nil), observed[id]...)
		var actual []int
		for _, entry := range got {
			actual = append(actual, entry.status)
		}
		// Response writers complete independently even when the coordinator order is fixed.
		for _, status := range statuses {
			found := false
			for i, entry := range actual {
				if entry == status {
					actual = append(actual[:i], actual[i+1:]...)
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("%s HTTP outcomes=%+v, want %v", id, got, statuses)
			}
		}
		if len(actual) != 0 {
			t.Fatalf("%s unexpected HTTP outcomes: %+v", id, got)
		}
		return got
	}

	bPrevious := run(0, "COMMITTED", apply(b, input("b-own", "b-own", 55), bh)...)
	base := read()
	same := input("same", "same", 100)
	winner, replay := race(apply(a, same, ah), apply(b, same, bh), 0, "COMMITTED")
	entries := saw("same", 201, 200)
	if winner.Repeated || !replay.Repeated || winner.Receipt != replay.Receipt || winner.Receipt.Revision != base.Revision+1 ||
		len(winner.Change.Affected) != 1 || !reflect.DeepEqual(winner.Change, replay.Change) || entries[0].proposal == entries[1].proposal ||
		entries[0].applied != winner.Receipt.Proposal || entries[1].applied != winner.Receipt.Proposal {
		t.Fatal("same-ID proposals did not resolve to one actual commit")
	}
	created := winner.Change.IDs["box"]
	run(0, "COMMITTED", undo(b, bh, "undo-b-own")...)
	afterPeerUndo := byID(t, read().Document)
	if string(afterPeerUndo[created]["isDeleted"]) != "false" ||
		string(afterPeerUndo[bPrevious.Change.IDs["box"]]["isDeleted"]) != "true" {
		t.Fatal("the replaying agent did not retain its own earlier undo history")
	}
	run(0, "COMMITTED", undo(a, ah, "undo-same-winner")...)
	if string(byID(t, read().Document)[created]["isDeleted"]) != "true" {
		t.Fatal("the winning agent could not undo its actual proposal")
	}

	base = read()
	first, _ := race(apply(a, input("different-a", "different", 160), ah),
		apply(b, input("different-b", "different", 190), bh), 2, "REQUEST_ID_REUSED")
	saw("different", 201, 409)
	afterDifferent := read()
	if afterDifferent.Revision != base.Revision+1 || string(byID(t, afterDifferent.Document)[first.Change.IDs["box"]]["x"]) != "160" {
		t.Fatal("different intent replaced the first commit")
	}

	base = read()
	x, y := race(apply(a, input("disjoint-a", "disjoint-a", 230), ""), apply(b, input("disjoint-b", "disjoint-b", 290), ""), 0, "COMMITTED")
	saw("disjoint-a", 201)
	saw("disjoint-b", 409, 201)
	afterDisjoint := read()
	final := byID(t, afterDisjoint.Document)
	if x.Repeated || y.Repeated || afterDisjoint.Revision != base.Revision+2 ||
		string(final[x.Change.IDs["box"]]["x"]) != "230" || string(final[y.Change.IDs["box"]]["x"]) != "290" {
		t.Fatal("different IDs on the same base did not commit both intents")
	}

	lost := input("lost", "lost", 320)
	base = read()
	dropAfter.Store(true)
	run(6, "UNCONFIRMED", apply(a, lost, ah)...)
	status := run(0, "COMMITTED", "request", "status", "--invite-file", b, "--id", "lost")
	recovered := run(0, "COMMITTED", apply(a, lost, ah)...)
	logs := saw("lost", 201)
	if !recovered.Repeated || status.Receipt != recovered.Receipt || status.Receipt.Proposal != logs[0].proposal ||
		status.Change.IDs["box"] == "" || !reflect.DeepEqual(status.Change, recovered.Change) || read().Revision != base.Revision+1 {
		t.Fatal("lost reply did not recover the original winning proposal")
	}
	run(0, "COMMITTED", undo(a, ah, "undo-lost")...)

	unsubmitted := input("resume", "resume", 400)
	base = read()
	dropBefore.Store(true)
	run(6, "UNCONFIRMED", apply(a, unsubmitted, ah)...)
	run(6, "UNCONFIRMED", "request", "status", "--invite-file", b, "--id", "resume")
	resumed := run(0, "COMMITTED", apply(a, unsubmitted, ah)...)
	logs = saw("resume", 0, 201)
	if resumed.Repeated || read().Revision != base.Revision+1 || logs[0].proposal != logs[1].proposal ||
		len(resumed.Change.IDs) != 1 || resumed.Change.IDs["box"] == "" {
		t.Fatal("resume before commit did not submit the exact pending proposal once")
	}
	run(0, "COMMITTED", undo(a, ah, "undo-resumed")...)

	kept := run(0, "COMMITTED", apply(b, input("before-lost-replay", "before-lost-replay", 420), bh)...)
	base = read()
	loss := input("lost-replay", "lost-replay", 460)
	dropReplay.Store(true)
	won, _ := race(apply(a, loss, ah), apply(b, loss, bh), 6, "UNCONFIRMED")
	saw("lost-replay", 201, 200)
	if status := run(0, "COMMITTED", "request", "status", "--invite-file", b, "--id", "lost-replay"); status.Receipt != won.Receipt ||
		!reflect.DeepEqual(status.Change, won.Change) || read().Revision != base.Revision+1 {
		t.Fatal("lost replay response did not resolve to the winner's receipt")
	}
	run(0, "COMMITTED", undo(b, bh, "undo-previous-after-lost-replay")...)
	afterLostReplay := byID(t, read().Document)
	if string(afterLostReplay[won.Change.IDs["box"]]["isDeleted"]) != "false" ||
		string(afterLostReplay[kept.Change.IDs["box"]]["isDeleted"]) != "true" {
		t.Fatal("losing journal acquired undo ownership after a lost replay response")
	}
}
