package agentroom

import (
	"slices"
	"testing"
)

func TestNativeReconnectRejectsIncompleteInitial(t *testing.T) {
	live := vectorElement("node", "a0", 4, 3, false)
	deleted := vectorElement("deleted", "a1", 7, 3, true)
	for _, test := range []struct {
		name    string
		initial []Element
	}{
		{"older revision", []Element{vectorElement("node", "a0", 3, 3, false), deleted}},
		{"losing nonce", []Element{vectorElement("node", "a0", 4, 9, false), deleted}},
		{"old live copy of deleted element", []Element{live, vectorElement("deleted", "a1", 6, 3, false)}},
		{"missing tombstone", []Element{live}},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := replica{snapshot: Snapshot{State: "awaiting_initial", Connection: "new"}, witnesses: make(map[string]witness)}
			if err := r.merge([]Element{live, deleted}, nil); err != nil {
				t.Fatal(err)
			}
			patch := sceneFrame{Type: "SCENE_UPDATE"}
			patch.Payload.Elements = []Element{vectorElement("buffered", "a2", 1, 3, false)}
			if err := r.acceptScene(patch, 100); err != nil {
				t.Fatal(err)
			}
			initial := sceneFrame{Type: "SCENE_INIT", receipt: "stale"}
			initial.Payload.Elements = test.initial
			if err := r.acceptScene(initial, 100); err != nil {
				t.Fatal(err)
			}
			t.Logf("after incomplete SCENE_INIT: state=%s elements=%v tombstone=%v pending=%d", r.snapshot.State,
				ids(r.wire), field[bool](byID(r.wire)["deleted"], "isDeleted"), len(r.buffered))
			if r.ready || r.snapshot.State != "awaiting_initial" || len(r.buffered) != 1 ||
				len(r.wire) != 2 || token(r.wire[0]) != token(live) || token(r.wire[1]) != token(deleted) {
				t.Fatal("incomplete initial scene replaced the complete retained scene or unlocked writes")
			}
			initial.receipt = "fresh"
			initial.Payload.Elements = []Element{live, deleted}
			if err := r.acceptScene(initial, 100); err != nil {
				t.Fatal(err)
			}
			if !r.ready || r.snapshot.State != "ready" || r.snapshot.Source != "scene_init" ||
				r.initial.Frame != "fresh" || len(r.buffered) != 0 ||
				!slices.Equal(ids(r.wire), []string{"node", "deleted", "buffered"}) ||
				field[int64](r.wire[0], "version") != 4 || !field[bool](r.wire[1], "isDeleted") {
				t.Fatal("complete initial scene did not merge buffered updates and preserve the tombstone")
			}
		})
	}
}

func TestNativeReconnectUsesOnlyObservedInitialAndUpdates(t *testing.T) {
	live := vectorElement("node", "a0", 4, 3, false)
	deleted := vectorElement("deleted", "a1", 7, 3, true)
	stale := vectorElement("node", "a0", 3, 3, false)
	newer := vectorElement("node", "a0", 5, 3, false)
	for _, test := range []struct {
		name   string
		update []Element
		ready  bool
	}{
		{"buffer fills revision and tombstone", []Element{newer, deleted}, true},
		{"buffer omits tombstone", []Element{newer}, false},
		{"buffer contains stale live element", []Element{newer, vectorElement("deleted", "a1", 6, 3, false)}, false},
		{"buffer contains exact revision tie with different state", []Element{newer, vectorElement("deleted", "a1", 7, 3, false)}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := replica{snapshot: Snapshot{State: "awaiting_initial", Connection: "new"}, witnesses: make(map[string]witness)}
			if err := r.merge([]Element{live, deleted}, nil); err != nil {
				t.Fatal(err)
			}
			retained := sceneRevision(r.wire)
			update := sceneFrame{Type: "SCENE_UPDATE"}
			update.Payload.Elements, update.Payload.SocketID = test.update, "peer"
			if err := r.acceptScene(update, 100); err != nil {
				t.Fatal(err)
			}
			updateAt := r.buffered[0].observedAt
			initial := sceneFrame{Type: "SCENE_INIT", receipt: "observed-frame"}
			initial.Payload.Elements = []Element{stale}
			if err := r.acceptScene(initial, 100); err != nil {
				t.Fatal(err)
			}
			t.Logf("state=%s warning=%s buffered=%d witnesses=%d", r.snapshot.State, r.snapshot.Warning, len(r.buffered), len(r.witnesses))
			if r.ready != test.ready {
				t.Fatalf("ready=%t, want %t", r.ready, test.ready)
			}
			if test.ready {
				if sceneRevision(r.wire) != sceneRevision([]Element{newer, deleted}) || len(r.witnesses) != 2 ||
					r.initial.Scene == sceneRevision(r.wire) || len(r.buffered) != 0 || updateAt.IsZero() ||
					!r.witnesses["node"].at.Equal(updateAt) {
					t.Fatal("merged state must retain the tombstone and distinguish the untouched initial receipt")
				}
			} else if sceneRevision(r.wire) != retained || len(r.witnesses) != 0 || r.initial.Frame != "" || len(r.buffered) != 1 {
				t.Fatal("rejected initial leaked state or readback evidence")
			}
		})
	}
}
