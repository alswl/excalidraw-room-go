package agentroom

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	leaseDuration    = 15 * time.Second
	maxMemberRecords = 256
	maxEvents        = 128
)

type Session struct {
	Room   string `json:"room"`
	Epoch  string `json:"epoch"`
	Origin string `json:"origin"`
	ID     string `json:"id"`
	Token  string `json:"token"`
}

type Event struct {
	Sequence uint64 `json:"sequence"`
	Kind     string `json:"kind"`
	Member   string `json:"member,omitempty"`
	Revision uint64 `json:"revision"`
}

type Presence struct {
	Sequence uint64   `json:"sequence"`
	Revision uint64   `json:"revision"`
	Members  []string `json:"members"`
	Events   []Event  `json:"events,omitempty"`
	Gap      bool     `json:"gap,omitempty"`
}

type lease struct {
	hash  [32]byte
	until time.Time
	left  bool
}

type presence struct {
	sequence uint64
	events   []Event
	leases   map[string]lease
}

func (p *presence) emit(kind, member string, revision uint64) {
	p.sequence++
	if len(p.events) == maxEvents {
		copy(p.events, p.events[1:])
		p.events = p.events[:maxEvents-1]
	}
	p.events = append(p.events, Event{p.sequence, kind, member, revision})
}

func (p *presence) expire(now time.Time, revision uint64) {
	expired := make([]string, 0)
	for id, member := range p.leases {
		if !member.until.IsZero() && !now.Before(member.until) {
			expired = append(expired, id)
		}
	}
	slices.Sort(expired)
	for _, id := range expired {
		member := p.leases[id]
		member.until = time.Time{}
		p.leases[id] = member
		p.emit("expired", id, revision)
	}
}

func (p *presence) snapshot(after uint64, watch bool, revision uint64) Presence {
	result := Presence{Sequence: p.sequence, Revision: revision, Members: []string{}}
	for id, member := range p.leases {
		if !member.until.IsZero() {
			result.Members = append(result.Members, id)
		}
	}
	slices.Sort(result.Members)
	if watch {
		switch {
		case after > p.sequence || (len(p.events) != 0 && after < p.events[0].Sequence-1):
			result.Gap = true
		default:
			for _, event := range p.events {
				if event.Sequence > after {
					result.Events = append(result.Events, event)
				}
			}
		}
	}
	return result
}

func (c *Coordinator) Presence(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	path, _ := strings.CutPrefix(r.URL.Path, Path+"/")
	roomID, memberPath, _ := strings.Cut(path, "/members")
	id, watch := strings.CutSuffix(strings.TrimPrefix(memberPath, "/"), "/events")
	token := r.Header.Get("X-Agent-Session")
	var after uint64
	if id != "" && (!roomIDPattern.MatchString(id) || !tokenPattern.MatchString(token)) {
		fail(w, http.StatusBadRequest, "INVALID_INPUT")
		return
	}
	if watch {
		cursor, err := strconv.ParseUint(r.URL.Query().Get("after"), 10, 64)
		if err != nil {
			fail(w, http.StatusBadRequest, "INVALID_INPUT")
			return
		}
		after = cursor
	}
	result, status, code := c.updatePresence(r, roomID, id, token, watch, after)
	if code != "" {
		fail(w, status, code)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (c *Coordinator) updatePresence(r *http.Request, roomID, id, token string, watch bool, after uint64) (Presence, int, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	room := c.rooms[roomID]
	if room == nil || !authorize(r, room.token) {
		return Presence{}, http.StatusUnauthorized, "ACCESS_DENIED"
	}
	if r.Header.Get("X-Agent-Epoch") != room.root.Epoch {
		return Presence{}, http.StatusConflict, "UNSYNCED"
	}
	p := &room.presence
	now := time.Now()
	p.expire(now, room.root.Revision)
	if id != "" {
		member, exists := p.leases[id]
		hash := sha256.Sum256([]byte(token))
		switch {
		case exists && subtle.ConstantTimeCompare(hash[:], member.hash[:]) != 1:
			return Presence{}, http.StatusUnauthorized, "ACCESS_DENIED"
		case exists && member.left && r.Method == http.MethodDelete:
			return p.snapshot(0, false, room.root.Revision), http.StatusOK, ""
		case exists && member.left:
			return Presence{}, http.StatusConflict, "SESSION_LEFT"
		}
		switch r.Method {
		case http.MethodPost:
			if !exists && len(p.leases) >= maxMemberRecords {
				return Presence{}, http.StatusRequestEntityTooLarge, "LIMIT_EXCEEDED"
			}
			if p.leases == nil {
				p.leases = make(map[string]lease)
			}
			if member.until.IsZero() {
				p.emit("joined", id, room.root.Revision)
			}
			p.leases[id] = lease{hash: hash, until: now.Add(leaseDuration)}
		case http.MethodDelete:
			if !exists {
				return Presence{}, http.StatusConflict, "SESSION_EXPIRED"
			}
			if !member.until.IsZero() {
				p.emit("left", id, room.root.Revision)
			}
			p.leases[id] = lease{hash: hash, left: true}
		case http.MethodGet:
			if member.until.IsZero() {
				return Presence{}, http.StatusConflict, "SESSION_EXPIRED"
			}
			member.until = now.Add(leaseDuration)
			p.leases[id] = member
		}
	}
	return p.snapshot(after, watch, room.root.Revision), http.StatusOK, ""
}

func (i Invite) NewSession() Session {
	return Session{i.Room, i.Epoch, i.Server, hex.EncodeToString(randBytes(10)), base64.RawURLEncoding.EncodeToString(randBytes(32))}
}

func (s Session) Validate(i Invite) error {
	if s.Room != i.Room || s.Epoch != i.Epoch || s.Origin != i.Server ||
		!roomIDPattern.MatchString(s.ID) || !tokenPattern.MatchString(s.Token) {
		return &Failure{"ACCESS_DENIED"}
	}
	return nil
}
