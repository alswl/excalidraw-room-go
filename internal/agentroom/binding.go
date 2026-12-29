package agentroom

import (
	"encoding/json"
	"slices"
)

func (e *edit) rebind(op Operation) error {
	if (op.Op == "bind") != (op.Target != "") {
		return &Failure{"INVALID_INPUT"}
	}
	source, err := e.checked(op.ID)
	if err != nil {
		return err
	}
	if field[bool](source, "locked") {
		return &Failure{"INVALID_INPUT"}
	}
	if op.Slot == "container" {
		return e.rebindLabel(source, op.Target)
	}
	if (op.Slot != "start" && op.Slot != "end") || field[string](source, "type") != "arrow" {
		return &Failure{"INVALID_INPUT"}
	}
	key, other := "startBinding", "endBinding"
	if op.Slot == "end" {
		key, other = other, key
	}
	initial, opposite := boundID(source, key), boundID(source, other)
	if id := e.change.IDs[op.Target]; id != "" {
		op.Target = id
	}
	if op.Target != "" && op.Target == opposite {
		return &Failure{"INVALID_INPUT"}
	}
	ref := reference{field[string](source, "id"), "arrow"}
	if opposite != "" {
		target, err := e.checked(opposite)
		if err != nil {
			return err
		}
		if !bindable(target) || !hasReference(target, ref) {
			return &Failure{"CONFLICT"}
		}
	}
	if initial != "" {
		previous, err := e.checked(initial)
		if err != nil {
			return err
		}
		if !bindable(previous) || !hasReference(previous, ref) {
			return &Failure{"CONFLICT"}
		}
		// Both ends of an imported arrow can share one reverse reference.
		if initial != op.Target && initial != opposite {
			if err := e.unlink(previous, ref); err != nil {
				return err
			}
		}
	}
	if initial == op.Target {
		return nil
	}
	if op.Target == "" {
		put(source, key, nil)
	} else {
		target, err := e.checked(op.Target)
		if err != nil {
			return err
		}
		if !bindable(target) {
			return &Failure{"INVALID_INPUT"}
		}
		if err := e.link(target, ref); err != nil {
			return err
		}
		put(source, key, endpoint(target))
	}
	if err := e.routeArrow(source, [2]bool{op.Slot == "start", op.Slot == "end"}); err != nil {
		return err
	}
	e.mark(source)
	return nil
}

func (e *edit) rebindLabel(text Element, targetID string) error {
	if field[string](text, "type") != "text" {
		return &Failure{"INVALID_INPUT"}
	}
	if id := e.change.IDs[targetID]; id != "" {
		targetID = id
	}
	initial := field[string](text, "containerId")
	ref := reference{field[string](text, "id"), "text"}
	if initial != "" {
		old, err := e.checked(initial)
		if err != nil {
			return err
		}
		if !isContainer(old) || !hasReference(old, ref) {
			return &Failure{"CONFLICT"}
		}
		if initial == targetID {
			// An explicit rebind repairs older labels that predate inherited groups.
			groups, err := elementGroups(old)
			if err != nil {
				return err
			}
			if !slices.Equal(groups, field[[]string](text, "groupIds")) {
				put(text, "groupIds", groups)
				e.mark(text)
			}
			return nil
		}
		if err := e.unlink(old, ref); err != nil {
			return err
		}
	}
	if initial == targetID {
		return nil
	}
	if targetID == "" {
		put(text, "containerId", nil)
		put(text, "groupIds", []string{})
	} else {
		container, err := e.checked(targetID)
		if err != nil {
			return err
		}
		if !isContainer(container) {
			return &Failure{"INVALID_INPUT"}
		}
		if field[string](container, "type") == "arrow" {
			if _, err := arrowWorldPoints(container); err != nil {
				return err
			}
		}
		// Bound text is not a legal arrow target. Also verify the existing
		// container's label slot before adding the opposite reference.
		for _, other := range e.elements {
			if !liveElement(other) || field[string](other, "id") == ref.ID {
				continue
			}
			if field[string](other, "containerId") == targetID ||
				boundID(other, "startBinding") == ref.ID || boundID(other, "endBinding") == ref.ID {
				return &Failure{"CONFLICT"}
			}
		}
		frame, err := e.frameTarget(ref.ID, field[string](container, "frameId"))
		if err != nil {
			return err
		}
		if err := e.link(container, ref); err != nil {
			return err
		}
		groups, err := elementGroups(container)
		if err != nil {
			return err
		}
		put(text, "containerId", targetID)
		put(text, "groupIds", groups)
		put(text, "frameId", frame)
		centerText(text, container)
	}
	e.mark(text)
	return nil
}

func hasReference(element Element, ref reference) bool {
	var refs []reference
	if json.Unmarshal(element["boundElements"], &refs) != nil {
		return false
	}
	count := 0
	for _, current := range refs {
		if current.ID == ref.ID {
			if current.Type != ref.Type {
				return false
			}
			count++
		}
	}
	return count == 1
}

func (e *edit) link(element Element, ref reference) error {
	if field[bool](element, "locked") {
		return &Failure{"INVALID_INPUT"}
	}
	var refs []reference
	if raw, ok := element["boundElements"]; ok && json.Unmarshal(raw, &refs) != nil {
		return &Failure{"CONFLICT"}
	}
	for _, current := range refs {
		if current.ID == ref.ID || (current.Type == "text" && ref.Type == "text") {
			return &Failure{"CONFLICT"}
		}
	}
	if err := appendRef(element, ref); err != nil {
		return err
	}
	e.mark(element)
	return nil
}

func (e *edit) unlink(element Element, ref reference) error {
	if field[bool](element, "locked") {
		return &Failure{"INVALID_INPUT"}
	}
	if !hasReference(element, ref) {
		return &Failure{"CONFLICT"}
	}
	refs := field[[]json.RawMessage](element, "boundElements")
	refs = slices.DeleteFunc(refs, func(raw json.RawMessage) bool {
		var item reference
		return json.Unmarshal(raw, &item) == nil && item == ref
	})
	put(element, "boundElements", refs)
	e.mark(element)
	return nil
}
