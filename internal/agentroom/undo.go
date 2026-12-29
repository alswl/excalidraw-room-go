package agentroom

import (
	"encoding/json"
	"maps"
	"slices"
)

type undoElement struct {
	ID     string
	Before Element
	After  string
}

type UndoRecord struct {
	Request               string
	Digest                string
	Revision              uint64
	Proposal              string
	Elements              []undoElement
	BeforeOrder           []string
	AfterOrder            []string
	Undone                string
	FrameMembers          map[string][]string `json:",omitempty"`
	FrameMoveDependencies map[string]string   `json:",omitempty"`
}

// PendingUndo keeps the exact sealed submission until its receipt is known.
// Retrying the same bytes cannot replace the inverse of an in-flight write.
type PendingUndo struct {
	Commit Commit
	Record UndoRecord
	Change Change
}

type UndoHistory struct {
	Actor     string       `json:"Actor,omitempty"`
	Confirmed *UndoRecord  `json:"Confirmed,omitempty"`
	Pending   *PendingUndo `json:"Pending,omitempty"`
}

func newUndoRecord(invite Invite, batch Batch, revision uint64, change Change, before []Element, doc Document) (UndoRecord, error) {
	after, err := doc.Elements()
	if err != nil {
		return UndoRecord{}, err
	}
	intent, err := invite.intentDigest(batch)
	if err != nil {
		return UndoRecord{}, err
	}
	previous := indexElements(before)
	tokens := Tokens(after)
	record := UndoRecord{Request: batch.ID, Digest: intent, Revision: revision}
	for _, id := range change.Affected {
		record.Elements = append(record.Elements, undoElement{id, previous[id], tokens[id]})
	}
	if len(change.translatedFrames) != 0 {
		record.FrameMembers = make(map[string][]string, len(change.translatedFrames))
		for frame := range change.translatedFrames {
			record.FrameMembers[frame] = nil
		}
		record.FrameMembers = translatedFrameMembers(after, record.FrameMembers)
		record.FrameMoveDependencies = make(map[string]string)
		for id := range change.Dependencies {
			if !slices.Contains(change.Affected, id) {
				record.FrameMoveDependencies[id] = tokens[id]
			}
		}
	}
	record.BeforeOrder, record.AfterOrder = undoOrder(before, after)
	return record, nil
}

func undoOrder(before, after []Element) ([]string, []string) {
	old, next := elementIDs(before), elementIDs(after)
	if len(next) >= len(old) && slices.Equal(old, next[:len(old)]) {
		return nil, nil
	}
	return old, next
}

func indexElements(elements []Element) map[string]Element {
	index := make(map[string]Element, len(elements))
	for _, element := range elements {
		index[field[string](element, "id")] = element
	}
	return index
}

func (record UndoRecord) Matches(receipt Receipt) bool {
	return record.Proposal != "" && receipt.Proposal == record.Proposal &&
		receipt.ID == record.Request && receipt.Digest == record.Digest && receipt.Revision == record.Revision
}

func (c *Client) CheckUndoReplay(i Invite, record UndoRecord, batch Batch) error {
	if record.Request == batch.ID {
		digest, err := c.intentDigest(i, batch)
		if err != nil {
			return err
		}
		if record.Digest != digest {
			return &Failure{"REQUEST_ID_REUSED"}
		}
	}
	return nil
}

func (c *Client) Undo(invite Invite, request string, record UndoRecord) (Receipt, Change, bool, error) {
	if (record.Undone != "" && record.Undone != request) || len(record.Elements) == 0 {
		return Receipt{}, Change{}, false, &Failure{"NO_UNDO"}
	}
	// Read and authenticate the current epoch before asking for an old receipt.
	if _, _, err := c.Read(invite); err != nil {
		return Receipt{}, Change{}, false, err
	}
	receipt, err := c.Status(invite, record.Request)
	if err != nil {
		return Receipt{}, Change{}, false, err
	}
	if !record.Matches(receipt) {
		return Receipt{}, Change{}, false, &Failure{"UNCONFIRMED"}
	}
	intent := struct {
		Kind    string
		Request string
		Source  string
	}{"undo", request, record.Digest}
	return c.mutate(invite, request, intent, false, func(_ uint64, doc Document) (Change, error) {
		return doc.undo(request, record)
	})
}

func (d Document) undo(request string, record UndoRecord) (Change, error) {
	elements, err := d.Elements()
	if err != nil {
		return Change{}, err
	}
	current := indexElements(elements)
	if len(record.AfterOrder) != 0 && !slices.Equal(elementIDs(elements), record.AfterOrder) {
		return Change{}, &Failure{"CONFLICT"}
	}
	for frame, members := range translatedFrameMembers(elements, record.FrameMembers) {
		if !slices.Equal(members, record.FrameMembers[frame]) {
			return Change{}, &Failure{"CONFLICT"}
		}
	}
	tokens := Tokens(elements)
	for id, expected := range record.FrameMoveDependencies {
		if tokens[id] != expected {
			return Change{}, Conflict{id, expected, tokens[id]}
		}
	}
	updates := make(map[string]Element, len(record.Elements))
	affected := make([]string, 0, len(record.Elements))
	for _, inverse := range record.Elements {
		token := tokens[inverse.ID]
		if token == "" || token != inverse.After {
			return Change{}, Conflict{inverse.ID, inverse.After, token}
		}
		var element Element
		if inverse.Before == nil {
			element = maps.Clone(current[inverse.ID])
			put(element, "isDeleted", true)
		} else {
			element = maps.Clone(inverse.Before)
			put(element, "version", field[int](current[inverse.ID], "version"))
		}
		if err := advanceElement(element, request); err != nil {
			return Change{}, err
		}
		updates[inverse.ID] = element
		affected = append(affected, inverse.ID)
	}
	if err := checkUndoFrameClosure(current, updates); err != nil {
		return Change{}, err
	}
	maps.Copy(current, updates)
	order := elementIDs(elements)
	if len(record.AfterOrder) != 0 {
		order = slices.Clone(record.BeforeOrder)
		for _, id := range record.AfterOrder {
			if !slices.Contains(record.BeforeOrder, id) {
				order = append(order, id)
			}
		}
	}
	for i, id := range order {
		elements[i] = current[id]
	}
	put(d, "elements", elements)
	return Change{Affected: affected}, nil
}

func translatedFrameMembers(elements []Element, frames map[string][]string) map[string][]string {
	if len(frames) == 0 {
		return nil
	}
	members := make(map[string][]string, len(frames))
	for frame := range frames {
		members[frame] = nil
	}
	for _, element := range elements {
		frame := field[string](element, "frameId")
		if _, tracked := members[frame]; tracked && liveElement(element) {
			members[frame] = append(members[frame], field[string](element, "id"))
		}
	}
	for _, children := range members {
		slices.Sort(children)
	}
	return members
}

func checkUndoFrameClosure(current, updates map[string]Element) error {
	// Frame membership lives on the child. Adding a member can leave the
	// parent's token unchanged, so examine incoming references as well.
	projected := func(id string) Element {
		if element, ok := updates[id]; ok {
			return element
		}
		return current[id]
	}
	for id := range current {
		member := projected(id)
		parentID := field[string](member, "frameId")
		if parentID == "" || field[bool](member, "isDeleted") ||
			(updates[id] == nil && updates[parentID] == nil) {
			continue
		}
		seen := map[string]bool{id: true}
		for parentID != "" {
			parent := projected(parentID)
			if seen[parentID] || !frameElement(parent) || field[bool](parent, "isDeleted") {
				return &Failure{"CONFLICT"}
			}
			seen[parentID] = true
			parentID = field[string](parent, "frameId")
		}
	}
	return nil
}

func (i Invite) SealUndo(history UndoHistory) ([]byte, error) {
	aead, err := i.aead()
	if err != nil {
		return nil, err
	}
	plain, err := json.Marshal(history)
	if err != nil {
		return nil, err
	}
	return aead.Seal(nil, nil, plain, i.undoContext()), nil
}

func (i Invite) OpenUndo(data []byte) (UndoHistory, error) {
	var history UndoHistory
	aead, err := i.aead()
	if err != nil {
		return history, err
	}
	plain, err := aead.Open(nil, nil, data, i.undoContext())
	if err != nil || json.Unmarshal(plain, &history) != nil {
		return UndoHistory{}, &Failure{"ACCESS_DENIED"}
	}
	if history.Confirmed == nil && history.Pending == nil {
		// Keep older journals readable, but Matches rejects version-only evidence.
		var record UndoRecord
		if json.Unmarshal(plain, &record) == nil && record.Request != "" {
			history.Confirmed = &record
		}
	}
	return history, nil
}

func (i Invite) undoContext() []byte {
	return []byte("agent-room/v1/undo/" + i.Room + "/" + i.Epoch)
}
