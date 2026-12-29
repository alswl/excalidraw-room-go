package agentroom

import (
	"bytes"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
)

const (
	browserHeadProofTTL = time.Minute
	maxBrowserWrites    = 64
)

type browserHeadProof struct {
	revision uint64
	ticket   string
	expires  time.Time
}

type BrowserWriteSnapshot struct {
	Root      Root      `json:"root"`
	Ticket    string    `json:"ticket"`
	ExpiresAt time.Time `json:"expires_at"`
}

type BrowserWriteCandidate struct {
	Ticket       string `json:"ticket"`
	BaseRevision uint64 `json:"base_revision"`
	BaseProposal string `json:"base_proposal"`
	Commit       Commit `json:"commit"`
}

type BrowserWriteReceipt struct {
	Target  string  `json:"target"`
	Receipt Receipt `json:"receipt"`
	Outcome []byte  `json:"outcome"`
}

func (c *Coordinator) BrowserWriteHead(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, target, valid := browserRoute(r)
	if !valid {
		fail(w, http.StatusBadRequest, "INVALID_INPUT")
		return
	}
	snapshot, allowed := c.readBrowserWriteHead(r, id, target)
	if !allowed {
		fail(w, http.StatusUnauthorized, "ACCESS_DENIED")
		return
	}
	writeJSON(w, http.StatusOK, snapshot)
}

func (c *Coordinator) readBrowserWriteHead(r *http.Request, id, target string) (BrowserWriteSnapshot, bool) {
	ticket := base64.RawURLEncoding.EncodeToString(randBytes(32))
	c.mu.Lock()
	defer c.mu.Unlock()
	room := c.rooms[id]
	now := time.Now()
	grant, allowed := browserAuthorization(r, room, target, now)
	if !allowed || !grant.write {
		return BrowserWriteSnapshot{}, false
	}
	if grant.head.revision != room.root.Revision || !now.Before(grant.head.expires) {
		until := now.Add(browserHeadProofTTL)
		if grant.expires.Before(until) {
			until = grant.expires
		}
		grant.head = browserHeadProof{room.root.Revision, ticket, until}
		room.browsers.grants[target] = grant
	}
	return BrowserWriteSnapshot{room.root, grant.head.ticket, grant.head.expires}, true
}

func (c *Coordinator) BrowserWrite(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, target, valid := browserRoute(r)
	if !valid {
		fail(w, http.StatusBadRequest, "INVALID_INPUT")
		return
	}
	var candidate BrowserWriteCandidate
	if !decodeBody(w, r, &candidate) {
		return
	}
	result, status, code := c.recordBrowserWrite(r, id, target, candidate)
	if code != "" {
		fail(w, status, code)
		return
	}
	writeJSON(w, status, BrowserWriteReceipt{target, result.Receipt, result.Outcome})
}

func (c *Coordinator) recordBrowserWrite(r *http.Request, id, target string, candidate BrowserWriteCandidate) (receiptOutcome, int, string) {
	change := candidate.Commit
	c.mu.Lock()
	defer c.mu.Unlock()
	room := c.rooms[id]
	now := time.Now()
	grant, allowed := browserAuthorization(r, room, target, now)
	if !allowed || !grant.write {
		return receiptOutcome{}, http.StatusUnauthorized, "ACCESS_DENIED"
	}
	if change.Epoch != room.root.Epoch {
		return receiptOutcome{}, http.StatusConflict, "UNSYNCED"
	}
	baseHash, err := hex.DecodeString(candidate.BaseProposal)
	if !change.valid() || len(change.Outcome) < 28 || !tokenPattern.MatchString(candidate.Ticket) ||
		candidate.BaseRevision == 0 || change.Revision <= candidate.BaseRevision ||
		change.Revision != candidate.BaseRevision+1 || err != nil || len(baseHash) != 32 {
		return receiptOutcome{}, http.StatusBadRequest, "INVALID_INPUT"
	}
	key := browserWriterRequest{target, change.ID}
	if prior, exists := room.browsers.writes[key]; exists {
		if prior.Digest != change.Digest || prior.Revision != change.Revision || prior.Proposal != change.proposal() ||
			prior.baseProposal != candidate.BaseProposal || !bytes.Equal(prior.Outcome, change.Outcome) {
			return receiptOutcome{}, http.StatusConflict, "REQUEST_ID_REUSED"
		}
		return prior, http.StatusOK, ""
	}
	if candidate.BaseRevision != room.root.Revision {
		return receiptOutcome{}, http.StatusConflict, "HEAD_MOVED"
	}
	if grant.head.revision != candidate.BaseRevision ||
		subtle.ConstantTimeCompare([]byte(grant.head.ticket), []byte(candidate.Ticket)) != 1 ||
		candidate.BaseProposal != AssetID(room.root.Sealed) {
		return receiptOutcome{}, http.StatusConflict, "UNSYNCED"
	}
	if !now.Before(grant.head.expires) {
		return receiptOutcome{}, http.StatusConflict, "SESSION_EXPIRED"
	}
	return c.advanceRoom(room, change, commitOwner{browser: target, baseProposal: candidate.BaseProposal})
}

func (c *Coordinator) BrowserWriteStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, target, valid := browserRoute(r)
	request := chi.URLParam(r, "request")
	if !valid || !requestPattern.MatchString(request) {
		fail(w, http.StatusBadRequest, "INVALID_INPUT")
		return
	}
	c.mu.Lock()
	room := c.rooms[id]
	grant, allowed := browserAuthorization(r, room, target, time.Now())
	var result receiptOutcome
	var found bool
	if allowed && grant.write {
		result, found = room.browsers.writes[browserWriterRequest{target, request}]
	}
	c.mu.Unlock()
	if !allowed || !grant.write {
		fail(w, http.StatusUnauthorized, "ACCESS_DENIED")
		return
	}
	if !found {
		fail(w, http.StatusNotFound, "UNCONFIRMED")
		return
	}
	writeJSON(w, http.StatusOK, BrowserWriteReceipt{target, result.Receipt, result.Outcome})
}
