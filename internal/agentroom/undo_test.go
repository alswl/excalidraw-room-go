package agentroom

import (
	"encoding/json"
	"maps"
	"testing"
)

func TestNativeUndoProjectionKeepsRevisionFence(t *testing.T) {
	wire := vectorElement("append", "a2", 1, 3, false)
	projected := maps.Clone(wire)
	projected.set("index", "a3")
	view := Snapshot{Elements: []Element{projected}, wireIndices: map[string]json.RawMessage{"append": wire["index"]}}
	undo := UndoRecord{
		Edits:   []Edit{{ID: "append", Set: Element{"isDeleted": json.RawMessage("true")}}},
		Depends: map[string]string{"append": token(wire)},
	}
	// A journal created before wire dependencies were stored can still use
	// its original token when it is an exact match for the native revision.
	if draft, conflicts, err := undo.Draft("undo-old-record", view); err != nil || draft.Depends["append"] != token(projected) {
		t.Fatalf("index projection invalidated an unchanged native revision: %v %v", conflicts, err)
	}
	projected.set("version", 2)
	if _, conflicts, err := undo.Draft("undo-changed", view); Code(err) != "CONFLICT" || len(conflicts) != 1 || conflicts[0] != "append" {
		t.Fatalf("changed revision was accepted: %v %v", conflicts, err)
	}
}
