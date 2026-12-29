package agentroom

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
)

const (
	maxBrowserTargets    = 8
	maxBrowserReceipts   = 64
	browserEvidenceTTL   = 15 * time.Minute
	browserCredentialTTL = 15 * time.Minute
	maxBrowserBody       = 4 << 10
	maxBrowserEnvelope   = 1024
)

type browserGrant struct {
	epoch            string
	token            [32]byte
	expires          time.Time
	read             bool
	attest           bool
	write            bool
	head             browserHeadProof
	observedRevision uint64
}

type browserState struct {
	grants   map[string]browserGrant
	receipts map[browserApplicationKey]storedBrowserEvidence
	writes   map[browserWriterRequest]receiptOutcome
}

type browserApplicationKey struct {
	target, request, writer, actor string
}

type browserWriterRequest struct {
	target, request string
}

type storedBrowserEvidence struct {
	evidence BrowserEvidence
	expires  time.Time
}

type browserGrantInput struct {
	Epoch      string `json:"epoch"`
	TTLSeconds int    `json:"ttl_seconds,omitempty"`
	Read       bool   `json:"read,omitempty"`
	Attest     bool   `json:"attest,omitempty"`
	Write      bool   `json:"write,omitempty"`
}

type browserCredential struct {
	Epoch     string    `json:"epoch"`
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

// BrowserSnapshot contains the current encrypted root and its commit metadata.
// The initial root has no commit receipt.
type BrowserSnapshot struct {
	Root   Root     `json:"root"`
	Commit *Receipt `json:"commit,omitempty"`
}

func browserRoute(r *http.Request) (id, target string, valid bool) {
	id, target = chi.URLParam(r, "room"), chi.URLParam(r, "target")
	return id, target, roomIDPattern.MatchString(id) && requestPattern.MatchString(target)
}

// ManageBrowser issues or rotates a scoped credential, or revokes the active
// credential. Only the provision operator may select a target identity.
func (c *Coordinator) ManageBrowser(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !authorize(r, c.provision) {
		fail(w, http.StatusUnauthorized, "ACCESS_DENIED")
		return
	}
	id, target, valid := browserRoute(r)
	var input browserGrantInput
	if !decodeBodyLimit(w, r, &input, maxBrowserBody) {
		return
	}
	if !valid || !roomIDPattern.MatchString(input.Epoch) {
		fail(w, http.StatusBadRequest, "INVALID_INPUT")
		return
	}
	if r.Method == http.MethodDelete {
		if input.TTLSeconds != 0 || input.Read || input.Attest || input.Write {
			fail(w, http.StatusBadRequest, "INVALID_INPUT")
			return
		}
		if !c.revokeBrowser(id, target, input.Epoch) {
			fail(w, http.StatusConflict, "UNSYNCED")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if input.TTLSeconds < 1 || input.TTLSeconds > int(browserCredentialTTL/time.Second) ||
		(!input.Read && !input.Attest) || (input.Write && !input.Read) {
		fail(w, http.StatusBadRequest, "INVALID_INPUT")
		return
	}
	token := base64.RawURLEncoding.EncodeToString(randBytes(32))
	grant := browserGrant{epoch: input.Epoch, token: sha256.Sum256([]byte(token)),
		read: input.Read, attest: input.Attest, write: input.Write}
	expires, status, code := c.issueBrowser(id, target, grant, time.Duration(input.TTLSeconds)*time.Second)
	if code != "" {
		fail(w, status, code)
		return
	}
	writeJSON(w, http.StatusCreated, browserCredential{input.Epoch, token, expires})
}

func (c *Coordinator) issueBrowser(id, target string, grant browserGrant, ttl time.Duration) (time.Time, int, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	room := c.rooms[id]
	if room == nil || room.root.Epoch != grant.epoch {
		return time.Time{}, http.StatusConflict, "UNSYNCED"
	}
	now := time.Now()
	grants := room.browsers.grants
	for name, prior := range grants {
		if !now.Before(prior.expires) {
			delete(grants, name)
		}
	}
	if _, exists := grants[target]; !exists && len(grants) >= maxBrowserTargets {
		return time.Time{}, http.StatusRequestEntityTooLarge, "LIMIT_EXCEEDED"
	}
	if grants == nil {
		grants = make(map[string]browserGrant)
		room.browsers.grants = grants
	}
	grant.expires = now.Add(ttl)
	grants[target] = grant
	return grant.expires, http.StatusCreated, ""
}

func (c *Coordinator) revokeBrowser(id, target, epoch string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	room := c.rooms[id]
	if room == nil || room.root.Epoch != epoch {
		return false
	}
	delete(room.browsers.grants, target)
	return true
}

// browserAllowed is called with the room state locked. It does not accept the
// room bearer or provision bearer in place of the issued target credential.
func browserAllowed(r *http.Request, room *room, target string, attest bool, now time.Time) bool {
	grant, ok := browserAuthorization(r, room, target, now)
	if attest {
		return ok && grant.attest
	}
	return ok && grant.read
}

func browserAuthorization(r *http.Request, room *room, target string, now time.Time) (browserGrant, bool) {
	if room == nil {
		return browserGrant{}, false
	}
	grant, ok := room.browsers.grants[target]
	return grant, ok && grant.epoch == room.root.Epoch && now.Before(grant.expires) && authorize(r, grant.token)
}

func (c *Coordinator) BrowserHead(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, target, valid := browserRoute(r)
	c.mu.Lock()
	room := c.rooms[id]
	allowed := valid && browserAllowed(r, room, target, false, time.Now())
	var snapshot BrowserSnapshot
	if allowed {
		snapshot.Root = room.root
		if head, present := room.receipts[room.headID]; present && room.headWriter == "" && room.headActor == "" && head.Revision == room.root.Revision {
			snapshot.Commit = &head.Receipt
		}
	}
	c.mu.Unlock()
	if !allowed {
		fail(w, http.StatusUnauthorized, "ACCESS_DENIED")
		return
	}
	writeJSON(w, http.StatusOK, snapshot)
}

func (c *Coordinator) BrowserApplication(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, target, valid := browserRoute(r)
	request := chi.URLParam(r, "request")
	if !valid || !requestPattern.MatchString(request) {
		fail(w, http.StatusBadRequest, "INVALID_INPUT")
		return
	}
	key := browserApplicationKey{target: target, request: request}
	if r.Method == http.MethodGet {
		c.readBrowserApplication(w, r, id, key)
		return
	}
	var evidence BrowserEvidence
	if !decodeBodyLimit(w, r, &evidence, maxBrowserBody) {
		return
	}
	result, status, code := c.recordBrowserApplication(r, id, key, evidence)
	if code != "" {
		fail(w, status, code)
		return
	}
	writeJSON(w, status, result)
}

func (c *Coordinator) readBrowserApplication(w http.ResponseWriter, r *http.Request, id string, key browserApplicationKey) {
	result, status, code := c.lookupBrowserApplication(r, id, key)
	if code != "" {
		fail(w, status, code)
		return
	}
	writeJSON(w, status, result)
}

func (c *Coordinator) lookupBrowserApplication(r *http.Request, id string, key browserApplicationKey) (BrowserEvidence, int, string) {
	c.mu.Lock()
	room := c.rooms[id]
	now := time.Now()
	allowed := room != nil && (authorize(r, room.token) || browserAllowed(r, room, key.target, true, now))
	if key.actor != "" {
		allowed = browserAllowed(r, room, key.target, true, now) || authorizeActor(r, room, key.actor)
	}
	if !allowed && key.writer != "" {
		grant, ok := browserAuthorization(r, room, key.writer, now)
		allowed = ok && grant.write
	}
	var evidence storedBrowserEvidence
	if allowed {
		evidence = room.browsers.receipts[key]
	}
	c.mu.Unlock()
	if !allowed {
		return BrowserEvidence{}, http.StatusUnauthorized, "ACCESS_DENIED"
	}
	if !now.Before(evidence.expires) {
		return BrowserEvidence{}, http.StatusNotFound, "UNCONFIRMED"
	}
	return evidence.evidence, http.StatusOK, ""
}

func (c *Coordinator) recordBrowserApplication(r *http.Request, id string, key browserApplicationKey, evidence BrowserEvidence) (BrowserEvidence, int, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	room := c.rooms[id]
	now := time.Now()
	if !browserAllowed(r, room, key.target, true, now) {
		return BrowserEvidence{}, http.StatusUnauthorized, "ACCESS_DENIED"
	}
	saved, committed := room.receipts[key.request]
	if key.actor != "" {
		saved, committed = room.actorReceipts[actorRequest{key.actor, key.request}]
	}
	if key.writer != "" {
		if key.writer == key.target || !browserAllowed(r, room, key.target, false, now) {
			return BrowserEvidence{}, http.StatusUnauthorized, "ACCESS_DENIED"
		}
		saved, committed = room.browsers.writes[browserWriterRequest{key.writer, key.request}]
	}
	if evidence.Commit.ID != key.request || !committed || saved.rejected || !sameBrowserCommit(evidence.Commit, saved.Receipt) {
		return BrowserEvidence{}, http.StatusConflict, "CONFLICT"
	}
	if len(evidence.Sealed) < 28 || len(evidence.Sealed) > maxBrowserEnvelope {
		return BrowserEvidence{}, http.StatusBadRequest, "INVALID_INPUT"
	}
	receipts := room.browsers.receipts
	for key, prior := range receipts {
		if !now.Before(prior.expires) {
			delete(receipts, key)
		}
	}
	if prior, exists := receipts[key]; exists {
		if bytes.Equal(prior.evidence.Sealed, evidence.Sealed) {
			return prior.evidence, http.StatusOK, ""
		}
		return BrowserEvidence{}, http.StatusConflict, "CONFLICT"
	}
	expires := room.headAt.Add(browserEvidenceTTL)
	if saved.Revision != room.root.Revision || room.headID != key.request || room.headWriter != key.writer ||
		room.headActor != key.actor || !now.Before(expires) {
		return BrowserEvidence{}, http.StatusConflict, "UNCONFIRMED"
	}
	if key.writer != "" && room.browsers.grants[key.target].observedRevision != saved.Revision {
		return BrowserEvidence{}, http.StatusConflict, "UNSYNCED"
	}
	if len(receipts) >= maxBrowserReceipts {
		return BrowserEvidence{}, http.StatusRequestEntityTooLarge, "LIMIT_EXCEEDED"
	}
	if receipts == nil {
		receipts = make(map[browserApplicationKey]storedBrowserEvidence)
		room.browsers.receipts = receipts
	}
	receipts[key] = storedBrowserEvidence{evidence, expires}
	return evidence, http.StatusCreated, ""
}
