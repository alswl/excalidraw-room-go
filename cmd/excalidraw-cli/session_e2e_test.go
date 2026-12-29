package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
)

type casGate struct {
	arrived atomic.Int32
	open    chan struct{}
}

func (g *casGate) wait() {
	if g.arrived.Add(1) == 2 {
		close(g.open)
	}
	select {
	case <-g.open:
	case <-time.After(4 * time.Second):
	}
}

func cutConnection(t *testing.T, w http.ResponseWriter) {
	t.Helper()
	conn, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		t.Errorf("cut connection: %v", err)
		return
	}
	_ = conn.Close()
}

type watchEvent struct {
	Event    string             `json:"event"`
	Presence agentroom.Presence `json:"presence"`
}

func exerciseSessions(t *testing.T, ctx context.Context,
	run func(int, string, ...string) testResult,
	batch func(string, map[string]string, ...map[string]any) string,
	read func(string) testResult,
	bin, endpoint, a, b, dir string, before, after, watchDrop *atomic.Bool, gate *atomic.Pointer[casGate],
) {
	t.Helper()
	sessionA, sessionB := filepath.Join(dir, "session-a"), filepath.Join(dir, "session-b")
	joinedA := run(0, "OK", "room", "join", "--invite-file", a, "--session-out", sessionA)
	if members := run(0, "OK", "room", "members", "--invite-file", b).Presence.Members; !slices.Equal(members, []string{joinedA.Member}) {
		t.Fatal("joined member missing")
	}
	args := []string{"session", "serve", "--server", endpoint, "--invite-file", a, "--session-file", sessionA, "--count", "4"}
	watch := exec.CommandContext(ctx, bin, args...)
	stdout, err := watch.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := watch.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if watch.ProcessState == nil {
			_ = watch.Process.Kill()
			_ = watch.Wait()
		}
	}()
	lines := make(chan string, 16)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
	}()
	next := func(kind string) watchEvent {
		t.Helper()
		select {
		case line := <-lines:
			t.Logf("excalidraw-cli %s\n%s", strings.Join(args, " "), line)
			var event watchEvent
			if json.Unmarshal([]byte(line), &event) != nil || event.Event != kind {
				t.Fatalf("watch wanted %s, received %s", kind, line)
			}
			return event
		case <-time.After(5 * time.Second):
			t.Fatalf("watch did not emit %s", kind)
		}
		return watchEvent{}
	}
	next("snapshot")
	joinedB := run(0, "OK", "room", "join", "--invite-file", b, "--session-out", sessionB)
	if event := next("changes"); !slices.Contains(event.Presence.Members, joinedB.Member) ||
		!slices.ContainsFunc(event.Presence.Events, func(e agentroom.Event) bool { return e.Kind == "joined" && e.Member == joinedB.Member }) {
		t.Fatal("watch did not report B's join")
	}
	node := batch("watched-change", nil, map[string]any{"op": "rectangle", "id": "node", "x": 10, "y": 10, "width": 40, "height": 40})
	watched := run(0, "COMMITTED", "scene", "apply", "--invite-file", b, "--input", node, "--confirm", "room")
	if event := next("changes"); event.Presence.Revision != watched.Receipt.Revision ||
		!slices.ContainsFunc(event.Presence.Events, func(e agentroom.Event) bool {
			return e.Kind == "scene" && e.Revision == watched.Receipt.Revision
		}) {
		t.Fatal("watch did not report the authenticated scene revision")
	}
	watchDrop.Store(true)
	next("disconnected")
	if event := next("changes"); !event.Presence.Gap || !slices.Contains(event.Presence.Members, joinedA.Member) {
		t.Fatal("watch did not report a reconnect gap and a current membership snapshot")
	}
	run(0, "OK", "room", "leave", "--invite-file", b, "--session-file", sessionB)
	if event := next("changes"); slices.Contains(event.Presence.Members, joinedB.Member) ||
		!slices.ContainsFunc(event.Presence.Events, func(e agentroom.Event) bool { return e.Kind == "left" && e.Member == joinedB.Member }) {
		t.Fatal("watch did not report B's leave")
	}
	for line := range lines {
		t.Log(line)
	}
	if err := watch.Wait(); err != nil {
		t.Fatal(err)
	}
	t.Log("session serve exit=0")
	run(3, "SESSION_LEFT", "room", "reconnect", "--invite-file", b, "--session-file", sessionB)

	makeNode := func(id string) string {
		return batch(id, nil, map[string]any{"op": "rectangle", "id": "node", "x": 10, "y": 10, "width": 40, "height": 40})
	}
	apply := func(exit int, code, file string) testResult {
		return run(exit, code, "scene", "apply", "--invite-file", a, "--input", file, "--confirm", "room")
	}
	recover := func(exit int, code, id string) testResult {
		return run(exit, code, "room", "reconnect", "--invite-file", a, "--session-file", sessionA, "--request-id", id)
	}
	unwritten := makeNode("dropped-before-commit")
	before.Store(true)
	apply(6, "UNCONFIRMED", unwritten)
	recover(6, "UNCONFIRMED", "dropped-before-commit")
	first := apply(0, "COMMITTED", unwritten)
	written := makeNode("dropped-after-commit")
	after.Store(true)
	apply(6, "UNCONFIRMED", written)
	second := recover(0, "COMMITTED", "dropped-after-commit")
	replay := apply(0, "COMMITTED", written)
	if !replay.Repeated || second.Receipt != replay.Receipt || second.Receipt.Revision != first.Receipt.Revision+1 {
		t.Fatal("recovery or replay duplicated a commit")
	}

	parallel := func(fileA, fileB string) []string {
		t.Helper()
		current := &casGate{open: make(chan struct{})}
		gate.Store(current)
		defer gate.Store(nil)
		results := make(chan []byte, 2)
		for i, file := range []string{fileA, fileB} {
			invite := []string{a, b}[i]
			go func() {
				args := []string{"scene", "apply", "--server", endpoint, "--invite-file", invite, "--input", file, "--confirm", "room"}
				raw, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
				code := 0
				if err != nil {
					if exit, ok := err.(*exec.ExitError); ok {
						code = exit.ExitCode()
					} else {
						code = -1
					}
				}
				t.Logf("excalidraw-cli %s\nexit=%d\n%s", strings.Join(args, " "), code, raw)
				results <- raw
			}()
		}
		var codes []string
		for len(codes) < 2 {
			select {
			case raw := <-results:
				var result testResult
				if json.Unmarshal(bytes.TrimSpace(raw), &result) != nil {
					t.Fatalf("parallel result invalid: %s", raw)
				}
				codes = append(codes, result.Code)
			case <-time.After(5 * time.Second):
				t.Fatal("parallel commits did not finish")
			}
		}
		slices.Sort(codes)
		return codes
	}
	// Barriers force both clients to propose from the same head before a CAS decision.
	if codes := parallel(makeNode("disjoint-a"), makeNode("disjoint-b")); !slices.Equal(codes, []string{"COMMITTED", "COMMITTED"}) {
		t.Fatalf("disjoint CAS rebase: %v", codes)
	}
	base := read(a)
	id := first.Change.IDs["node"]
	otherID := watched.Change.IDs["node"]
	aEdit := batch("disjoint-edit-a", base.Tokens, map[string]any{"op": "move", "id": id, "x": 115, "y": 30})
	bEdit := batch("disjoint-edit-b", base.Tokens, map[string]any{"op": "move", "id": otherID, "x": 190, "y": 30})
	if codes := parallel(aEdit, bEdit); !slices.Equal(codes, []string{"COMMITTED", "COMMITTED"}) {
		t.Fatalf("disjoint element edits: %v", codes)
	}
	base = read(a)
	move := func(name string, x int) string {
		return batch(name, base.Tokens, map[string]any{"op": "move", "id": id, "x": x, "y": 30})
	}
	if codes := parallel(move("same-a", 120), move("same-b", 140)); !slices.Equal(codes, []string{"COMMITTED", "CONFLICT"}) {
		t.Fatalf("same object race: %v", codes)
	}
	base = read(a)
	deleteInput := batch("session-delete", base.Tokens, map[string]any{"op": "delete", "id": id})
	if codes := parallel(move("delete-racing-edit", 160), deleteInput); !slices.Equal(codes, []string{"COMMITTED", "CONFLICT"}) {
		t.Fatalf("delete versus edit race: %v", codes)
	}
	countOnce := makeNode("simultaneous-replay")
	revision := read(a).Revision
	if codes := parallel(countOnce, countOnce); !slices.Equal(codes, []string{"COMMITTED", "COMMITTED"}) ||
		read(b).Revision != revision+1 {
		t.Fatal("simultaneous replay did not commit exactly once")
	}
}
