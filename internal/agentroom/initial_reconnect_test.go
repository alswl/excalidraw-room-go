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
			patch.Payload.Elements = []Element{vectorElement("node", "a0", 5, 3, false)}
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
				!slices.Equal(ids(r.wire), []string{"node", "deleted"}) ||
				field[int64](r.wire[0], "version") != 5 || !field[bool](r.wire[1], "isDeleted") {
				t.Fatal("complete initial scene did not merge buffered updates and preserve the tombstone")
			}
		})
	}
}
