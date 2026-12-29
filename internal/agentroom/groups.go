package agentroom

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
)

func (e *edit) editGroup(op Operation) error {
	group := op.ID
	if alias := e.change.IDs[group]; alias != "" {
		group = alias
	}
	if len(op.Members) == 0 {
		return &Failure{"INVALID_INPUT"}
	}
	selected := make(map[string]bool, len(op.Members))
	for _, member := range op.Members {
		element, err := e.checked(member)
		if err != nil {
			return err
		}
		id := field[string](element, "id")
		if selected[id] || !slices.Contains(field[[]string](element, "groupIds"), group) {
			return &Failure{"CONFLICT"}
		}
		selected[id] = true
	}
	// Older callers list the roots only. Labels in the same group are part
	// of the selected container's closure and still require their own token.
	for _, label := range e.elements {
		container := field[string](label, "containerId")
		if !liveElement(label) || !selected[container] ||
			!slices.Contains(field[[]string](label, "groupIds"), group) {
			continue
		}
		id := field[string](label, "id")
		if field[string](label, "type") != "text" || !hasReference(e.index[container], reference{id, "text"}) {
			return &Failure{"CONFLICT"}
		}
		if _, err := e.checked(id); err != nil {
			return err
		}
		selected[id] = true
	}
	members := make([]Element, 0, len(selected))
	for _, element := range e.elements {
		if !liveElement(element) {
			continue
		}
		id := field[string](element, "id")
		if slices.Contains(field[[]string](element, "groupIds"), group) && !selected[id] {
			return &Failure{"CONFLICT"}
		}
		if selected[id] {
			if field[bool](element, "locked") {
				return &Failure{"INVALID_INPUT"}
			}
			if container := field[string](element, "containerId"); container != "" && !selected[container] {
				return &Failure{"CONFLICT"}
			}
			members = append(members, element)
		}
	}
	if op.Op == "group-layer" {
		return e.layerGroup(op.Direction, group, members, selected)
	}
	return e.transformGroup(op, members, selected)
}

type groupTransform struct {
	x, y, cx, cy, scale, angle float64
}

func (t groupTransform) point(x, y float64) (float64, float64) {
	x, y = (x-t.cx)*t.scale, (y-t.cy)*t.scale
	s, c := math.Sincos(t.angle)
	return t.cx + x*c - y*s + t.x, t.cy + x*s + y*c + t.y
}

func (e *edit) transformGroup(op Operation, members []Element, selected map[string]bool) error {
	t := groupTransform{scale: 1}
	switch op.Op {
	case "group-move":
		if !position(op.X, op.Y) {
			return &Failure{"INVALID_INPUT"}
		}
		if slices.ContainsFunc(members, frameElement) {
			return e.translateFrames(members, *op.X, *op.Y)
		}
		t.x, t.y = *op.X, *op.Y
	case "group-resize":
		if op.Scale == nil || *op.Scale <= 0 || *op.Scale > 100 {
			return &Failure{"INVALID_INPUT"}
		}
		t.scale = *op.Scale
	case "group-rotate":
		if op.Angle == nil || math.Abs(*op.Angle) > 2*math.Pi {
			return &Failure{"INVALID_INPUT"}
		}
		t.angle = *op.Angle
	}
	if op.Op != "group-move" {
		if op.X != nil || op.Y != nil {
			if !position(op.X, op.Y) {
				return &Failure{"INVALID_INPUT"}
			}
			t.cx, t.cy = *op.X, *op.Y
		} else {
			box, err := groupBox(members)
			if err != nil {
				return err
			}
			t.cx, t.cy = (box[0]+box[2])/2, (box[1]+box[3])/2
		}
	}
	for _, member := range members {
		if field[string](member, "containerId") != "" {
			continue
		}
		if err := transformMember(member, t); err != nil {
			return err
		}
		e.mark(member)
	}
	if t.scale != 1 {
		for _, element := range e.elements {
			if !liveElement(element) || !selected[field[string](element, "containerId")] {
				continue
			}
			label, err := e.checked(field[string](element, "id"))
			if err != nil {
				return err
			}
			if field[bool](label, "locked") || field[string](label, "type") != "text" {
				return &Failure{"INVALID_INPUT"}
			}
			if err := scaleText(label, t.scale); err != nil {
				return err
			}
			w, h := field[float64](label, "width")*t.scale, field[float64](label, "height")*t.scale
			if !dimensions(w, h) {
				return &Failure{"LIMIT_EXCEEDED"}
			}
			put(label, "width", w)
			put(label, "height", h)
			e.mark(label)
		}
	}
	// Propagate geometry only after all selected members have moved, so
	// endpoints shared by two moved nodes see the complete new state.
	for _, member := range members {
		if field[string](member, "type") == "arrow" {
			if err := e.redrawArrow(member); err != nil {
				return err
			}
		} else if err := e.updateBindings(member); err != nil {
			return err
		}
	}
	return nil
}

func scaleText(text Element, scale float64) error {
	size := field[float64](text, "fontSize")
	if size == 0 {
		size = 20
	}
	size *= scale
	if size < 1 || size > 512 {
		return &Failure{"LIMIT_EXCEEDED"}
	}
	put(text, "fontSize", size)
	return nil
}

func transformMember(element Element, t groupTransform) error {
	kind := field[string](element, "type")
	switch kind {
	case "arrow", "line", "freedraw":
		if kind == "arrow" && !straightArrow(element) {
			return &Failure{"INVALID_INPUT"}
		}
		points, err := worldPath(element)
		if err != nil {
			return err
		}
		for i, p := range points {
			points[i][0], points[i][1] = t.point(p[0], p[1])
			if !position(&points[i][0], &points[i][1]) {
				return &Failure{"LIMIT_EXCEEDED"}
			}
		}
		x, y := points[0][0], points[0][1]
		minX, minY, maxX, maxY := bounds(points)
		if maxX-minX > 1e6 || maxY-minY > 1e6 {
			return &Failure{"LIMIT_EXCEEDED"}
		}
		for i := range points {
			points[i][0] -= x
			points[i][1] -= y
		}
		put(element, "x", x)
		put(element, "y", y)
		put(element, "width", maxX-minX)
		put(element, "height", maxY-minY)
		put(element, "points", points)
		put(element, "angle", 0)
		put(element, "lastCommittedPoint", nil)
		return nil
	case "rectangle", "diamond", "ellipse", "image", "text", "frame", "magicframe":
	default:
		return &Failure{"INVALID_INPUT"}
	}
	if (kind == "frame" || kind == "magicframe") && t.angle != 0 {
		return &Failure{"INVALID_INPUT"}
	}
	oldW, oldH := field[float64](element, "width"), field[float64](element, "height")
	if !dimensions(oldW, oldH) {
		return &Failure{"INVALID_INPUT"}
	}
	cx, cy := center(element)
	cx, cy = t.point(cx, cy)
	w, h := oldW*t.scale, oldH*t.scale
	x, y := cx-w/2, cy-h/2
	if !position(&x, &y) || !dimensions(w, h) {
		return &Failure{"LIMIT_EXCEEDED"}
	}
	put(element, "x", x)
	put(element, "y", y)
	put(element, "width", w)
	put(element, "height", h)
	if t.angle != 0 {
		put(element, "angle", math.Remainder(field[float64](element, "angle")+t.angle, 2*math.Pi))
	}
	if kind == "text" && t.scale != 1 {
		return scaleText(element, t.scale)
	}
	return nil
}

func worldPath(element Element) ([][2]float64, error) {
	var points [][2]float64
	if json.Unmarshal(element["points"], &points) != nil || len(points) < 2 || len(points) > 4096 {
		return nil, &Failure{"INVALID_INPUT"}
	}
	minX, minY, maxX, maxY := bounds(points)
	x, y := field[float64](element, "x"), field[float64](element, "y")
	cx, cy := x+(minX+maxX)/2, y+(minY+maxY)/2
	s, c := math.Sincos(field[float64](element, "angle"))
	for i, p := range points {
		points[i] = rotatePoint(point{x + p[0], y + p[1]}, cx, cy, s, c)
	}
	return points, nil
}

func groupBox(members []Element) ([4]float64, error) {
	box := [4]float64{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
	for _, element := range members {
		bounds, err := geometryBounds(element)
		if err != nil {
			return box, err
		}
		box = [4]float64{min(box[0], bounds[0]), min(box[1], bounds[1]), max(box[2], bounds[2]), max(box[3], bounds[3])}
	}
	return box, nil
}

func elementOutline(element Element) ([][2]float64, error) {
	switch field[string](element, "type") {
	case "arrow", "line", "freedraw":
		return worldPath(element)
	}
	x, y := field[float64](element, "x"), field[float64](element, "y")
	w, h := field[float64](element, "width"), field[float64](element, "height")
	s, c := math.Sincos(field[float64](element, "angle"))
	points := make([][2]float64, 0, 4)
	for _, p := range rectangle(x, y, w, h) {
		points = append(points, rotatePoint(p, x+w/2, y+h/2, s, c))
	}
	return points, nil
}

func (e *edit) layerGroup(direction, group string, members []Element, selected map[string]bool) error {
	// A nested subgroup may reorder only against siblings inside its
	// immediate parent. Different parents would make the move ambiguous.
	parent := parentGroup(members[0], group)
	for _, member := range members[1:] {
		if parentGroup(member, group) != parent {
			return &Failure{"CONFLICT"}
		}
	}
	var positions []int
	var order, block, rest []Element
	first, last := -1, -1
	for i, element := range e.elements {
		if !liveElement(element) {
			continue
		}
		id := field[string](element, "id")
		anchor := element
		if container := field[string](element, "containerId"); container != "" {
			anchor = e.index[container]
			id = container
		}
		if parent != "" && !slices.Contains(field[[]string](anchor, "groupIds"), parent) {
			continue
		}
		positions = append(positions, i)
		order = append(order, element)
		if selected[id] {
			if first < 0 {
				first = len(rest)
			}
			last = len(rest)
			block = append(block, element)
		} else {
			rest = append(rest, element)
		}
	}
	if len(block) == 0 {
		return &Failure{"CONFLICT"}
	}
	target := 0
	switch direction {
	case "back":
	case "front":
		target = len(rest)
	case "backward":
		target = first
		if first > 0 {
			target--
			neighbor := e.layerPeer(rest[target], parent)
			for target > 0 && e.layerPeer(rest[target-1], parent) == neighbor {
				target--
			}
		}
	case "forward":
		target = last
		if last < len(rest) {
			neighbor := e.layerPeer(rest[target], parent)
			target++
			for target < len(rest) && e.layerPeer(rest[target], parent) == neighbor {
				target++
			}
		}
	default:
		return &Failure{"INVALID_INPUT"}
	}
	next := slices.Concat(rest[:target], block, rest[target:])
	for i, element := range next {
		id, oldID := field[string](element, "id"), field[string](order[i], "id")
		if id == oldID {
			continue
		}
		if _, err := e.checked(id); err != nil {
			return err
		}
		if _, err := e.checked(oldID); err != nil {
			return err
		}
		if selected[id] || selected[field[string](element, "containerId")] {
			if field[bool](element, "locked") {
				return &Failure{"INVALID_INPUT"}
			}
			e.mark(element)
		}
	}
	// Capture all original slot indices before replacing any element index.
	indices := make([]json.RawMessage, len(order))
	for i, element := range order {
		indices[i] = element["index"]
	}
	for i, position := range positions {
		element := next[i]
		if !bytes.Equal(element["index"], indices[i]) {
			if field[bool](element, "locked") {
				return &Failure{"INVALID_INPUT"}
			}
			if indices[i] == nil {
				delete(element, "index")
			} else {
				element["index"] = indices[i]
			}
			e.mark(element)
		}
		e.elements[position] = element
	}
	return nil
}

func parentGroup(element Element, group string) string {
	groups := field[[]string](element, "groupIds")
	if i := slices.Index(groups, group); i >= 0 && i+1 < len(groups) {
		return groups[i+1]
	}
	return ""
}

func (e *edit) layerPeer(element Element, parent string) string {
	if id := field[string](element, "containerId"); id != "" {
		element = e.index[id]
	}
	groups := field[[]string](element, "groupIds")
	i := len(groups)
	if parent != "" {
		i = slices.Index(groups, parent)
	}
	if i > 0 {
		return "group:" + groups[i-1]
	}
	return "element:" + field[string](element, "id")
}
