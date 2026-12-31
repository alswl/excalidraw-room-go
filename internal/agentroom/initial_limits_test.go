package agentroom

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/zishang520/socket.io/v3/pkg/types"
)

func TestNativePendingInitialBudgetKeepsRecentFrames(t *testing.T) {
	for _, test := range []struct {
		name        string
		count       int
		padding     int
		duplicate   bool
		wantPending int
	}{
		{"duplicate content", 2, 4 << 20, true, 1},
		{"byte budget", 3, 4 << 20, false, 1},
		{"frame budget", maxPendingSceneFrames + 1, 0, false, maxPendingSceneFrames},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, send := pendingInitialFixture(t)
			var latest sceneFrame
			for i := range test.count {
				node := vectorElement("node", "a0", 3, 1, false)
				if !test.duplicate {
					node.set("candidate", i)
				}
				if test.padding != 0 {
					node.set("metadata", strings.Repeat("x", test.padding))
				}
				frame, size := send("SCENE_INIT", node)
				latest = frame
				err := r.acceptScene(frame, size)
				t.Logf("INIT %d: size=%d pending=%d retained_bytes=%d err=%v", i+1, size, len(r.pendingInitials), r.initialBytes, err)
				if err != nil {
					t.Fatalf("incomplete INIT closed admission: %v", err)
				}
				if r.ready || r.initial.Frame != "" || len(r.pendingInitials) > maxPendingSceneFrames || r.initialBytes > maxPendingSceneBytes {
					t.Fatal("incomplete INIT enabled writes or exceeded the retention budget")
				}
			}
			if len(r.pendingInitials) != test.wantPending {
				t.Fatalf("retained %d candidates, want %d", len(r.pendingInitials), test.wantPending)
			}
			last := r.pendingInitials[len(r.pendingInitials)-1]
			if last.receipt != latest.receipt {
				t.Fatal("the latest actual INIT was not retained")
			}
			update, size := send("SCENE_UPDATE", vectorElement("node", "a0", 5, 1, false), vectorElement("deleted", "a1", 7, 1, true))
			if err := r.acceptScene(update, size); err != nil {
				t.Fatal(err)
			}
			if !r.ready || r.initial.Frame != latest.receipt || r.initial.Scene != sceneRevision(latest.Payload.Elements) ||
				!r.initial.ReadAt.Equal(last.observedAt) {
				t.Fatal("a compatible update did not promote the newest actual INIT")
			}
			if len(r.pendingInitials) != 0 || r.initialBytes != 0 || len(r.buffered) != 0 || r.bufferSize != 0 {
				t.Fatal("admission left pending frames behind")
			}
		})
	}
}

func TestNativeOversizedInitialCandidateLeavesConnectionPending(t *testing.T) {
	for _, updateFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("update_first_%t", updateFirst), func(t *testing.T) {
			r, encode := pendingInitialFixture(t)
			retained := sceneRevision(r.wire)
			bigInitial := vectorElement("init-padding", "a2", 1, 1, false)
			bigInitial.set("metadata", strings.Repeat("i", 3<<20))
			bigUpdate := vectorElement("update-padding", "a3", 1, 1, false)
			bigUpdate.set("metadata", strings.Repeat("u", 3<<20))
			send := func(kind string, elements ...Element) sceneFrame {
				t.Helper()
				frame, size := encode(kind, elements...)
				err := r.acceptScene(frame, size)
				t.Logf("%s: size=%d state=%s warning=%s err=%v", kind, size, r.snapshot.State, r.snapshot.Warning, err)
				if err != nil {
					t.Fatalf("individual candidate closed admission: %v", err)
				}
				return frame
			}
			if updateFirst {
				send("SCENE_UPDATE", bigUpdate)
			}
			rejected := send("SCENE_INIT", bigInitial)
			if !updateFirst {
				send("SCENE_UPDATE", bigUpdate)
			}
			if r.ready || r.initial.Frame != "" || sceneRevision(r.wire) != retained ||
				len(r.pendingInitials) != 0 || r.initialBytes != 0 || len(r.buffered) != 1 {
				t.Fatal("an oversized candidate leaked state or discarded a valid update")
			}
			send("SCENE_INIT", vectorElement("node", "a0", 4, 1, false))
			if r.ready {
				t.Fatal("missing tombstone enabled writes after a candidate was discarded")
			}
			fresh := send("SCENE_INIT", vectorElement("node", "a0", 4, 1, false), vectorElement("deleted", "a1", 7, 1, true))
			if !r.ready || r.initial.Frame != fresh.receipt || r.initial.Frame == rejected.receipt ||
				byID(r.wire)["update-padding"] == nil || byID(r.wire)["init-padding"] != nil {
				t.Fatal("qualifying INIT did not reconcile independently of the dropped candidate")
			}
		})
	}
}

// Generate independent authenticated native frames with actual decoded byte counts.
func pendingInitialFixture(t *testing.T) (*replica, func(string, ...Element) (sceneFrame, int)) {
	t.Helper()
	r := &replica{snapshot: Snapshot{State: "awaiting_initial", Connection: "new"}, witnesses: make(map[string]witness)}
	if err := r.merge([]Element{vectorElement("node", "a0", 4, 1, false), vectorElement("deleted", "a1", 7, 1, true)}, nil); err != nil {
		t.Fatal(err)
	}
	invite, err := ParseInvite(NewInvite())
	if err != nil {
		t.Fatal(err)
	}
	return r, func(kind string, elements ...Element) (sceneFrame, int) {
		t.Helper()
		frame := sceneFrame{Type: kind}
		frame.Payload.Elements, frame.Payload.SocketID = elements, "fixture-peer"
		body, err := json.Marshal(frame)
		if err != nil {
			t.Fatal(err)
		}
		iv := make([]byte, invite.aead.NonceSize())
		rand.Read(iv)
		args := []any{types.NewBytesBuffer(invite.aead.Seal(nil, iv, body, nil)), types.NewBytesBuffer(iv)}
		opened, size, err := openFrame(invite.aead, args)
		if err != nil || size != len(body) {
			t.Fatalf("invalid fixture frame: size=%d expected=%d err=%v", size, len(body), err)
		}
		return opened, size
	}
}

func TestNativePendingInitialFallsBackAfterCandidateLimit(t *testing.T) {
	r, encode := pendingInitialFixture(t)
	send := func(kind string, elements ...Element) sceneFrame {
		t.Helper()
		frame, size := encode(kind, elements...)
		if err := r.acceptScene(frame, size); err != nil {
			t.Fatal(err)
		}
		return frame
	}
	small := send("SCENE_INIT", vectorElement("node", "a0", 4, 1, false))
	padding := vectorElement("init-padding", "a2", 1, 1, false)
	padding.set("metadata", strings.Repeat("i", 3<<20))
	send("SCENE_INIT", vectorElement("node", "a0", 4, 1, false), padding)
	if r.ready || len(r.pendingInitials) != 2 {
		t.Fatal("both initial candidates should wait for the tombstone")
	}
	update := vectorElement("update-padding", "a3", 1, 1, false)
	update.set("metadata", strings.Repeat("u", 3<<20))
	send("SCENE_UPDATE", update, vectorElement("deleted", "a1", 7, 1, true))
	if !r.ready || r.initial.Frame != small.receipt || byID(r.wire)["init-padding"] != nil {
		t.Fatal("the oversized newer candidate prevented the eligible earlier one")
	}
}

func TestNativePendingUpdateBudgetRemainsBounded(t *testing.T) {
	r, encode := pendingInitialFixture(t)
	padding := vectorElement("update-padding", "a2", 1, 1, false)
	padding.set("metadata", strings.Repeat("u", 4<<20))
	for i := range 2 {
		update, size := encode("SCENE_UPDATE", padding)
		err := r.acceptScene(update, size)
		if i == 0 && err != nil || i == 1 && Code(err) != "LIMIT_EXCEEDED" {
			t.Fatalf("update %d: %v", i+1, err)
		}
	}
	if r.ready || len(r.buffered) != 1 || r.bufferSize > maxPendingSceneBytes {
		t.Fatal("the UPDATE retention budget changed")
	}
}
