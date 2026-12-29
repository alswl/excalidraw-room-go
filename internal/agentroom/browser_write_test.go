package agentroom

import (
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestBrowserWriteProofExpiryAndQuota(t *testing.T) {
	const roomID = "12345678901234567890"
	const epoch = "01234567890123456789"
	const target = "display"
	coordinator := NewCoordinator(strings.Repeat("P", 43))
	root := Root{Epoch: epoch, Revision: 1, Sealed: make([]byte, 28)}
	state := &room{root: root, receipts: make(map[string]receiptOutcome)}
	coordinator.rooms[roomID] = state
	bearer := strings.Repeat("B", 43)
	grant := browserGrant{epoch: epoch, token: sha256.Sum256([]byte(bearer)), read: true, write: true}
	if _, status, _ := coordinator.issueBrowser(roomID, target, grant, time.Minute); status != http.StatusCreated {
		t.Fatalf("issue writer: HTTP %d", status)
	}
	req := httptest.NewRequest(http.MethodPut, "/", nil)
	req.Header.Set("Authorization", "Bearer "+bearer)
	snapshot, ok := coordinator.readBrowserWriteHead(req, roomID, target)
	if !ok {
		t.Fatal("writer could not read the head")
	}
	candidate := BrowserWriteCandidate{
		Ticket: snapshot.Ticket, BaseRevision: root.Revision, BaseProposal: AssetID(root.Sealed),
		Commit: Commit{ID: "edit", Digest: strings.Repeat("0", 64),
			Root: Root{Epoch: epoch, Revision: 2, Sealed: make([]byte, 28)}, Outcome: make([]byte, 28)},
	}
	active := state.browsers.grants[target]
	active.head.expires = time.Now().Add(-time.Second)
	state.browsers.grants[target] = active
	if _, status, code := coordinator.recordBrowserWrite(req, roomID, target, candidate); status != http.StatusConflict || code != "SESSION_EXPIRED" {
		t.Fatalf("expired proof: HTTP %d %s", status, code)
	}
	refreshed, ok := coordinator.readBrowserWriteHead(req, roomID, target)
	if !ok || refreshed.Ticket == snapshot.Ticket {
		t.Fatal("expired proof was not refreshed")
	}
	candidate.Ticket = refreshed.Ticket
	state.browsers.writes = make(map[browserApplicationKey]receiptOutcome)
	for index := range maxBrowserWrites {
		state.browsers.writes[browserApplicationKey{"other", strconv.Itoa(index)}] = receiptOutcome{}
	}
	if _, status, code := coordinator.recordBrowserWrite(req, roomID, target, candidate); status != http.StatusRequestEntityTooLarge || code != "LIMIT_EXCEEDED" {
		t.Fatalf("receipt quota: HTTP %d %s", status, code)
	}
	if state.root.Revision != 1 {
		t.Fatal("rejected browser write changed the head")
	}
	agentChange := candidate.Commit
	agentChange.ID = "agent"
	if _, status, code := coordinator.record(state, agentChange); status != http.StatusCreated {
		t.Fatalf("browser write quota consumed the Agent receipt slots: HTTP %d %s", status, code)
	}
}
