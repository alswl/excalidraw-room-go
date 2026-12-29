package agentroom

import (
	"maps"
)

func (e *edit) copy(room string, op Operation) error {
	if len(op.Members) == 0 || !requestPattern.MatchString(op.ID) || e.change.Copies[op.ID] != nil ||
		(op.External != "" && op.External != "detach" && op.External != "retain") {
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
	if op.External == "retain" {
		for _, original := range ordered {
			copy := e.index[change.IDs[field[string](original, "id")]]
			if err := e.retainExternalReferences(original, copy, selected); err != nil {
				return err
			}
		}
	}
	if e.change.Copies == nil {
		e.change.Copies = make(map[string]map[string]string)
	}
	e.change.Copies[op.ID] = change.IDs
	return nil
}

func (e *edit) retainExternalReferences(original, copy Element, selected map[string]bool) error {
	oldID, copyID := field[string](original, "id"), field[string](copy, "id")
	if id := field[string](original, "frameId"); id != "" && !selected[id] {
		frame, err := e.frameTarget(copyID, id)
		if err != nil {
			return err
		}
		put(copy, "frameId", frame)
	}
	if id := field[string](original, "containerId"); id != "" && !selected[id] {
		// A valid text container already owns the original label.
		// Retaining this single-owner relationship would displace it.
		return &Failure{"CONFLICT"}
	}
	external := make(map[string]bool, 2)
	for _, key := range []string{"startBinding", "endBinding"} {
		id := boundID(original, key)
		if id == "" || selected[id] {
			continue
		}
		target, err := e.checked(id)
		if err != nil {
			return err
		}
		if !straightArrow(original) || !bindable(target) {
			return &Failure{"INVALID_INPUT"}
		}
		if !hasReference(target, reference{oldID, "arrow"}) {
			return &Failure{"CONFLICT"}
		}
		if !external[id] {
			if err := e.link(target, reference{copyID, "arrow"}); err != nil {
				return err
			}
			external[id] = true
		}
		copy[key] = original[key]
	}
	if len(external) != 0 {
		return e.redrawArrow(copy)
	}
	return nil
}
