package agentroom

import (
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
			if !liveElement(element) || field[string](element, "containerId") != "" || !slices.Contains(groups, id) {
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
	members := make([]Element, 0, len(op.Members))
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
		members = append(members, element)
	}
	roots := make([]Element, 0, len(members))
	enclosing := make(map[string]bool)
	for _, element := range members {
		if container := field[string](element, "containerId"); container != "" {
			if !seen[container] || field[string](element, "type") != "text" ||
				!hasReference(e.index[container], reference{field[string](element, "id"), "text"}) {
				return &Failure{"CONFLICT"}
			}
			continue
		}
		groups, err := elementGroups(element)
		if err != nil {
			return err
		}
		for _, id := range groups {
			enclosing[id] = true
		}
		roots = append(roots, element)
	}
	if len(roots) < 2 {
		return &Failure{"INVALID_INPUT"}
	}
	// Appending an outer group must not split any existing group between
	// two parents. The bound labels of selected roots move with them.
	if len(enclosing) != 0 {
		for _, element := range e.elements {
			id := field[string](element, "id")
			if !liveElement(element) || seen[id] ||
				!slices.ContainsFunc(field[[]string](element, "groupIds"), func(group string) bool { return enclosing[group] }) {
				continue
			}
			container := field[string](element, "containerId")
			if field[string](element, "type") != "text" || !seen[container] ||
				!hasReference(e.index[container], reference{id, "text"}) {
				return &Failure{"CONFLICT"}
			}
		}
	}
	for _, element := range roots {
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
	if field[bool](element, "locked") {
		return &Failure{"INVALID_INPUT"}
	}
	if _, err := elementGroups(element); err != nil {
		return err
	}
	var refs []reference
	if raw, ok := element["boundElements"]; ok && json.Unmarshal(raw, &refs) != nil {
		return &Failure{"INVALID_INPUT"}
	}
	for _, ref := range refs {
		if ref.Type != "text" {
			continue
		}
		label, err := e.checked(ref.ID)
		if err != nil {
			return err
		}
		if field[bool](label, "locked") || field[string](label, "type") != "text" ||
			field[string](label, "containerId") != field[string](element, "id") {
			return &Failure{"CONFLICT"}
		}
		put(label, "groupIds", groups)
		e.mark(label)
	}
	put(element, "groupIds", groups)
	e.mark(element)
	return nil
}

func elementGroups(element Element) ([]string, error) {
	var groups []string
	if raw, ok := element["groupIds"]; ok && json.Unmarshal(raw, &groups) != nil {
		return nil, &Failure{"INVALID_INPUT"}
	}
	if groups == nil {
		groups = []string{}
	}
	return groups, nil
}

func (e *edit) layer(op Operation) error {
	element, err := e.checked(op.ID)
	if err != nil {
		return err
	}
	if field[bool](element, "locked") || field[string](element, "containerId") != "" {
		return &Failure{"INVALID_INPUT"}
	}
	id := field[string](element, "id")
	block := []Element{element}
	moving := map[string]bool{id: true}
	var live []int
	var roots []string
	from := 0
	for i, current := range e.elements {
		if !liveElement(current) {
			continue
		}
		live = append(live, i)
		currentID := field[string](current, "id")
		container := field[string](current, "containerId")
		if container == id {
			if field[string](current, "type") != "text" || len(block) != 1 ||
				!hasReference(element, reference{currentID, "text"}) || field[bool](current, "locked") {
				return &Failure{"CONFLICT"}
			}
			if _, err := e.checked(currentID); err != nil {
				return err
			}
			block = append(block, current)
			moving[currentID] = true
		}
		if container == "" {
			if currentID == id {
				from = len(roots)
			}
			roots = append(roots, currentID)
		}
	}
	for _, ref := range field[[]reference](element, "boundElements") {
		if ref.Type == "text" && !moving[ref.ID] {
			return &Failure{"CONFLICT"}
		}
	}
	var neighbor string
	switch op.Direction {
	case "front", "back":
	case "forward":
		if from+1 == len(roots) {
			return nil
		}
		neighbor = roots[from+1]
	case "backward":
		if from == 0 {
			return nil
		}
		neighbor = roots[from-1]
	default:
		return &Failure{"INVALID_INPUT"}
	}

	rest := make([]Element, 0, len(live)-len(block))
	insert := 0
	found := false
	for _, i := range live {
		current := e.elements[i]
		currentID := field[string](current, "id")
		if moving[currentID] {
			continue
		}
		inUnit := neighbor != "" &&
			(currentID == neighbor || field[string](current, "containerId") == neighbor)
		if inUnit && (op.Direction == "forward" || !found) {
			insert = len(rest)
			if op.Direction == "forward" {
				insert++
			}
			found = true
		}
		rest = append(rest, current)
	}
	if op.Direction == "front" {
		insert = len(rest)
	}
	order := slices.Concat(rest[:insert], block, rest[insert:])
	changed := false
	for j, i := range live {
		before := field[string](e.elements[i], "id")
		after := field[string](order[j], "id")
		if before == after {
			continue
		}
		if _, err := e.checked(before); err != nil {
			return err
		}
		if _, err := e.checked(after); err != nil {
			return err
		}
		changed = true
	}
	if !changed {
		return nil
	}
	for j, i := range live {
		e.elements[i] = order[j]
	}
	for _, member := range block {
		// Preserve unrelated index fields and their tokens. The moved block
		// uses scene order until a consumer assigns it new fractional indices.
		if _, hasIndex := member["index"]; hasIndex {
			put(member, "index", nil)
		}
		e.mark(member)
	}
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
