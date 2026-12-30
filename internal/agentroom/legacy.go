package agentroom

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/zishang520/engine.io-client-go/engine"
	"github.com/zishang520/engine.io/v2/types"
	socket "github.com/zishang520/socket.io-client-go/socket"
	socketparser "github.com/zishang520/socket.io-go-parser/v2/parser"
)

var legacyRoomPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

type LegacyObservation struct {
	Profile     string   `json:"profile"`
	Room        string   `json:"room,omitempty"`
	State       string   `json:"state"`
	Source      string   `json:"source,omitempty"`
	Scope       string   `json:"observation_scope"`
	Updates     int      `json:"observed_updates"`
	Buffered    int      `json:"buffered_updates"`
	First       bool     `json:"first_in_room,omitempty"`
	Document    Document `json:"document,omitempty"`
	AssetState  string   `json:"asset_state,omitempty"`
	Missing     []string `json:"missing_file_ids,omitempty"`
	MissingRefs []string `json:"images_without_file_id,omitempty"`
}

type legacyEvent struct {
	name     string
	args     []any
	sequence uint64
}

// ReadLegacy opens one bounded observation. It sends only the Socket.IO room
// ID and never publishes a scene. The invite contents are never an endpoint.
func ReadLegacy(endpoint, inviteFile string, timeout time.Duration, updates int) (LegacyObservation, error) {
	observation, _, err := readLegacy(endpoint, inviteFile, timeout, updates)
	return observation, err
}

func readLegacy(endpoint, inviteFile string, timeout time.Duration, updates int) (LegacyObservation, cipher.AEAD, error) {
	result := LegacyObservation{Profile: "legacy", State: "disconnected", Scope: "peer_observation"}
	if timeout < 100*time.Millisecond || timeout > 30*time.Second || updates < 0 || updates > 32 {
		return result, nil, &Failure{"INVALID_INPUT"}
	}
	client, err := NewClient(endpoint)
	if err != nil {
		return result, nil, err
	}
	room, aead, err := readLegacyInvite(inviteFile)
	if err != nil {
		return result, nil, err
	}
	result, err = observeLegacy(client.endpoint, room, aead, timeout, updates, result)
	return result, aead, err
}

func observeLegacy(endpoint, room string, aead cipher.AEAD, timeout time.Duration, updates int, result LegacyObservation) (LegacyObservation, error) {
	result.Room = room
	connection := openLegacyConnection(endpoint, room, timeout, false)
	defer connection.close()

	scene := legacyScene{elements: []Element{}, offsets: make(map[string]int)}
	var buffered legacyInitialUpdates
	for {
		select {
		case code := <-connection.failures:
			if connection.joined.Load() {
				result.State = "awaiting_initial"
				if result.Source != "" {
					result.State = "disconnected"
				}
			}
			return result, &Failure{code}
		case <-connection.ctx.Done():
			if result.Source != "" {
				return result, &Failure{"UNCONFIRMED"}
			}
			if connection.joined.Load() {
				result.State = "awaiting_initial"
				return result, &Failure{"UNSYNCED"}
			}
			return result, &Failure{"DISCONNECTED"}
		case event := <-connection.incoming:
			if result.Source == "" {
				result.State = "awaiting_initial"
			}
			if event.name == "first-in-room" {
				result.First = true
				continue
			}
			frame, size, err := openLegacyScene(aead, event.args)
			if err != nil {
				return result, err
			}
			switch frame.Type {
			case "SCENE_INIT":
				if result.Source != "" {
					continue
				}
				result.Buffered, err = buffered.initialize(&scene, frame.Payload.Elements)
				if err != nil {
					return result, err
				}
				result.Source = "scene_init"
			case "SCENE_UPDATE":
				if result.Source == "" {
					if err := buffered.add(frame.Payload.Elements, size); err != nil {
						return result, err
					}
					continue
				}
				if err := scene.merge(frame.Payload.Elements); err != nil {
					return result, err
				}
				result.Updates++
			default:
				continue
			}
			result.State = "ready_empty"
			for _, element := range scene.elements {
				if liveElement(element) {
					result.State = "ready"
					break
				}
			}
			if result.Updates == updates {
				return result.withScene(scene.elements), nil
			}
		}
	}
}

type legacyConnection struct {
	ctx      context.Context
	cancel   context.CancelFunc
	socket   *socket.Socket
	incoming <-chan legacyEvent
	failures <-chan string
	joined   atomic.Bool
	sequence atomic.Uint64
}

func openLegacyConnection(endpoint, room string, timeout time.Duration, roster bool) *legacyConnection {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	return startLegacyConnection(ctx, cancel, endpoint, room, timeout, roster, false)
}

func startLegacyConnection(ctx context.Context, cancel context.CancelFunc, endpoint, room string, timeout time.Duration, roster, streaming bool) *legacyConnection {
	connection := &legacyConnection{ctx: ctx, cancel: cancel}
	failures := make(chan string, 1)
	report := func(code string) {
		select {
		case failures <- code:
		default:
		}
	}
	incoming := make(chan legacyEvent, 8)
	onEvent := func(name string, args []any) {
		if connection.joined.Load() {
			select {
			case incoming <- legacyEvent{name, args, connection.sequence.Add(1)}:
			case <-ctx.Done():
			}
		}
	}
	opts := socket.DefaultOptions()
	opts.SetAutoConnect(false)
	opts.SetReconnection(false)
	opts.SetUpgrade(false)
	opts.SetTimeout(timeout + time.Second)
	opts.SetTransports(types.NewSet[engine.TransportCtor](&legacyWebSocketBuilder{ctx, report, streaming}))
	opts.SetParser(legacyOrderedParser{Parser: socketparser.NewParser(), event: onEvent, roster: roster})
	s := socket.NewManager(endpoint, opts).Socket("/", opts)
	_ = s.On("init-room", func(...any) {
		if connection.joined.CompareAndSwap(false, true) && s.Emit("join-room", room) != nil {
			report("DISCONNECTED")
		}
	})
	_ = s.On("connect_error", func(...any) { report("DISCONNECTED") })
	_ = s.On("disconnect", func(...any) { report("DISCONNECTED") })
	connection.socket = s
	connection.failures = failures
	connection.incoming = incoming
	s.Connect()
	return connection

}

func (c *legacyConnection) close() {
	c.cancel()
	c.socket.Disconnect()
}

func readLegacyInvite(path string) (string, cipher.AEAD, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", nil, &Failure{"ACCESS_DENIED"}
	}
	data, err := ReadPrivate(path)
	if err != nil {
		return "", nil, &Failure{"ACCESS_DENIED"}
	}
	defer clear(data)
	link, err := url.Parse(strings.TrimSpace(string(data)))
	if err != nil || link.User != nil || link.Opaque != "" {
		return "", nil, &Failure{"INVALID_INPUT"}
	}
	if link.Scheme == "" {
		if link.Path != "" || link.Host != "" || link.RawQuery != "" {
			return "", nil, &Failure{"INVALID_INPUT"}
		}
	} else if (link.Scheme != "http" && link.Scheme != "https") || link.Hostname() == "" {
		return "", nil, &Failure{"INVALID_INPUT"}
	}
	fragment, roomInvite := strings.CutPrefix(link.Fragment, "room=")
	room, encoded, keyProvided := strings.Cut(fragment, ",")
	if !roomInvite || !keyProvided || !legacyRoomPattern.MatchString(room) {
		return "", nil, &Failure{"INVALID_INPUT"}
	}
	key, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	defer clear(key)
	if err != nil || len(key) != 16 {
		return "", nil, &Failure{"KEY_REJECTED"}
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", nil, &Failure{"KEY_REJECTED"}
	}
	aead, err := cipher.NewGCM(block)
	return room, aead, err
}

type legacySceneFrame struct {
	Type    string `json:"type"`
	Payload struct {
		Elements []Element `json:"elements"`
	} `json:"payload"`
}

func openLegacyScene(aead cipher.AEAD, args []any) (legacySceneFrame, int, error) {
	var frame legacySceneFrame
	if len(args) != 2 {
		return frame, 0, &Failure{"INVALID_INPUT"}
	}
	ciphertext, dataOK := args[0].(*types.BytesBuffer)
	iv, ivOK := args[1].(*types.BytesBuffer)
	if !dataOK || !ivOK || iv.Len() != aead.NonceSize() || ciphertext.Len() < aead.Overhead() {
		return frame, 0, &Failure{"INVALID_INPUT"}
	}
	if ciphertext.Len() > legacyFrameLimit {
		return frame, 0, &Failure{"LIMIT_EXCEEDED"}
	}
	data, err := aead.Open(nil, iv.Bytes(), ciphertext.Bytes(), nil)
	if err != nil {
		return frame, 0, &Failure{"KEY_REJECTED"}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if !utf8.Valid(data) || !uniqueKeys(decoder, 0) || json.Unmarshal(data, &frame) != nil || frame.Type == "" {
		return frame, 0, &Failure{"INVALID_INPUT"}
	}
	if frame.Type == "SCENE_INIT" || frame.Type == "SCENE_UPDATE" {
		if err := validateLegacyElements(frame.Payload.Elements); err != nil {
			return frame, 0, err
		}
	}
	return frame, len(data), nil
}

func validateLegacyElements(elements []Element) error {
	if elements == nil {
		return &Failure{"INVALID_INPUT"}
	}
	if len(elements) > maxElements {
		return &Failure{"LIMIT_EXCEEDED"}
	}
	seen := make(map[string]bool, len(elements))
	for _, element := range elements {
		id := field[string](element, "id")
		version := field[*int64](element, "version")
		nonce := field[*int64](element, "versionNonce")
		if id == "" || seen[id] || version == nil || *version < 0 || nonce == nil ||
			(element["isDeleted"] != nil && field[*bool](element, "isDeleted") == nil) {
			return &Failure{"INVALID_INPUT"}
		}
		seen[id] = true
	}
	return nil
}

// legacyInitialUpdates retains only authenticated updates from this
// connection while waiting for its initial scene.
type legacyInitialUpdates struct {
	frames [][]Element
	bytes  int
}

func (b *legacyInitialUpdates) add(elements []Element, size int) error {
	if len(b.frames) == 32 || b.bytes+size > 8<<20 {
		return &Failure{"LIMIT_EXCEEDED"}
	}
	b.frames = append(b.frames, elements)
	b.bytes += size
	return nil
}

func (b *legacyInitialUpdates) initialize(scene *legacyScene, elements []Element) (int, error) {
	if err := scene.merge(elements); err != nil {
		return 0, err
	}
	for _, update := range b.frames {
		if err := scene.merge(update); err != nil {
			return 0, err
		}
	}
	count := len(b.frames)
	*b = legacyInitialUpdates{}
	return count, nil
}

type legacyScene struct {
	elements []Element
	offsets  map[string]int
}

func (s *legacyScene) merge(elements []Element) error {
	_, err := s.mergeChanged(elements)
	return err
}

func (s *legacyScene) mergeChanged(elements []Element) (bool, error) {
	next := slices.Clone(s.elements)
	offsets := maps.Clone(s.offsets)
	changed := false
	for _, incoming := range elements {
		id := field[string](incoming, "id")
		if i, found := offsets[id]; found {
			if legacyNewer(next[i], incoming) {
				next[i] = incoming
				changed = true
			}
			continue
		}
		if len(next) >= maxElements {
			return false, &Failure{"LIMIT_EXCEEDED"}
		}
		offsets[id] = len(next)
		next = append(next, incoming)
		changed = true
	}
	if !changed {
		return false, nil
	}
	data, err := json.Marshal(next)
	if err != nil || len(data) > legacyFrameLimit {
		return false, &Failure{"LIMIT_EXCEEDED"}
	}
	s.elements, s.offsets = next, offsets
	return changed, nil
}

func legacyNewer(current, incoming Element) bool {
	if !liveElement(current) && liveElement(incoming) {
		return false
	}
	oldVersion, newVersion := field[int64](current, "version"), field[int64](incoming, "version")
	if oldVersion != newVersion {
		return newVersion > oldVersion
	}
	if liveElement(current) != liveElement(incoming) {
		return !liveElement(incoming)
	}
	return field[int64](incoming, "versionNonce") < field[int64](current, "versionNonce")
}

func (o LegacyObservation) withScene(elements []Element) LegacyObservation {
	indices := make(map[string]bool, len(elements))
	for _, element := range elements {
		indices[field[string](element, "index")] = true
	}
	if len(indices) == len(elements) && !indices[""] {
		slices.SortFunc(elements, func(a, b Element) int {
			return strings.Compare(field[string](a, "index"), field[string](b, "index"))
		})
	}
	return o.withStoredOrder(elements)
}

func (o LegacyObservation) withStoredOrder(elements []Element) LegacyObservation {
	files := make(map[string]bool)
	for _, element := range elements {
		if liveElement(element) && field[string](element, "type") == "image" {
			if id := field[string](element, "fileId"); id == "" {
				o.MissingRefs = append(o.MissingRefs, field[string](element, "id"))
			} else {
				files[id] = true
			}
		}
	}
	o.Document = EmptyDocument()
	put(o.Document, "elements", elements)
	o.AssetState = "none"
	o.Missing = slices.Sorted(maps.Keys(files))
	if len(o.Missing) != 0 || len(o.MissingRefs) != 0 {
		o.AssetState = "unavailable"
	}
	return o
}
