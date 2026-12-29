package agentroom

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"slices"
)

func (e *edit) group(room string, op Operation) error {
	if op.Op == "ungroup" {
		id := op.ID
		if resolved := e.change.IDs[id]; resolved != "" {
			id = resolved
		}
		found := false
		for _, element := range e.elements {
			groups := field[[]string](element, "groupIds")
			if field[bool](element, "isDeleted") || !slices.Contains(groups, id) {
				continue
			}
			if err := e.changeGroups(element, slices.DeleteFunc(groups, func(group string) bool { return group == id })); err != nil {
				return err
			}
			found = true
		}
		if !found {
			return &Failure{"INVALID_INPUT"}
		}
		return nil
	}
	if len(op.Members) < 2 || !requestPattern.MatchString(op.ID) ||
		e.change.IDs[op.ID] != "" || e.index[op.ID] != nil {
		return &Failure{"INVALID_INPUT"}
	}
	hash := e.elementHash(room, "group/"+op.ID)
	groupID := hex.EncodeToString(hash[:10])
	seen := make(map[string]bool, len(op.Members))
	for _, member := range op.Members {
		element, err := e.checked(member)
		if err != nil {
			return err
		}
		id := field[string](element, "id")
		if seen[id] {
			return &Failure{"INVALID_INPUT"}
		}
		seen[id] = true
		groups := field[[]string](element, "groupIds")
		if err := e.changeGroups(element, append(groups, groupID)); err != nil {
			return err
		}
	}
	e.change.IDs[op.ID] = groupID
	return nil
}

func (e *edit) changeGroups(element Element, groups []string) error {
	if _, err := e.checked(field[string](element, "id")); err != nil {
		return err
	}
	if field[bool](element, "locked") ||
		(field[string](element, "type") == "text" && field[string](element, "containerId") != "") {
		return &Failure{"INVALID_INPUT"}
	}
	var existing []string
	if raw, ok := element["groupIds"]; ok && json.Unmarshal(raw, &existing) != nil {
		return &Failure{"INVALID_INPUT"}
	}
	put(element, "groupIds", groups)
	e.mark(element)
	return nil
}

func (e *edit) layer(op Operation) error {
	element, err := e.checked(op.ID)
	if err != nil {
		return err
	}
	if field[bool](element, "locked") ||
		(field[string](element, "type") == "text" && field[string](element, "containerId") != "") {
		return &Failure{"INVALID_INPUT"}
	}
	var live []int
	from := 0
	id := field[string](element, "id")
	for i, current := range e.elements {
		if field[bool](current, "isDeleted") {
			continue
		}
		if field[string](current, "id") == id {
			from = len(live)
		}
		live = append(live, i)
	}
	var to int
	switch op.Direction {
	case "front":
		to = len(live) - 1
	case "back":
		to = 0
	case "forward":
		to = min(from+1, len(live)-1)
	case "backward":
		to = max(from-1, 0)
	default:
		return &Failure{"INVALID_INPUT"}
	}
	if from == to {
		return nil
	}
	low, high := min(from, to), max(from, to)
	positions := live[low : high+1]
	order := make([]Element, len(positions))
	indices := make([]json.RawMessage, len(positions))
	for i, position := range positions {
		current := e.elements[position]
		if _, err := e.checked(field[string](current, "id")); err != nil {
			return err
		}
		order[i], indices[i] = current, current["index"]
	}
	if from < to {
		copy(order, order[1:])
		order[len(order)-1] = element
	} else {
		copy(order[1:], order)
		order[0] = element
	}
	for i, position := range positions {
		current := order[i]
		if !bytes.Equal(current["index"], indices[i]) {
			if field[bool](current, "locked") {
				return &Failure{"INVALID_INPUT"}
			}
			if indices[i] == nil {
				delete(current, "index")
			} else {
				current["index"] = indices[i]
			}
			e.mark(current)
		}
		e.elements[position] = current
	}
	// A reordering changes the moved element's token even with unindexed slots.
	e.mark(element)
	return nil
}

func (e *edit) setFrame(element Element, id string) error {
	if field[string](element, "type") == "text" && field[string](element, "containerId") != "" {
		return &Failure{"INVALID_INPUT"}
	}
	value, err := e.frameTarget(field[string](element, "id"), id)
	if err != nil {
		return err
	}
	put(element, "frameId", value)
	for _, dependent := range e.elements {
		if field[bool](dependent, "isDeleted") || field[string](dependent, "type") != "text" ||
			field[string](dependent, "containerId") != field[string](element, "id") {
			continue
		}
		if err := e.updateField(dependent, "frameId", value); err != nil {
			return err
		}
	}
	return nil
}

func (e *edit) frameTarget(memberID, id string) (any, error) {
	var value any
	ancestors := map[string]bool{memberID: true}
	for id != "" {
		parent, err := e.checked(id)
		if err != nil {
			return nil, err
		}
		frameID := field[string](parent, "id")
		if !frameElement(parent) || ancestors[frameID] {
			return nil, &Failure{"INVALID_INPUT"}
		}
		if value == nil {
			value = frameID
		}
		ancestors[frameID] = true
		id = field[string](parent, "frameId")
	}
	return value, nil
}

func (e *edit) updateField(element Element, key string, value any) error {
	if _, err := e.checked(field[string](element, "id")); err != nil {
		return err
	}
	if field[bool](element, "locked") {
		return &Failure{"INVALID_INPUT"}
	}
	put(element, key, value)
	e.mark(element)
	return nil
}

func (e *edit) delete(id string) error {
	element, err := e.checked(id)
	if err != nil {
		return err
	}
	if field[bool](element, "locked") {
		return &Failure{"INVALID_INPUT"}
	}
	id = field[string](element, "id")
	kind := field[string](element, "type")
	for _, other := range e.elements {
		otherID := field[string](other, "id")
		if otherID == id || field[bool](other, "isDeleted") {
			continue
		}
		if kind != "text" && field[string](other, "type") == "text" && field[string](other, "containerId") == id {
			if err := e.delete(otherID); err != nil {
				return err
			}
			continue
		}
		if frameElement(element) && field[string](other, "frameId") == id {
			if err := e.updateField(other, "frameId", nil); err != nil {
				return err
			}
		}
		for _, key := range []string{"startBinding", "endBinding"} {
			if boundID(other, key) == id {
				if err := e.updateField(other, key, nil); err != nil {
					return err
				}
			}
		}
		if err := e.removeReference(other, id); err != nil {
			return err
		}
	}
	put(element, "isDeleted", true)
	e.mark(element)
	return nil
}

func (e *edit) removeReference(element Element, id string) error {
	var refs []json.RawMessage
	if json.Unmarshal(element["boundElements"], &refs) != nil {
		// An opaque field on an unrelated element is left intact.
		return nil
	}
	remaining := slices.DeleteFunc(refs, func(raw json.RawMessage) bool {
		var ref reference
		return json.Unmarshal(raw, &ref) == nil && ref.ID == id
	})
	if len(remaining) == len(refs) {
		return nil
	}
	return e.updateField(element, "boundElements", remaining)
}
