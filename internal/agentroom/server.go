package agentroom

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	maxRooms        = 32
	maxReceipts     = 256
	maxOutcomeBytes = maxRooms * MaxBody
)

type room struct {
	token         [32]byte
	root          Root
	receipts      map[string]receiptOutcome
	actorReceipts map[actorRequest]receiptOutcome
	presence      presence
	headID        string
	headWriter    string
	headActor     string
	headAt        time.Time
	browsers      browserState
}

type Coordinator struct {
	provision    [32]byte
	mu           sync.Mutex
	rooms        map[string]*room
	legacyUses   map[string]int
	outcomeBytes int
}

func NewCoordinator(token string) *Coordinator {
	return &Coordinator{
		provision:  sha256.Sum256([]byte(token)),
		rooms:      make(map[string]*room),
		legacyUses: make(map[string]int),
	}
}

// BeginLegacyUse admits a membership or in-flight relay event for a room ID
// that a strict room could claim. Each admission must be ended after use.
// A nil coordinator is the default, legacy-only server.
func (c *Coordinator) BeginLegacyUse(id string) bool {
	if c == nil || !roomIDPattern.MatchString(id) {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, strict := c.rooms[id]; strict {
		return false
	}
	c.legacyUses[id]++
	return true
}

func (c *Coordinator) EndLegacyUse(id string) {
	if c == nil || !roomIDPattern.MatchString(id) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.legacyUses[id] <= 1 {
		delete(c.legacyUses, id)
	} else {
		c.legacyUses[id]--
	}
}

func authorize(r *http.Request, expected [32]byte) bool {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !tokenPattern.MatchString(token) {
		return false
	}
	got := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(got[:], expected[:]) == 1
}

func fail(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, Failure{code})
}

func decodeBody(w http.ResponseWriter, r *http.Request, value any) bool {
	return decodeBodyLimit(w, r, value, MaxBody)
}

func decodeBodyLimit(w http.ResponseWriter, r *http.Request, value any, limit int64) bool {
	body := http.MaxBytesReader(w, r.Body, limit)
	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()
	err := decoder.Decode(value)
	if err == nil {
		// Inspect the bounded remainder before classifying a second value.
		// An extra value can itself precede a tail that exceeds the limit.
		var tail []byte
		tail, err = io.ReadAll(io.MultiReader(decoder.Buffered(), body))
		if err == nil && len(bytes.Trim(tail, " \r\n\t")) == 0 {
			return true
		}
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) || r.ContentLength > limit {
		fail(w, http.StatusRequestEntityTooLarge, "LIMIT_EXCEEDED")
	} else {
		fail(w, http.StatusBadRequest, "INVALID_INPUT")
	}
	return false
}

func (c *Coordinator) Create(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !authorize(r, c.provision) {
		fail(w, http.StatusUnauthorized, "ACCESS_DENIED")
		return
	}
	var newRoom Create
	if !decodeBody(w, r, &newRoom) {
		return
	}
	if !roomIDPattern.MatchString(newRoom.Room) || !roomIDPattern.MatchString(newRoom.Epoch) ||
		!tokenPattern.MatchString(newRoom.Token) || newRoom.Revision != 1 || len(newRoom.Sealed) < 28 {
		fail(w, http.StatusBadRequest, "INVALID_INPUT")
		return
	}
	c.mu.Lock()
	_, exists := c.rooms[newRoom.Room]
	occupied := exists || c.legacyUses[newRoom.Room] > 0
	full := len(c.rooms) >= maxRooms
	if !occupied && !full {
		c.rooms[newRoom.Room] = &room{
			token: sha256.Sum256([]byte(newRoom.Token)), root: newRoom.Root,
			receipts: make(map[string]receiptOutcome),
		}
	}
	c.mu.Unlock()
	switch {
	case occupied:
		fail(w, http.StatusConflict, "CONFLICT")
	case full:
		fail(w, http.StatusRequestEntityTooLarge, "LIMIT_EXCEEDED")
	default:
		writeJSON(w, http.StatusCreated, struct {
			Epoch string `json:"epoch"`
		}{newRoom.Epoch})
	}
}

// The mutex guards authorization lookup, root replacement and outcome recording.
// Response writes happen after unlocking so slow clients cannot stall the room.
func (c *Coordinator) Room(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	prefix := Path + "/"
	path, ok := strings.CutPrefix(r.URL.Path, prefix)
	if !ok {
		fail(w, http.StatusNotFound, "UNSYNCED")
		return
	}
	id, receiptPath, receipt := strings.Cut(path, "/requests/")
	c.mu.Lock()
	room := c.rooms[id]
	allowed := room != nil && authorize(r, room.token)
	c.mu.Unlock()
	if !allowed {
		fail(w, http.StatusUnauthorized, "ACCESS_DENIED")
		return
	}
	switch {
	case r.Method == http.MethodGet && receipt && requestPattern.MatchString(receiptPath):
		c.mu.Lock()
		result, exists := room.receipts[receiptPath]
		c.mu.Unlock()
		if !exists {
			fail(w, http.StatusNotFound, "UNCONFIRMED")
			return
		}
		writeReceipt(w, r, http.StatusOK, result)
	case r.Method == http.MethodGet && !receipt:
		c.mu.Lock()
		root := room.root
		c.mu.Unlock()
		writeJSON(w, http.StatusOK, root)
	case r.Method == http.MethodPut && !receipt:
		c.commit(w, r, room)
	default:
		fail(w, http.StatusNotFound, "INVALID_INPUT")
	}
}

func (c *Coordinator) commit(w http.ResponseWriter, r *http.Request, room *room) {
	var change Commit
	if !decodeBody(w, r, &change) {
		return
	}
	if !change.valid() {
		fail(w, http.StatusBadRequest, "INVALID_INPUT")
		return
	}
	result, status, code := c.record(room, change)
	if code != "" {
		fail(w, status, code)
		return
	}
	writeReceipt(w, r, status, result)
}

func (c Commit) valid() bool {
	digest, err := hex.DecodeString(c.Digest)
	return err == nil && len(digest) == 32 && requestPattern.MatchString(c.ID) && len(c.Sealed) >= 28 &&
		(len(c.Outcome) == 0 || len(c.Outcome) >= 28)
}

func writeReceipt(w http.ResponseWriter, r *http.Request, status int, result receiptOutcome) {
	w.Header().Set(proposalHeader, result.Proposal)
	// Older clients use a strict decoder and receive the original receipt JSON.
	result.Proposal = ""
	if r.Header.Get(outcomeHeader) != "1" {
		result.Outcome = nil
	}
	writeJSON(w, status, result)
}

func (c *Coordinator) record(room *room, change Commit) (receiptOutcome, int, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if change.Epoch != room.root.Epoch {
		return receiptOutcome{}, http.StatusConflict, "UNSYNCED"
	}
	if prior, exists := room.receipts[change.ID]; exists {
		if prior.Digest != change.Digest {
			return receiptOutcome{}, http.StatusConflict, "REQUEST_ID_REUSED"
		}
		return prior, http.StatusOK, ""
	}
	return c.advanceRoom(room, change, commitOwner{})
}

type commitOwner struct {
	browser, actor, baseProposal string
}

// advanceRoom is the shared CAS for both strict write profiles. The caller
// holds c.mu and has already checked epoch, admission and request replay.
func (c *Coordinator) advanceRoom(room *room, change Commit, owner commitOwner) (receiptOutcome, int, string) {
	if change.Revision != room.root.Revision+1 {
		return receiptOutcome{}, http.StatusConflict, "HEAD_MOVED"
	}
	full := len(room.receipts) >= maxReceipts
	if owner.browser != "" {
		full = len(room.browsers.writes) >= maxBrowserWrites
	}
	if owner.actor != "" {
		full = len(room.actorReceipts) >= maxReceipts
	}
	if full || len(change.Outcome) > maxOutcomeBytes-c.outcomeBytes {
		return receiptOutcome{}, http.StatusRequestEntityTooLarge, "LIMIT_EXCEEDED"
	}
	result := receiptOutcome{
		Receipt: Receipt{ID: change.ID, Digest: change.Digest, Epoch: change.Epoch,
			Revision: change.Revision, Proposal: change.proposal()},
		Outcome: change.Outcome, baseProposal: owner.baseProposal,
	}
	room.root = change.Root
	room.headID, room.headWriter, room.headActor, room.headAt = change.ID, owner.browser, owner.actor, time.Now()
	switch {
	case owner.actor != "":
		if room.actorReceipts == nil {
			room.actorReceipts = make(map[actorRequest]receiptOutcome)
		}
		room.actorReceipts[actorRequest{owner.actor, change.ID}] = result
	case owner.browser != "":
		if room.browsers.writes == nil {
			room.browsers.writes = make(map[browserWriterRequest]receiptOutcome)
		}
		room.browsers.writes[browserWriterRequest{owner.browser, change.ID}] = result
	default:
		room.receipts[change.ID] = result
	}
	c.outcomeBytes += len(change.Outcome)
	room.presence.emit("scene", "", change.Revision)
	return result, http.StatusCreated, ""
}
