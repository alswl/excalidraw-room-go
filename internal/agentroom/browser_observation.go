package agentroom

import (
	"fmt"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
)

// BrowserObservationSnapshot identifies the browser writer of the exact root.
type BrowserObservationSnapshot struct {
	Writer string  `json:"writer"`
	Root   Root    `json:"root"`
	Commit Receipt `json:"commit"`
}

// BrowserObservationEvidence binds one observer report to one browser writer.
type BrowserObservationEvidence struct {
	Writer   string `json:"writer"`
	Observer string `json:"observer"`
	BrowserEvidence
}

func (c *Coordinator) BrowserObservationHead(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, observer, valid := browserRoute(r)
	if !valid {
		fail(w, http.StatusBadRequest, "INVALID_INPUT")
		return
	}
	c.mu.Lock()
	room := c.rooms[id]
	grant, allowed := browserAuthorization(r, room, observer, time.Now())
	var snapshot BrowserObservationSnapshot
	if allowed {
		allowed = grant.read && grant.attest && observer != room.headWriter
		if allowed && room.headWriter != "" {
			if head := room.browsers.writes[browserWriterRequest{room.headWriter, room.headID}]; head.Revision == room.root.Revision {
				snapshot = BrowserObservationSnapshot{room.headWriter, room.root, head.Receipt}
				grant.observedRevision = head.Revision
				room.browsers.grants[observer] = grant
			}
		}
	}
	c.mu.Unlock()
	if !allowed {
		fail(w, http.StatusUnauthorized, "ACCESS_DENIED")
		return
	}
	if snapshot.Writer == "" {
		fail(w, http.StatusNotFound, "UNCONFIRMED")
		return
	}
	writeJSON(w, http.StatusOK, snapshot)
}

func (c *Coordinator) BrowserObservation(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, observer, valid := browserRoute(r)
	writer, request := chi.URLParam(r, "writer"), chi.URLParam(r, "request")
	if !valid || !requestPattern.MatchString(writer) || !requestPattern.MatchString(request) {
		fail(w, http.StatusBadRequest, "INVALID_INPUT")
		return
	}
	if observer == writer {
		fail(w, http.StatusUnauthorized, "ACCESS_DENIED")
		return
	}
	key := browserApplicationKey{target: observer, request: request, writer: writer}
	var evidence BrowserEvidence
	var status int
	var code string
	if r.Method == http.MethodGet {
		evidence, status, code = c.lookupBrowserApplication(r, id, key)
	} else {
		var input BrowserObservationEvidence
		if !decodeBodyLimit(w, r, &input, maxBrowserBody) {
			return
		}
		if input.Writer != writer || input.Observer != observer {
			fail(w, http.StatusConflict, "CONFLICT")
			return
		}
		evidence, status, code = c.recordBrowserApplication(r, id, key, input.BrowserEvidence)
	}
	if code != "" {
		fail(w, status, code)
		return
	}
	writeJSON(w, status, BrowserObservationEvidence{writer, observer, evidence})
}

func (i Invite) browserObservationContext(writer, observer string, commit Receipt) ([]byte, bool) {
	context, ok := i.browserContext(observer, commit)
	if !ok || !requestPattern.MatchString(writer) || writer == observer {
		return nil, false
	}
	return fmt.Appendf(context, "/browser-origin/%s", writer), true
}

// OpenBrowserObservationHead authenticates the exact snapshot from the
// observation endpoint. The observer still applies and checks its projection.
func (i Invite) OpenBrowserObservationHead(snapshot BrowserObservationSnapshot) (Document, error) {
	commit := snapshot.Commit
	if _, ok := i.browserContext(snapshot.Writer, commit); !ok ||
		commit.Epoch != snapshot.Root.Epoch || commit.Revision != snapshot.Root.Revision ||
		commit.Proposal != AssetID(snapshot.Root.Sealed) {
		return nil, &Failure{"UNCONFIRMED"}
	}
	plain, err := i.Open(snapshot.Root)
	if err != nil {
		return nil, err
	}
	return ReadDocument(plain)
}

// SealBrowserObservation is called by an independent observer after applying
// and checking that exact browser-authored snapshot and required assets.
func (i Invite) SealBrowserObservation(writer, observer string, commit Receipt, result BrowserResult) (BrowserObservationEvidence, error) {
	context, ok := i.browserObservationContext(writer, observer, commit)
	if !ok || !result.valid() {
		return BrowserObservationEvidence{}, &Failure{"INVALID_INPUT"}
	}
	evidence, err := i.sealBrowserResult(context, commit, result)
	if err != nil {
		return BrowserObservationEvidence{}, err
	}
	return BrowserObservationEvidence{writer, observer, evidence}, nil
}

// VerifyBrowserObservation uses a known browser commit and its named observer.
// Fetch the evidence from the coordinator, which enforces observer admission.
func (i Invite) VerifyBrowserObservation(writer, observer string, commit Receipt, evidence BrowserObservationEvidence, needsAssets bool) (BrowserResult, error) {
	context, ok := i.browserObservationContext(writer, observer, commit)
	if !ok || evidence.Writer != writer || evidence.Observer != observer ||
		!sameBrowserCommit(commit, evidence.Commit) || len(evidence.Sealed) > maxBrowserEnvelope {
		return BrowserResult{}, &Failure{"UNCONFIRMED"}
	}
	return i.verifyBrowserResult(context, evidence.Sealed, needsAssets)
}
