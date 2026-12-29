package agentroom

import "encoding/json"

// translateFrames expands the selection before moving anything. An arrow whose
// whole binding moves keeps its local route. A crossing arrow is routed once
// against the final positions of its endpoints.
func (e *edit) translateFrames(selection []Element, dx, dy float64) error {
	moving := make(map[string]Element, len(selection))
	var frames []string
	include := func(element Element) {
		id := field[string](element, "id")
		if moving[id] == nil && frameElement(element) {
			frames = append(frames, id)
		}
		moving[id] = element
	}
	children := make(map[string][]Element)
	for _, element := range e.elements {
		if parent := field[string](element, "frameId"); parent != "" && liveElement(element) {
			children[parent] = append(children[parent], element)
		}
	}
	for _, element := range selection {
		include(element)
	}
	for i := 0; i < len(frames); i++ {
		for _, child := range children[frames[i]] {
			include(child)
		}
	}

	routes := make(map[string][2]bool)
	for _, element := range e.elements {
		if !liveElement(element) {
			continue
		}
		id := field[string](element, "id")
		start, end := boundID(element, bindingKeys[0]), boundID(element, bindingKeys[1])
		moves := [2]bool{moving[start] != nil, moving[end] != nil}
		selected := moving[id] != nil
		if !moves[0] && !moves[1] && (!selected || field[string](element, "type") != "arrow") {
			continue
		}
		if err := e.checkTranslatedArrow(element); err != nil {
			return err
		}
		switch {
		case (moves[0] && moves[1]) || (selected && (start == "" || moves[0]) && (end == "" || moves[1])):
			include(element)
		case moves[0] || moves[1]:
			delete(moving, id)
			routes[id] = moves
		default:
			return &Failure{"CONFLICT"}
		}
	}

	followingLabels := make(map[string]bool)
	labelOwners := make(map[string]bool)
	for _, label := range e.elements {
		if !liveElement(label) {
			continue
		}
		id, container := field[string](label, "id"), field[string](label, "containerId")
		if container == "" || (moving[id] == nil && moving[container] == nil && routes[container] == [2]bool{}) {
			continue
		}
		if labelOwners[container] || field[string](label, "type") != "text" ||
			!hasReference(e.index[container], reference{id, "text"}) {
			return &Failure{"CONFLICT"}
		}
		labelOwners[container] = true
		if routes[container] != [2]bool{} {
			followingLabels[id] = true
			delete(moving, id)
		} else if moving[container] != nil {
			include(label)
		} else {
			return &Failure{"CONFLICT"}
		}
	}

	for _, element := range e.elements {
		id := field[string](element, "id")
		if moving[id] == nil && routes[id] == [2]bool{} && !followingLabels[id] {
			continue
		}
		if len(children[id]) != 0 && !frameElement(element) {
			return &Failure{"CONFLICT"}
		}
		if err := e.checkTranslatedElement(element); err != nil {
			return err
		}
		if moving[id] != nil {
			if err := translateOrigin(element, dx, dy); err != nil {
				return err
			}
			e.mark(element)
		}
	}
	for _, element := range e.elements {
		id := field[string](element, "id")
		if route, ok := routes[id]; ok {
			if err := e.routeArrow(element, route); err != nil {
				return err
			}
			e.mark(element)
		}
	}
	for id := range followingLabels {
		x, y := field[float64](e.index[id], "x"), field[float64](e.index[id], "y")
		if !position(&x, &y) {
			return &Failure{"LIMIT_EXCEEDED"}
		}
	}
	if e.change.translatedFrames == nil {
		e.change.translatedFrames = make(map[string]bool)
	}
	for _, id := range frames {
		e.change.translatedFrames[id] = true
	}
	return nil
}

func (e *edit) checkTranslatedArrow(arrow Element) error {
	if _, err := arrowWorldPoints(arrow); err != nil {
		return err
	}
	id := field[string](arrow, "id")
	for _, key := range bindingKeys {
		var binding Element
		if raw := arrow[key]; len(raw) != 0 && json.Unmarshal(raw, &binding) != nil {
			return &Failure{"INVALID_INPUT"}
		}
		if binding == nil {
			continue
		}
		target, err := e.checked(field[string](binding, "elementId"))
		if err != nil {
			return err
		}
		if !bindable(target) || !hasReference(target, reference{id, "arrow"}) {
			return &Failure{"CONFLICT"}
		}
	}
	return nil
}

func (e *edit) checkTranslatedElement(element Element) error {
	id := field[string](element, "id")
	if _, err := e.checked(id); err != nil {
		return err
	}
	if field[bool](element, "locked") {
		return &Failure{"INVALID_INPUT"}
	}
	if _, err := e.frameTarget(id, field[string](element, "frameId")); err != nil {
		return err
	}
	var refs []reference
	if raw := element["boundElements"]; len(raw) != 0 && json.Unmarshal(raw, &refs) != nil {
		return &Failure{"INVALID_INPUT"}
	}
	seen := make(map[string]bool, len(refs))
	for _, ref := range refs {
		target, err := e.checked(ref.ID)
		if err != nil {
			return err
		}
		if seen[ref.ID] || field[string](target, "type") != ref.Type {
			return &Failure{"CONFLICT"}
		}
		seen[ref.ID] = true
		switch ref.Type {
		case "text":
			if field[string](target, "containerId") != id || field[bool](target, "locked") {
				return &Failure{"CONFLICT"}
			}
		case "arrow":
			if boundID(target, bindingKeys[0]) != id && boundID(target, bindingKeys[1]) != id {
				return &Failure{"CONFLICT"}
			}
		default:
			return &Failure{"CONFLICT"}
		}
	}
	return nil
}

func translateOrigin(element Element, dx, dy float64) error {
	var oldX, oldY *float64
	if json.Unmarshal(element["x"], &oldX) != nil || json.Unmarshal(element["y"], &oldY) != nil || !position(oldX, oldY) {
		return &Failure{"INVALID_INPUT"}
	}
	x, y := *oldX+dx, *oldY+dy
	if !position(&x, &y) {
		return &Failure{"LIMIT_EXCEEDED"}
	}
	if kind := field[string](element, "type"); kind == "arrow" || kind == "line" || kind == "freedraw" {
		points, err := worldPath(element)
		if err != nil {
			return err
		}
		for _, p := range points {
			px, py := p[0]+dx, p[1]+dy
			if !position(&px, &py) {
				return &Failure{"LIMIT_EXCEEDED"}
			}
		}
	}
	put(element, "x", x)
	put(element, "y", y)
	return nil
}
