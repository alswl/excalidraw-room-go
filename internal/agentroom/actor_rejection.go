package agentroom

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
)

const decisionHeader = "X-Agent-Request-Decision"

type actorRejection struct {
	Receipt
	Outcome []byte `json:"outcome"`
}

// RecordedConflict is the authenticated decision for a rejected actor request.
type RecordedConflict struct {
	Conflict
	Revision uint64
	Digest   string
}

func (e *RecordedConflict) Unwrap() error { return e.Conflict }

func (c *Coordinator) ActorRejection(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, actor := chi.URLParam(r, "room"), chi.URLParam(r, "actor")
	var report actorRejection
	if !decodeBody(w, r, &report) {
		return
	}
	if !roomIDPattern.MatchString(id) || !roomIDPattern.MatchString(actor) ||
		!requestPattern.MatchString(report.ID) || !hashString(report.Digest) ||
		!hashString(report.Proposal) || report.Revision == 0 || len(report.Outcome) < 28 {
		fail(w, http.StatusBadRequest, "INVALID_INPUT")
		return
	}
	result, status, code := c.recordActorRejection(r, id, actorRequest{actor, report.ID}, report)
	if code != "" {
		fail(w, status, code)
		return
	}
	writeReceipt(w, r, status, result)
}

func hashString(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == 32
}

func (c *Coordinator) recordActorRejection(r *http.Request, id string, key actorRequest, report actorRejection) (receiptOutcome, int, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	room := c.rooms[id]
	if !authorizeActor(r, room, key.actor) {
		return receiptOutcome{}, http.StatusUnauthorized, "ACCESS_DENIED"
	}
	if report.Epoch != room.root.Epoch || r.Header.Get("X-Agent-Epoch") != room.root.Epoch {
		return receiptOutcome{}, http.StatusConflict, "UNSYNCED"
	}
	if prior, exists := room.actorReceipts[key]; exists {
		if prior.Digest != report.Digest {
			return receiptOutcome{}, http.StatusConflict, "REQUEST_ID_REUSED"
		}
		return prior, http.StatusOK, ""
	}
	if report.Revision != room.root.Revision || report.Proposal != AssetID(room.root.Sealed) {
		return receiptOutcome{}, http.StatusConflict, "HEAD_MOVED"
	}
	if len(room.actorReceipts) >= maxReceipts || len(report.Outcome) > maxOutcomeBytes-c.outcomeBytes {
		return receiptOutcome{}, http.StatusRequestEntityTooLarge, "LIMIT_EXCEEDED"
	}
	result := receiptOutcome{Receipt: report.Receipt, Outcome: report.Outcome, rejected: true}
	room.putActorOutcome(key, result)
	c.outcomeBytes += len(report.Outcome)
	return result, http.StatusCreated, ""
}

func (room *room) putActorOutcome(key actorRequest, result receiptOutcome) {
	if room.actorReceipts == nil {
		room.actorReceipts = make(map[actorRequest]receiptOutcome)
	}
	room.actorReceipts[key] = result
}

func (c *Client) rejectionContext(i Invite, r Receipt) []byte {
	return append(i.scopedOutcomeContext(c.outcomeScope(), r), "/rejected"...)
}

func (c *Client) openActorRejection(i Invite, r receiptOutcome) error {
	aead, err := i.aead()
	if err != nil {
		return err
	}
	data, err := aead.Open(nil, nil, r.Outcome, c.rejectionContext(i, r.Receipt))
	var conflict Conflict
	if err != nil || Decode(bytes.NewReader(data), &conflict) != nil || conflict.ID == "" {
		return &Failure{"UNCONFIRMED"}
	}
	return &RecordedConflict{conflict, r.Revision, r.Digest}
}

func (c *Client) recordConflict(i Invite, id, digest string, root Root, conflict Conflict) (Receipt, Change, bool, error) {
	r := Receipt{ID: id, Digest: digest, Epoch: root.Epoch, Revision: root.Revision, Proposal: AssetID(root.Sealed)}
	aead, err := i.aead()
	if err != nil {
		return Receipt{}, Change{}, false, err
	}
	plain, err := json.Marshal(conflict)
	if err != nil {
		return Receipt{}, Change{}, false, err
	}
	input := actorRejection{r, aead.Seal(nil, nil, plain, c.rejectionContext(i, r))}
	var response receiptOutcome
	var meta responseMeta
	headers := c.actorHeaders(i, map[string]string{outcomeHeader: "1"})
	err = c.callWith(http.MethodPost, c.requestPath(i)+"/rejections", i.Token, input, &response, headers, &meta)
	if err != nil {
		return Receipt{}, Change{}, false, err
	}
	if !acceptOutcome(&response, i, id, meta) || response.Digest != digest ||
		(meta.status == http.StatusCreated && (!response.rejected || response.Revision != r.Revision ||
			response.Proposal != r.Proposal || !bytes.Equal(response.Outcome, input.Outcome))) {
		return Receipt{}, Change{}, false, &Failure{"UNCONFIRMED"}
	}
	return c.resolveOutcome(i, response, meta.status == http.StatusOK)
}
