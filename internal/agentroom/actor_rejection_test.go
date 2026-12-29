package agentroom

import (
	"bytes"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestActorRejectionRequiresExactHead(t *testing.T) {
	const id = "12345678901234567890"
	const epoch = "01234567890123456789"
	const actor = "abcd1234567890abcdef"
	roomToken, actorToken := strings.Repeat("R", 43), strings.Repeat("S", 43)
	root := Root{Epoch: epoch, Revision: 4, Sealed: bytes.Repeat([]byte{1}, 32)}
	state := &room{token: sha256.Sum256([]byte(roomToken)), root: root}
	state.presence.leases = map[string]lease{actor: {hash: sha256.Sum256([]byte(actorToken))}}
	c := NewCoordinator(strings.Repeat("P", 43))
	c.rooms[id] = state
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.Header.Set("Authorization", "Bearer "+roomToken)
	req.Header.Set("X-Agent-Epoch", epoch)
	req.Header.Set("X-Agent-Session", actorToken)
	key := actorRequest{actor, "stale"}
	input := actorRejection{Receipt: Receipt{ID: key.request, Epoch: epoch, Revision: 3,
		Digest: strings.Repeat("0", 64), Proposal: AssetID(root.Sealed)}, Outcome: make([]byte, 28)}
	check := func(status int, code string) receiptOutcome {
		t.Helper()
		result, actual, failure := c.recordActorRejection(req, id, key, input)
		if actual != status || failure != code {
			t.Fatalf("rejection HTTP %d %s; want %d %s", actual, failure, status, code)
		}
		return result
	}
	check(http.StatusConflict, "HEAD_MOVED")
	input.Revision, input.Proposal = 4, strings.Repeat("1", 64)
	check(http.StatusConflict, "HEAD_MOVED")
	if len(state.actorReceipts) != 0 || c.outcomeBytes != 0 {
		t.Fatal("failed head check consumed an outcome")
	}
	input.Proposal = AssetID(root.Sealed)
	first := check(http.StatusCreated, "")
	if !first.rejected || state.root.Revision != root.Revision || state.presence.sequence != 0 || !bytes.Equal(root.Sealed, state.root.Sealed) {
		t.Fatal("rejection advanced the scene or sent a scene event")
	}
	state.root.Revision++
	replayed := check(http.StatusOK, "")
	if !replayed.rejected || !sameBrowserCommit(first.Receipt, replayed.Receipt) || c.outcomeBytes != len(input.Outcome) {
		t.Fatal("replayed rejection did not preserve the first checked head")
	}
}
