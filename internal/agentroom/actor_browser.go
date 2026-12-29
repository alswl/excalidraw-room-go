package agentroom

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
)

type ActorBrowserSnapshot struct {
	Actor string `json:"actor"`
	BrowserSnapshot
}

func (c *Coordinator) ActorBrowserHead(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, target, valid := browserRoute(r)
	c.mu.Lock()
	room := c.rooms[id]
	allowed := valid && browserAllowed(r, room, target, false, time.Now())
	var snapshot ActorBrowserSnapshot
	if allowed && room.headActor != "" {
		if head, ok := room.actorReceipts[actorRequest{room.headActor, room.headID}]; ok {
			snapshot = ActorBrowserSnapshot{room.headActor, BrowserSnapshot{room.root, &head.Receipt}}
		}
	}
	c.mu.Unlock()
	if !allowed {
		fail(w, http.StatusUnauthorized, "ACCESS_DENIED")
		return
	}
	if snapshot.Actor == "" {
		fail(w, http.StatusNotFound, "UNCONFIRMED")
		return
	}
	writeJSON(w, http.StatusOK, snapshot)
}

func (c *Coordinator) ActorBrowserApplication(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, target, valid := browserRoute(r)
	actor, request := chi.URLParam(r, "actor"), chi.URLParam(r, "request")
	if !valid || !roomIDPattern.MatchString(actor) || !requestPattern.MatchString(request) {
		fail(w, http.StatusBadRequest, "INVALID_INPUT")
		return
	}
	key := browserApplicationKey{target: target, request: request, actor: actor}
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

func (i Invite) actorBrowserContext(actor, target string, commit Receipt) ([]byte, bool) {
	context, ok := i.browserContext(target, commit)
	if !ok || !roomIDPattern.MatchString(actor) {
		return nil, false
	}
	return append(context, "/agent-actor/"+actor...), true
}

func (i Invite) SealActorBrowserApplication(actor, target string, commit Receipt, result BrowserResult) (BrowserEvidence, error) {
	context, ok := i.actorBrowserContext(actor, target, commit)
	if !ok || !result.valid() {
		return BrowserEvidence{}, &Failure{"INVALID_INPUT"}
	}
	return i.sealBrowserResult(context, commit, result)
}
