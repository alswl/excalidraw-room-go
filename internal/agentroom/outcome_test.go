package agentroom

import (
	"errors"
	"net/http"
	"reflect"
	"testing"
)

func TestCommittedOutcomeUsesOriginalProposal(t *testing.T) {
	client, err := NewClient("http://127.0.0.1:9000")
	if err != nil {
		t.Fatal(err)
	}
	invite := client.NewInvite()
	root, err := invite.Seal(2, []byte("scene"))
	if err != nil {
		t.Fatal(err)
	}
	input := Commit{ID: "import", Digest: "intent", Root: root}
	want := Change{IDs: map[string]string{"shape": "new-shape"}, FileIDs: map[string]string{"file": "new-file"}}
	sealed, err := invite.sealOutcome(input, want)
	if err != nil {
		t.Fatal(err)
	}
	receipt := Receipt{ID: input.ID, Digest: input.Digest, Epoch: input.Epoch, Revision: input.Revision, Proposal: input.proposal()}
	got, err := invite.openOutcome(receiptOutcome{Receipt: receipt, Outcome: sealed})
	if err != nil || !reflect.DeepEqual(want, got) {
		t.Fatalf("committed outcome: %v, %v", got, err)
	}
	otherRoot, err := invite.Seal(2, []byte("scene"))
	if err != nil {
		t.Fatal(err)
	}
	mismatches := map[string]func(*Receipt){
		"proposal": func(r *Receipt) { r.Proposal = (Commit{Root: otherRoot}).proposal() },
		"request":  func(r *Receipt) { r.ID = "different" },
		"intent":   func(r *Receipt) { r.Digest = "different" },
		"revision": func(r *Receipt) { r.Revision++ },
		"epoch":    func(r *Receipt) { r.Epoch = "different" },
	}
	for name, mismatch := range mismatches {
		t.Run(name, func(t *testing.T) {
			different := receipt
			mismatch(&different)
			_, err := invite.openOutcome(receiptOutcome{Receipt: different, Outcome: sealed})
			var failure *Failure
			if !errors.As(err, &failure) || failure.Code != "UNCONFIRMED" {
				t.Fatalf("unmatched receipt outcome: %v", err)
			}
		})
	}
}

func TestOutcomeBudgetKeepsRecordedReceipt(t *testing.T) {
	c := Coordinator{outcomeBytes: maxOutcomeBytes - 28}
	room := &room{root: Root{Epoch: "epoch", Revision: 1}, receipts: make(map[string]receiptOutcome)}
	result := make([]byte, 28)
	change := Commit{ID: "first", Root: Root{Epoch: room.root.Epoch, Revision: 2}, Outcome: result}
	first, status, code := c.record(room, change)
	if status != http.StatusCreated || code != "" {
		t.Fatalf("last fitting outcome: status=%d code=%s", status, code)
	}
	next := Commit{ID: "second", Root: Root{Epoch: room.root.Epoch, Revision: 3}, Outcome: result}
	if _, status, code := c.record(room, next); status != http.StatusRequestEntityTooLarge || code != "LIMIT_EXCEEDED" ||
		room.root.Revision != 2 || len(room.receipts) != 1 {
		t.Fatalf("outcome budget changed the room: status=%d code=%s", status, code)
	}
	replay, status, code := c.record(room, change)
	if status != http.StatusOK || code != "" || !reflect.DeepEqual(replay, first) {
		t.Fatal("a full outcome budget changed the existing receipt")
	}
}
