package agentroom

import (
	"bytes"
	"context"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/zishang520/engine.io/v2/types"
)

type LegacyApplyResult struct {
	Room      string
	Peer      string
	Attempted bool
	Change    Change
}

// ApplyLegacy plans from one authenticated, two-participant observation, then
// optionally sends one update. A successful write result is an observation of
// effects under the legacy shared-room key, without a commit receipt.
func ApplyLegacy(endpoint, inviteFile, origin string, batch Batch, timeout time.Duration, reserve func(string) error) (LegacyApplyResult, error) {
	var result LegacyApplyResult
	if timeout < 100*time.Millisecond || timeout > 30*time.Second {
		return result, &Failure{"INVALID_INPUT"}
	}
	if err := validateLegacyOperations(batch); err != nil {
		return result, err
	}
	client, err := NewClient(endpoint)
	if err != nil {
		return result, err
	}
	var storage *Client
	if origin != "" {
		storage, err = NewClient(origin)
		if err != nil {
			return result, err
		}
	}
	room, aead, err := readLegacyInvite(inviteFile)
	if err != nil {
		return result, err
	}
	result.Room = room
	conn := openLegacyConnection(client.endpoint, room, timeout, true)
	defer conn.close()

	base, err := legacyApplyBase(conn, aead)
	if err != nil {
		return result, err
	}
	result.Peer = base.peer
	patch, err := planLegacyPatch(conn.ctx, storage, aead, room, base.scene.elements, batch)
	if err != nil {
		return result, err
	}
	result.Change = patch.change
	if reserve == nil {
		return result, nil
	}

	frame := legacySceneFrame{Type: "SCENE_UPDATE"}
	frame.Payload.Elements = patch.outgoing
	data, err := json.Marshal(frame)
	if err != nil {
		return result, &Failure{"INVALID_INPUT"}
	}
	// Allow room ID, Socket.IO attachment placeholders and packet headers.
	if len(data)+aead.Overhead()+aead.NonceSize()+512 > legacyFrameLimit {
		return result, &Failure{"LIMIT_EXCEEDED"}
	}
	iv := make([]byte, aead.NonceSize())
	_, _ = rand.Read(iv)
	sealed := aead.Seal(nil, iv, data, nil)
	if err := reserve(room); err != nil {
		return result, err
	}
	// A frame queued while the local attempt marker was being persisted may
	// invalidate the checked snapshot. Leave the marker if we cannot proceed.
	if conn.sequence.Load() != base.sequence || conn.ctx.Err() != nil || !conn.socket.Connected() {
		return result, &Failure{"UNCONFIRMED"}
	}
	select {
	case <-conn.failures:
		return result, &Failure{"UNCONFIRMED"}
	default:
	}
	result.Attempted = true
	if err := conn.socket.Emit("server-broadcast", room, types.NewBytesBuffer(sealed), types.NewBytesBuffer(iv)); err != nil {
		return result, &Failure{"UNCONFIRMED"}
	}
	return result, observeLegacyPatch(conn, aead, base, patch, string(iv))
}

type legacyWriteBase struct {
	peer     string
	scene    legacyScene
	sequence uint64
	seenIVs  map[string]bool
}

func legacyApplyBase(conn *legacyConnection, aead cipher.AEAD) (legacyWriteBase, error) {
	base := legacyWriteBase{
		scene:   legacyScene{elements: []Element{}, offsets: make(map[string]int)},
		seenIVs: make(map[string]bool),
	}
	initialized := false
	for {
		// Drain frames already delivered to this socket before planning. This
		// does not provide a barrier against edits still at the peer or relay.
		if initialized && base.peer != "" && conn.sequence.Load() == base.sequence {
			return base, nil
		}
		select {
		case code := <-conn.failures:
			return base, &Failure{code}
		case <-conn.ctx.Done():
			if conn.joined.Load() {
				return base, &Failure{"UNSYNCED"}
			}
			return base, &Failure{"DISCONNECTED"}
		case event := <-conn.incoming:
			base.sequence = event.sequence
			switch event.name {
			case "room-user-change":
				peer, err := singleLegacyPeer(event.args, conn.socket.Id())
				if err != nil {
					return base, err
				}
				if base.peer != "" && peer != base.peer {
					return base, &Failure{"UNSYNCED"}
				}
				base.peer = peer
			case "first-in-room":
				return base, &Failure{"UNSYNCED"}
			case "client-broadcast":
				frame, _, err := openLegacyScene(aead, event.args)
				if err != nil {
					return base, err
				}
				iv := legacyFrameIV(event)
				if base.seenIVs[iv] {
					continue
				}
				base.seenIVs[iv] = true
				switch frame.Type {
				case "SCENE_UPDATE":
					if !initialized {
						return base, &Failure{"UNSYNCED"}
					}
				case "SCENE_INIT":
					initialized = true
				default:
					continue
				}
				if err := base.scene.merge(frame.Payload.Elements); err != nil {
					return base, err
				}
			}
		}
	}
}

func singleLegacyPeer(args []any, self string) (string, error) {
	if len(args) != 1 || self == "" {
		return "", &Failure{"INVALID_INPUT"}
	}
	members, ok := args[0].([]any)
	if !ok {
		return "", &Failure{"INVALID_INPUT"}
	}
	if len(members) > 2 {
		return "", &Failure{"UNSUPPORTED_PROFILE"}
	}
	var peer string
	foundSelf := false
	for _, member := range members {
		id, ok := member.(string)
		if !ok || id == "" {
			return "", &Failure{"INVALID_INPUT"}
		}
		if id == self {
			foundSelf = true
		} else {
			peer = id
		}
	}
	if !foundSelf || (len(members) == 2 && peer == "") {
		return "", &Failure{"UNSYNCED"}
	}
	return peer, nil
}

func legacyFrameIV(event legacyEvent) string {
	if len(event.args) == 2 {
		if iv, ok := event.args[1].(*types.BytesBuffer); ok {
			return string(iv.Bytes())
		}
	}
	return ""
}

func observeLegacyPatch(conn *legacyConnection, aead cipher.AEAD, base legacyWriteBase, patch legacyPatch, sentIV string) error {
	base.seenIVs[sentIV] = true
	for {
		select {
		case <-conn.ctx.Done():
			return &Failure{"UNCONFIRMED"}
		case <-conn.failures:
			return &Failure{"UNCONFIRMED"}
		case event := <-conn.incoming:
			if event.name == "room-user-change" {
				peer, err := singleLegacyPeer(event.args, conn.socket.Id())
				if err != nil || peer != base.peer {
					return &Failure{"UNCONFIRMED"}
				}
				continue
			}
			if event.name != "client-broadcast" || event.sequence <= base.sequence || base.seenIVs[legacyFrameIV(event)] {
				continue
			}
			frame, _, err := openLegacyScene(aead, event.args)
			if err != nil {
				return &Failure{"UNCONFIRMED"}
			}
			base.seenIVs[legacyFrameIV(event)] = true
			if frame.Type != "SCENE_UPDATE" && frame.Type != "SCENE_INIT" {
				continue
			}
			if matched, err := patch.matches(frame.Payload.Elements); matched || err != nil {
				return err
			}
		}
	}
}

type legacyPatch struct {
	change   Change
	outgoing []Element
	base     map[string]Element
}

func validateLegacyOperations(batch Batch) error {
	if err := batch.Validate(); err != nil {
		return err
	}
	if len(batch.Ops) > 16 {
		return &Failure{"LIMIT_EXCEEDED"}
	}
	for _, op := range batch.Ops {
		allowed := Operation{Op: op.Op, ID: op.ID, X: op.X, Y: op.Y}
		switch op.Op {
		case "rectangle", "diamond", "ellipse":
			allowed.Width, allowed.Height = op.Width, op.Height
		case "arrow":
			if op.Start != "" || op.End != "" {
				if op.Start == "" || op.End == "" || op.X != nil || op.Y != nil {
					return &Failure{"INVALID_INPUT"}
				}
				allowed.Start, allowed.End = op.Start, op.End
			} else {
				allowed.Points = op.Points
			}
		case "text":
			if op.Container != "" && (op.X != nil || op.Y != nil) {
				return &Failure{"INVALID_INPUT"}
			}
			allowed.Text, allowed.Container = op.Text, op.Container
		case "image":
			if !legacyRoomPattern.MatchString(op.FileID) {
				return &Failure{"INVALID_INPUT"}
			}
			allowed.Width, allowed.Height, allowed.FileID = op.Width, op.Height, op.FileID
		case "move":
		default:
			return &Failure{"UNSUPPORTED_PROFILE"}
		}
		if !reflect.DeepEqual(op, allowed) {
			return &Failure{"UNSUPPORTED_PROFILE"}
		}
	}
	return nil
}

func planLegacyPatch(ctx context.Context, storage *Client, aead cipher.AEAD, room string, elements []Element, batch Batch) (legacyPatch, error) {
	var patch legacyPatch
	indices := make(map[string]bool, len(elements))
	var last string
	fileIDs := make(map[string]bool)
	for _, element := range elements {
		index := field[string](element, "index")
		if !validLegacyIndex(index) || indices[index] {
			return patch, &Failure{"UNSUPPORTED_PROFILE"}
		}
		indices[index] = true
		last = max(last, index)
		if !liveElement(element) {
			continue
		}
		if !legacyKnownReferences(element) {
			return patch, &Failure{"INVALID_INPUT"}
		}
		switch field[string](element, "type") {
		case "rectangle", "diamond", "ellipse", "text", "arrow", "line", "freedraw", "frame", "magicframe":
		case "image":
			id := field[string](element, "fileId")
			if id == "" {
				return patch, &Failure{"RESOURCE_UNAVAILABLE"}
			}
			fileIDs[id] = true
		default:
			return patch, &Failure{"UNSUPPORTED_PROFILE"}
		}
	}
	patch.base = indexElements(elements)
	for _, op := range batch.Ops {
		if op.Op == "image" {
			fileIDs[op.FileID] = true
		}
		if op.Op == "move" {
			target := patch.base[op.ID]
			switch {
			case target == nil:
				return patch, &Failure{"UNSUPPORTED_PROFILE"}
			case !liveElement(target):
				return patch, &Failure{"TOMBSTONED"}
			case !node(target) || field[string](target, "frameId") != "" ||
				len(field[[]string](target, "groupIds")) != 0 ||
				!position(field[*float64](target, "x"), field[*float64](target, "y")) ||
				!dimensions(field[float64](target, "width"), field[float64](target, "height")):
				return patch, &Failure{"UNSUPPORTED_PROFILE"}
			}
		}
	}
	files, err := verifiedLegacyFiles(ctx, storage, aead, fileIDs)
	if err != nil {
		return patch, err
	}
	if err := validateImportReferences(elements, files); err != nil {
		return patch, err
	}
	doc := EmptyDocument()
	put(doc, "elements", elements)
	if len(files) != 0 {
		put(doc, "files", files)
	}
	change, err := doc.Apply(room, batch)
	if err != nil {
		return patch, err
	}
	next, err := doc.Elements()
	if err != nil {
		return patch, err
	}
	if err := validateLegacyDrawTargets(batch, change, next); err != nil {
		return patch, err
	}
	affected := make(map[string]bool, len(change.Affected))
	for _, id := range change.Affected {
		affected[id] = true
	}
	for _, element := range next {
		id := field[string](element, "id")
		if !affected[id] {
			continue
		}
		if patch.base[id] == nil {
			if last == "" {
				last = "a0"
			} else {
				last += "V"
			}
			if len(last) > 128 {
				return patch, &Failure{"LIMIT_EXCEEDED"}
			}
			put(element, "index", last)
		}
		patch.outgoing = append(patch.outgoing, element)
	}
	patch.change = change
	return patch, nil
}

func validateLegacyDrawTargets(batch Batch, change Change, elements []Element) error {
	index := indexElements(elements)
	plainNode := func(element Element) bool {
		return node(element) && bindable(element) &&
			position(field[*float64](element, "x"), field[*float64](element, "y"))
	}
	plainTarget := func(element Element) bool {
		return field[string](element, "frameId") == "" && len(field[[]string](element, "groupIds")) == 0
	}
	for _, op := range batch.Ops {
		created := index[change.IDs[op.ID]]
		switch {
		case op.Op == "arrow" && op.Start != "":
			for _, key := range bindingKeys {
				node := index[boundID(created, key)]
				if !plainTarget(node) || !plainNode(node) {
					return &Failure{"UNSUPPORTED_PROFILE"}
				}
			}
		case op.Op == "text" && op.Container != "":
			container := index[field[string](created, "containerId")]
			if !plainTarget(container) {
				return &Failure{"UNSUPPORTED_PROFILE"}
			}
			if plainNode(container) {
				continue
			}
			if !straightArrow(container) || field[bool](container, "startIsSpecial") || field[bool](container, "endIsSpecial") ||
				!position(field[*float64](container, "x"), field[*float64](container, "y")) {
				return &Failure{"UNSUPPORTED_PROFILE"}
			}
			points, err := arrowWorldPoints(container)
			if err != nil {
				return err
			}
			if _, ok := unit(subtract(points[1], points[0])); !ok {
				return &Failure{"INVALID_INPUT"}
			}
		}
	}
	return nil
}

func verifiedLegacyFiles(ctx context.Context, storage *Client, aead cipher.AEAD, ids map[string]bool) (mapFiles, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if storage == nil {
		return nil, &Failure{"RESOURCE_UNAVAILABLE"}
	}
	if len(ids) > 8 {
		return nil, &Failure{"LIMIT_EXCEEDED"}
	}
	files := make(mapFiles, len(ids))
	total := 0
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		data, mime, err := fetchLegacyAsset(ctx, storage, aead, id)
		if err != nil {
			return nil, err
		}
		total += len(data)
		if total > 8<<20 {
			return nil, &Failure{"LIMIT_EXCEEDED"}
		}
		files[id], err = json.Marshal(assetRecord{id, mime, "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)})
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}

func validLegacyIndex(index string) bool {
	if len(index) < 2 || len(index) > 128 {
		return false
	}
	var integer int
	switch head := index[0]; {
	case head >= 'a' && head <= 'z':
		integer = int(head-'a') + 2
	case head >= 'A' && head <= 'Z':
		integer = int('Z'-head) + 2
	default:
		return false
	}
	if len(index) < integer || (len(index) > integer && strings.HasSuffix(index, "0")) ||
		index == "A00000000000000000000000000" {
		return false
	}
	for _, digit := range index[1:] {
		if !strings.ContainsRune("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz", digit) {
			return false
		}
	}
	return true
}

func legacyKnownReferences(element Element) bool {
	present := func(key string) bool {
		raw := element[key]
		return len(raw) != 0 && !bytes.Equal(raw, []byte("null"))
	}
	for _, key := range []string{"frameId", "containerId", "fileId"} {
		if present(key) && field[string](element, key) == "" {
			return false
		}
	}
	for _, key := range bindingKeys {
		if present(key) && boundID(element, key) == "" {
			return false
		}
	}
	if present("locked") && field[*bool](element, "locked") == nil {
		return false
	}
	if present("groupIds") && field[[]string](element, "groupIds") == nil {
		return false
	}
	return !present("boundElements") || field[[]reference](element, "boundElements") != nil
}

func (p legacyPatch) matches(elements []Element) (bool, error) {
	incoming := indexElements(elements)
	matched := true
	for _, expected := range p.outgoing {
		id := field[string](expected, "id")
		actual := incoming[id]
		if actual == nil {
			matched = false
			continue
		}
		if !liveElement(actual) && field[int64](actual, "version") >= field[int64](p.base[id], "version") {
			return false, &Failure{"TOMBSTONED"}
		}
		if legacyNewer(expected, actual) {
			return false, Conflict{id, digest(expected), digest(actual)}
		}
		if !legacyKnownReferences(actual) || !matchesLegacyEffect(expected, actual, p.base[id] == nil) {
			matched = false
		}
	}
	for id, expected := range p.change.Dependencies {
		actual := incoming[id]
		if actual != nil && !slices.Contains(p.change.Affected, id) && legacyNewer(p.base[id], actual) {
			return false, Conflict{id, expected, digest(actual)}
		}
	}
	return matched, nil
}

func matchesLegacyEffect(expected, actual Element, created bool) bool {
	same := func(key string) bool {
		return bytes.Equal(expected[key], actual[key]) ||
			reflect.DeepEqual(field[any](expected, key), field[any](actual, key))
	}
	for _, key := range []string{"type", "version", "versionNonce", "index", "x", "y", "width", "height",
		"angle", "points", "frameId", "containerId", "text", "fileId", "status", "scale", "crop"} {
		if !same(key) {
			return false
		}
	}
	if created {
		for _, key := range []string{"elbowed", "startArrowhead", "endArrowhead", "originalText", "fontFamily",
			"fontSize", "lineHeight", "textAlign", "verticalAlign", "autoResize"} {
			if !same(key) {
				return false
			}
		}
	}
	if liveElement(expected) != liveElement(actual) ||
		!slices.Equal(field[[]reference](expected, "boundElements"), field[[]reference](actual, "boundElements")) {
		return false
	}
	for _, key := range bindingKeys {
		want, got := field[Element](expected, key), field[Element](actual, key)
		for _, property := range []string{"elementId", "focus", "gap", "fixedPoint"} {
			if !reflect.DeepEqual(field[any](want, property), field[any](got, property)) {
				return false
			}
		}
	}
	return true
}
