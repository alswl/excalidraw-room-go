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

func TestBrowserAdmissionRetention(t *testing.T) {
	coordinator := NewCoordinator(strings.Repeat("P", 43))
	const id = "12345678901234567890"
	const epoch = "01234567890123456789"
	active := &room{root: Root{Epoch: epoch, Revision: 2}, headID: "edit", headAt: time.Now()}
	coordinator.rooms[id] = active
	bearer := strings.Repeat("B", 43)
	grant := browserGrant{epoch: epoch, token: sha256.Sum256([]byte(bearer)), attest: true}
	req := httptest.NewRequest(http.MethodPut, "/", nil)
	req.Header.Set("Authorization", "Bearer "+bearer)

	for index := range maxBrowserTargets {
		if _, status, _ := coordinator.issueBrowser(id, "target-"+strconv.Itoa(index), grant, time.Minute); status != http.StatusCreated {
			t.Fatalf("issuing target %d: HTTP %d", index, status)
		}
	}
	if _, status, _ := coordinator.issueBrowser(id, "extra", grant, time.Minute); status != http.StatusRequestEntityTooLarge {
		t.Fatalf("target quota: HTTP %d", status)
	}
	expired := active.browsers.grants["target-0"]
	expired.expires = time.Now().Add(-time.Second)
	active.browsers.grants["target-0"] = expired
	key := browserApplicationKey{target: "target-0", request: "edit"}
	if _, status, code := coordinator.recordBrowserApplication(req, id, key, BrowserEvidence{}); status != http.StatusUnauthorized || code != "ACCESS_DENIED" {
		t.Fatalf("expired bearer: HTTP %d %s", status, code)
	}
	if _, status, _ := coordinator.issueBrowser(id, "extra", grant, time.Minute); status != http.StatusCreated {
		t.Fatalf("expired grant did not free its target slot: HTTP %d", status)
	}

	key.target = "extra"
	receipt := Receipt{ID: "edit", Epoch: epoch, Revision: 2}
	evidence := BrowserEvidence{Commit: receipt, Sealed: make([]byte, 28)}
	active.receipts = map[string]receiptOutcome{"edit": {Receipt: receipt}}
	active.browsers.receipts = make(map[browserApplicationKey]storedBrowserEvidence)
	for index := range maxBrowserReceipts {
		prior := browserApplicationKey{target: "prior", request: strconv.Itoa(index)}
		active.browsers.receipts[prior] = storedBrowserEvidence{expires: time.Now().Add(time.Minute)}
	}
	if _, status, _ := coordinator.recordBrowserApplication(req, id, key, evidence); status != http.StatusRequestEntityTooLarge {
		t.Fatalf("evidence quota: HTTP %d", status)
	}
	prior := browserApplicationKey{target: "prior", request: "0"}
	active.browsers.receipts[prior] = storedBrowserEvidence{expires: time.Now().Add(-time.Second)}
	if _, status, _ := coordinator.recordBrowserApplication(req, id, key, evidence); status != http.StatusCreated {
		t.Fatalf("expired evidence did not free its slot: HTTP %d", status)
	}
	active.headAt = time.Now().Add(-browserEvidenceTTL - time.Second)
	active.browsers.receipts[key] = storedBrowserEvidence{evidence, active.headAt.Add(browserEvidenceTTL)}
	if _, status, code := coordinator.recordBrowserApplication(req, id, key, evidence); status != http.StatusConflict || code != "UNCONFIRMED" {
		t.Fatalf("expired evidence was restored by replay: HTTP %d %s", status, code)
	}
}
