package agentroom

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"time"
)

type Snapshot struct {
	Connection       string    `json:"connection,omitempty"`
	State            string    `json:"state"`
	Source           string    `json:"source,omitempty"`
	Members          []string  `json:"members"`
	Elements         []Element `json:"elements"`
	Buffered         int       `json:"buffered_updates"`
	Revision         uint64    `json:"revision"`
	WriteFrames      uint64    `json:"write_frames"`
	Warning          string    `json:"warning,omitempty"`
	LastCompleteCopy bool      `json:"last_known_complete_copy"`
	UnverifiedImages []string  `json:"unverified_image_ids,omitempty"`
	Background       string    `json:"-"`
	verifiedFiles    map[string]string
}

type witness struct {
	token  string
	sender string
	at     time.Time
}

type replica struct {
	native *legacyConnection
	scene
	snapshot      Snapshot
	ready         bool
	create        bool
	localOnly     bool
	witnesses     map[string]witness
	buffered      []sceneFrame
	bufferSize    int
	verifiedFiles map[string]string
	completePeer  string
	completeScene string
	initial       InitialReceipt
	handoffs      map[string]InitialReceipt
	connections   map[string]bool
}

type request struct {
	run  func(*replica) error
	done chan error
	ctx  context.Context
}

// Session owns one relay connection and serializes incoming frames and local
// commands. Reconnect starts with a fresh online replica.
type Session struct {
	ctx        context.Context
	cancel     context.CancelFunc
	endpoint   string
	storage    *HTTPStorage
	invite     Invite
	background string
	requests   chan request
	done       chan struct{}
}

func StartSession(ctx context.Context, endpoint string, invite Invite, create bool, seed []Element) (*Session, error) {
	return StartSessionWithStorage(ctx, endpoint, invite, create, SeedDrawing{Elements: seed}, nil)
}

func StartSessionWithStorage(ctx context.Context, endpoint string, invite Invite, create bool, source SeedDrawing, storage *HTTPStorage) (*Session, error) {
	seed := source.Elements
	if err := validateRelay(endpoint); err != nil {
		return nil, err
	}
	if seed == nil {
		seed = []Element{}
	}
	if err := validateElements(seed); err != nil {
		return nil, err
	}
	if !create && len(seed) != 0 {
		return nil, failure("INVALID_SCENE")
	}
	if create {
		if err := checkSeed(seed); err != nil {
			return nil, err
		}
	}
	seed, verified, err := uploadSeedFiles(ctx, invite, source, storage)
	if err != nil {
		return nil, err
	}
	if seed == nil {
		seed = []Element{}
	}
	if verified == nil {
		verified = make(map[string]string)
	}
	r := &replica{create: create, witnesses: make(map[string]witness), verifiedFiles: verified,
		handoffs: make(map[string]InitialReceipt), connections: make(map[string]bool)}
	if err := r.merge(seed, nil); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	conn, err := startConnection(ctx, endpoint, invite.room)
	if err != nil {
		cancel()
		return nil, err
	}
	s := &Session{ctx: ctx, cancel: cancel, endpoint: endpoint, storage: storage, invite: invite,
		background: field[string](source.AppState, "viewBackgroundColor"), requests: make(chan request), done: make(chan struct{})}
	r.native = conn
	r.snapshot.State = "connecting"
	go s.run(r)
	return s, nil
}

func (s *Session) RoomTag() string { return roomTag(s.invite.room) }

func (s *Session) Close() { s.cancel(); <-s.done }

func (s *Session) run(r *replica) {
	defer close(s.done)
	defer func() { r.native.close() }()
	for {
		conn := r.native
		select {
		case <-s.ctx.Done():
			return
		case err := <-conn.failures:
			s.stop(r, err)
		case event := <-conn.incoming:
			s.handle(r, event)
		case req := <-s.requests:
			// Reconcile packets already received before preview, commit or readback.
		drain:
			for count := 0; count < cap(conn.incoming); count++ {
				select {
				case err := <-conn.failures:
					s.stop(r, err)
				case event := <-conn.incoming:
					s.handle(r, event)
				default:
					break drain
				}
			}
			if err := req.ctx.Err(); err != nil {
				req.done <- err
				continue
			}
			req.done <- req.run(r)
		}
	}
}

func (s *Session) call(ctx context.Context, action func(*replica) error) error {
	req := request{action, make(chan error, 1), ctx}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		return failure("DISCONNECTED")
	case s.requests <- req:
		// Wait for an accepted command to settle before returning its result.
		return <-req.done
	}
}

func (s *Session) stop(r *replica, err error) {
	if r.snapshot.State == "disconnected" {
		return
	}
	r.native.close()
	r.ready = false
	r.snapshot.State = "disconnected"
	r.snapshot.Warning = Code(err)
	r.snapshot.Members = nil
	r.snapshot.Revision++
}

func (s *Session) handle(r *replica, event legacyEvent) {
	if r.snapshot.State == "disconnected" {
		return
	}
	if err := s.accept(r, event); err != nil {
		s.stop(r, err)
	}
}

func (s *Session) accept(r *replica, event legacyEvent) error {
	self := string(r.native.socket.Id())
	r.snapshot.Connection = self
	if self != "" {
		r.connections[self] = true
	}
	switch event.name {
	case "first-in-room":
		if r.create {
			r.ready = true
			r.localOnly = true
			r.create = false
			r.snapshot.State = "ready"
			r.snapshot.Source = "explicit_new_room"
		} else if !r.ready {
			r.snapshot.State = "awaiting_initial"
		}
	case "room-user-change":
		members, err := parseRoster(event.args, self)
		if err != nil {
			return err
		}
		r.snapshot.Members = members
		if !slices.Contains(members, r.completePeer) {
			r.completePeer, r.completeScene = "", ""
		}
		if !r.ready {
			r.snapshot.State = "awaiting_initial"
		}
		// A populated room cannot be initialized by the create path.
		if r.create && len(members) > 1 {
			return failure("ROOM_ALREADY_EXISTS")
		}
	case "new-user":
		if !r.ready {
			break
		}
		if len(event.args) == 0 {
			return failure("MISSING_RECIPIENT")
		}
		recipient, ok := event.args[0].(string)
		if !ok || recipient == "" || recipient == self {
			return failure("INVALID_RECIPIENT")
		}
		// Handoff forwards the complete known scene and its file references.
		// Storage availability is checked separately by asset and export.
		at := time.Now().UTC()
		frame, err := r.native.broadcast(s.invite.aead, recipient, "SCENE_INIT", "", r.wire)
		if err != nil {
			return err
		}
		r.recordHandoff(InitialReceipt{Frame: frame, Scene: sceneRevision(r.wire), Source: self, Target: recipient, SentAt: at})
		r.localOnly = false
	case "client-broadcast-v2":
		return failure("UNSUPPORTED_SCENE_FORMAT")
	case "client-broadcast":
		frame, size, err := openFrame(s.invite.aead, event.args)
		if err != nil {
			return err
		}
		return r.acceptScene(frame, size)
	}
	r.snapshot.Revision++
	return nil
}

func (r *replica) acceptScene(frame sceneFrame, size int) error {
	switch frame.Type {
	case "SCENE_INIT":
		if r.create {
			return failure("ROOM_ALREADY_EXISTS")
		}
		if !r.ready {
			next := scene{}
			if err := next.merge(frame.Payload.Elements, nil); err != nil {
				return err
			}
			if frame.receipt != "" && !olderInitial(r.wire, frame.Payload.Elements) {
				r.initial = InitialReceipt{Frame: frame.receipt, Scene: sceneRevision(frame.Payload.Elements),
					Target: r.snapshot.Connection, ReadAt: time.Now().UTC()}
			}
			for _, buffered := range r.buffered {
				if err := mergeUpdate(&next, r.witnesses, buffered); err != nil {
					return err
				}
			}
			r.scene = next
			r.snapshot.Buffered = len(r.buffered)
			r.buffered, r.bufferSize = nil, 0
			r.ready, r.localOnly = true, false
			r.snapshot.Source, r.snapshot.State = "scene_init", "ready"
		}
	case "SCENE_UPDATE":
		if !r.ready {
			if len(r.buffered) >= 32 || r.bufferSize+size > 8<<20 {
				return failure("LIMIT_EXCEEDED")
			}
			r.buffered = append(r.buffered, frame)
			r.bufferSize += size
		} else if err := mergeUpdate(&r.scene, r.witnesses, frame); err != nil {
			return err
		} else if sender := frame.Payload.SocketID; sender != "" && sender != r.snapshot.Connection &&
			slices.Contains(r.snapshot.Members, sender) && len(r.wire) == len(frame.Payload.Elements) {
			if digest := sceneRevision(r.wire); digest == sceneRevision(frame.Payload.Elements) {
				r.completePeer, r.completeScene = sender, digest
			}
		}
	case "JOIN_ANSWERED", "MOUSE_LOCATION", "IDLE_STATUS", "USER_VISIBLE_SCENE_BOUNDS":
		return nil
	default:
		return failure("UNSUPPORTED_SCENE_FORMAT")
	}
	r.snapshot.Revision++
	return nil
}

func parseRoster(args []any, self string) ([]string, error) {
	if len(args) == 0 {
		return nil, failure("INVALID_ROSTER")
	}
	raw, ok := args[0].([]any)
	if !ok || len(raw) > 1024 {
		return nil, failure("INVALID_ROSTER")
	}
	members := make([]string, 0, len(raw))
	for _, entry := range raw {
		member, ok := entry.(string)
		if !ok || member == "" || slices.Contains(members, member) {
			return nil, failure("INVALID_ROSTER")
		}
		members = append(members, member)
	}
	if self == "" || !slices.Contains(members, self) {
		return nil, failure("INVALID_ROSTER")
	}
	return members, nil
}

func mergeUpdate(s *scene, witnesses map[string]witness, frame sceneFrame) error {
	if err := s.merge(frame.Payload.Elements, nil); err != nil {
		return err
	}
	if frame.Payload.SocketID != "" {
		now := time.Now().UTC()
		live := byID(s.wire)
		for _, e := range frame.Payload.Elements {
			received := token(e)
			if received == token(live[id(e)]) && witnesses[id(e)].token != received {
				witnesses[id(e)] = witness{received, frame.Payload.SocketID, now}
			}
		}
	}
	return nil
}

func (s *Session) Reconnect(ctx context.Context) error {
	return s.call(ctx, func(r *replica) error {
		// Retain the last complete scene for local export while awaiting a peer.
		conn, err := startConnection(s.ctx, s.endpoint, s.invite.room)
		if err != nil {
			return err
		}
		r.native.close()
		r.native = conn
		r.ready, r.localOnly, r.create = false, false, false
		r.buffered, r.bufferSize = nil, 0
		r.completePeer, r.completeScene = "", ""
		r.initial = InitialReceipt{}
		// Keep witnesses for revisions that were still current. A stale
		// initial scene must not revive a superseded witness.
		r.retainCurrentWitnesses()
		r.snapshot = Snapshot{State: "connecting", Revision: r.snapshot.Revision + 1, WriteFrames: r.snapshot.WriteFrames}
		return nil
	})
}

func (r *replica) retainCurrentWitnesses() {
	current := byID(r.wire)
	for key, observed := range r.witnesses {
		if token(current[key]) != observed.token {
			delete(r.witnesses, key)
		}
	}
}

func (s *Session) Snapshot(ctx context.Context) (Snapshot, error) {
	var snapshot Snapshot
	err := s.call(ctx, func(r *replica) error {
		snapshot = r.snapshot
		snapshot.Background = s.background
		snapshot.Members = slices.Clone(r.snapshot.Members)
		snapshot.verifiedFiles = maps.Clone(r.verifiedFiles)
		snapshot.Elements = make([]Element, 0, len(r.elements))
		for _, e := range r.elements {
			clone := make(Element, len(e))
			for key, value := range e {
				clone[key] = json.RawMessage(slices.Clone(value))
			}
			snapshot.Elements = append(snapshot.Elements, clone)
			if field[string](e, "type") == "image" && !field[bool](e, "isDeleted") && r.verifiedFiles[field[string](e, "fileId")] == "" {
				snapshot.UnverifiedImages = append(snapshot.UnverifiedImages, id(e))
			}
		}
		snapshot.LastCompleteCopy = len(r.elements) > 0 &&
			(r.completePeer == "" || !r.ready || r.completeScene != sceneRevision(r.wire))
		if snapshot.LastCompleteCopy && snapshot.Warning == "" {
			snapshot.Warning = "Export before leaving if this is the last complete replica."
		}
		return nil
	})
	return snapshot, err
}
