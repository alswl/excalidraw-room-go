package agentroom

import (
	"maps"
)

func (e *edit) copy(room string, op Operation) error {
	if len(op.Members) == 0 || !requestPattern.MatchString(op.ID) || e.change.Copies[op.ID] != nil {
		return &Failure{"INVALID_INPUT"}
	}
	dx, dy := 20.0, 20.0
	if op.X != nil || op.Y != nil {
		if !position(op.X, op.Y) {
			return &Failure{"INVALID_INPUT"}
		}
		dx, dy = *op.X, *op.Y
	}
	selected := make(map[string]bool, len(op.Members))
	for _, member := range op.Members {
		element, err := e.checked(member)
		if err != nil {
			return err
		}
		id := field[string](element, "id")
		if selected[id] {
			return &Failure{"INVALID_INPUT"}
		}
		selected[id] = true
	}
	if len(e.elements)+len(selected) > maxElements {
		return &Failure{"LIMIT_EXCEEDED"}
	}
	change := Change{
		IDs: make(map[string]string), GroupIDs: make(map[string]string),
		FileIDs: make(map[string]string),
	}
	reserved := make(map[string]bool, len(e.index))
	for id := range e.index {
		reserved[id] = true
	}
	groupNames := groupIDs(e.elements)
	groups := make(map[string]bool, len(groupNames))
	for _, id := range groupNames {
		groups[id] = true
	}
	for id := range e.files {
		change.FileIDs[id] = id
	}
	seed := e.batch.ID + "/" + op.ID
	ordered := make([]Element, 0, len(selected))
	for _, element := range e.elements {
		id := field[string](element, "id")
		if !selected[id] {
			continue
		}
		ordered = append(ordered, element)
		change.IDs[id] = freshID(room, seed, "copy", id, reserved)
		for _, group := range field[[]string](element, "groupIds") {
			if change.GroupIDs[group] == "" {
				change.GroupIDs[group] = freshID(room, seed, "copy-group", group, groups)
			}
		}
	}
	for _, original := range ordered {
		copy := maps.Clone(original)
		if err := remapElement(copy, change, true); err != nil {
			return err
		}
		x, y := field[float64](copy, "x")+dx, field[float64](copy, "y")+dy
		if !position(&x, &y) {
			return &Failure{"INVALID_INPUT"}
		}
		put(copy, "x", x)
		put(copy, "y", y)
		put(copy, "version", 0)
		put(copy, "index", nil)
		put(copy, "locked", false)
		e.elements = append(e.elements, copy)
		e.index[field[string](copy, "id")] = copy
		e.mark(copy)
	}
	if e.change.Copies == nil {
		e.change.Copies = make(map[string]map[string]string)
	}
	e.change.Copies[op.ID] = change.IDs
	return nil
}
