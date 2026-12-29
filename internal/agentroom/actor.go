package agentroom

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"

	"github.com/go-chi/chi/v5"
)

type actorRequest struct {
	actor, request string
}

func (c *Coordinator) ActorRequest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	roomID, actor := chi.URLParam(r, "room"), chi.URLParam(r, "actor")
	requestID := chi.URLParam(r, "request")
	var candidate Commit
	if r.Method == http.MethodPut {
		if !decodeBody(w, r, &candidate) {
			return
		}
		if !candidate.valid() || len(candidate.Outcome) < 28 {
			fail(w, http.StatusBadRequest, "INVALID_INPUT")
			return
		}
		requestID = candidate.ID
	}
	if !roomIDPattern.MatchString(roomID) || !roomIDPattern.MatchString(actor) || !requestPattern.MatchString(requestID) {
		fail(w, http.StatusBadRequest, "INVALID_INPUT")
		return
	}
	result, status, code := c.actorRequest(r, roomID, actorRequest{actor, requestID}, candidate)
	if code != "" {
		fail(w, status, code)
		return
	}
	writeReceipt(w, r, status, result)
}

func (c *Coordinator) actorRequest(r *http.Request, id string, key actorRequest, input Commit) (receiptOutcome, int, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	room := c.rooms[id]
	if !authorizeActor(r, room, key.actor) {
		return receiptOutcome{}, http.StatusUnauthorized, "ACCESS_DENIED"
	}
	if r.Header.Get("X-Agent-Epoch") != room.root.Epoch || (r.Method == http.MethodPut && input.Epoch != room.root.Epoch) {
		return receiptOutcome{}, http.StatusConflict, "UNSYNCED"
	}
	if prior, exists := room.actorReceipts[key]; exists {
		if r.Method == http.MethodPut && prior.Digest != input.Digest {
			return receiptOutcome{}, http.StatusConflict, "REQUEST_ID_REUSED"
		}
		return prior, http.StatusOK, ""
	}
	if r.Method == http.MethodGet {
		return receiptOutcome{}, http.StatusNotFound, "UNCONFIRMED"
	}
	return c.advanceRoom(room, input, commitOwner{actor: key.actor})
}

// Actor identity is retained across presence lease expiry. An explicitly
// left session cannot write or recover through the scoped endpoint.
func authorizeActor(r *http.Request, room *room, actor string) bool {
	if room == nil || !authorize(r, room.token) {
		return false
	}
	token := r.Header.Get("X-Agent-Session")
	member, exists := room.presence.leases[actor]
	if !exists || member.left || !tokenPattern.MatchString(token) {
		return false
	}
	hash := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(hash[:], member.hash[:]) == 1
}
