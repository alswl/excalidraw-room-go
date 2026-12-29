package agentroom

import "math"

func dimensions(w, h float64) bool {
	return w > 0 && w <= 1e6 && h > 0 && h <= 1e6
}

func node(element Element) bool {
	switch field[string](element, "type") {
	case "rectangle", "diamond", "ellipse":
		return true
	}
	return false
}

func (e *edit) createShape(element Element, op Operation) error {
	if !position(op.X, op.Y) {
		return &Failure{"INVALID_INPUT"}
	}
	put(element, "x", *op.X)
	put(element, "y", *op.Y)
	switch op.Op {
	case "line", "polyline", "freedraw", "arrow":
		return createPath(element, op)
	case "image":
		if _, err := extractAsset(e.files, op.FileID); err != nil {
			return err
		}
		put(element, "fileId", op.FileID)
		put(element, "status", "saved")
		put(element, "scale", [2]int{1, 1})
		put(element, "crop", nil)
	case "frame":
		if op.Text != nil {
			if !validText(op.Text) {
				return &Failure{"INVALID_INPUT"}
			}
			put(element, "name", *op.Text)
		} else {
			put(element, "name", nil)
		}
	}
	if !dimensions(op.Width, op.Height) {
		return &Failure{"INVALID_INPUT"}
	}
	put(element, "width", op.Width)
	put(element, "height", op.Height)
	return nil
}

func createPath(element Element, op Operation) error {
	if len(op.Points) < 2 || len(op.Points) > 4096 ||
		((op.Op == "line" || op.Op == "arrow") && len(op.Points) != 2) {
		return &Failure{"INVALID_INPUT"}
	}
	points := make([][2]float64, len(op.Points))
	for i, point := range op.Points {
		if len(point) != 2 || !position(&point[0], &point[1]) {
			return &Failure{"INVALID_INPUT"}
		}
		points[i] = [2]float64{point[0], point[1]}
	}
	minX, minY, maxX, maxY := bounds(points)
	if maxX-minX > 1e6 || maxY-minY > 1e6 || (maxX == minX && maxY == minY) {
		return &Failure{"INVALID_INPUT"}
	}
	// The linear element origin is the first point, including for paths
	// that extend left or above it.
	x, y := *op.X+points[0][0], *op.Y+points[0][1]
	if !position(&x, &y) {
		return &Failure{"INVALID_INPUT"}
	}
	first := points[0]
	for i := range points {
		points[i][0] -= first[0]
		points[i][1] -= first[1]
	}
	put(element, "x", x)
	put(element, "y", y)
	put(element, "width", maxX-minX)
	put(element, "height", maxY-minY)
	put(element, "points", points)
	put(element, "lastCommittedPoint", nil)
	if op.Op == "freedraw" {
		if len(op.Pressures) != 0 && len(op.Pressures) != len(points) {
			return &Failure{"INVALID_INPUT"}
		}
		for _, pressure := range op.Pressures {
			if pressure < 0 || pressure > 1 {
				return &Failure{"INVALID_INPUT"}
			}
		}
		pressures := op.Pressures
		if pressures == nil {
			pressures = []float64{}
		}
		put(element, "pressures", pressures)
		put(element, "simulatePressure", len(pressures) == 0)
	} else {
		for _, key := range []string{"startBinding", "endBinding", "startArrowhead"} {
			put(element, key, nil)
		}
		if op.Op == "arrow" {
			put(element, "endArrowhead", "arrow")
			put(element, "elbowed", false)
		} else {
			put(element, "type", "line")
			put(element, "endArrowhead", nil)
		}
	}
	return nil
}

func bounds(points [][2]float64) (minX, minY, maxX, maxY float64) {
	minX, minY = points[0][0], points[0][1]
	maxX, maxY = minX, minY
	for _, point := range points[1:] {
		minX, minY = min(minX, point[0]), min(minY, point[1])
		maxX, maxY = max(maxX, point[0]), max(maxY, point[1])
	}
	return
}

func (e *edit) transform(element Element, op Operation) error {
	kind := field[string](element, "type")
	switch kind {
	case "rectangle", "diamond", "ellipse", "image", "frame", "freedraw":
	case "line", "arrow":
		if boundID(element, "startBinding") != "" || boundID(element, "endBinding") != "" {
			return &Failure{"INVALID_INPUT"}
		}
	case "text":
		if field[string](element, "containerId") != "" || op.Op == "resize" {
			return &Failure{"INVALID_INPUT"}
		}
	default:
		return &Failure{"INVALID_INPUT"}
	}
	switch op.Op {
	case "move":
		if !position(op.X, op.Y) {
			return &Failure{"INVALID_INPUT"}
		}
		put(element, "x", *op.X)
		put(element, "y", *op.Y)
	case "rotate":
		if op.Angle == nil || math.Abs(*op.Angle) > 2*math.Pi ||
			kind == "frame" || kind == "arrow" {
			return &Failure{"INVALID_INPUT"}
		}
		put(element, "angle", *op.Angle)
	case "resize":
		if kind == "arrow" {
			return &Failure{"INVALID_INPUT"}
		}
		if kind == "line" || kind == "freedraw" {
			if err := resizePath(element, op); err != nil {
				return err
			}
		} else if !dimensions(op.Width, op.Height) {
			return &Failure{"INVALID_INPUT"}
		}
		put(element, "width", op.Width)
		put(element, "height", op.Height)
	}
	if kind == "arrow" {
		return e.updateLabels(element)
	}
	return e.updateBindings(element)
}

func resizePath(element Element, op Operation) error {
	points := field[[][2]float64](element, "points")
	if len(points) < 2 || op.Width < 0 || op.Width > 1e6 || op.Height < 0 || op.Height > 1e6 ||
		(op.Width == 0 && op.Height == 0) {
		return &Failure{"INVALID_INPUT"}
	}
	minX, minY, maxX, maxY := bounds(points)
	oldW, oldH := maxX-minX, maxY-minY
	if (oldW == 0) != (op.Width == 0) || (oldH == 0) != (op.Height == 0) {
		return &Failure{"INVALID_INPUT"}
	}
	for i := range points {
		if oldW != 0 {
			points[i][0] *= op.Width / oldW
		}
		if oldH != 0 {
			points[i][1] *= op.Height / oldH
		}
	}
	put(element, "points", points)
	return nil
}

func boundID(element Element, key string) string {
	type binding struct {
		ElementID string `json:"elementId"`
	}
	return field[binding](element, key).ElementID
}

func (e *edit) refreshArrow(arrow Element, moved string) error {
	startID, endID := boundID(arrow, "startBinding"), boundID(arrow, "endBinding")
	if startID != moved && endID != moved {
		return &Failure{"INVALID_INPUT"}
	}
	return e.redrawArrow(arrow)
}

func straightArrow(arrow Element) bool {
	return field[string](arrow, "type") == "arrow" && !field[bool](arrow, "elbowed") &&
		field[float64](arrow, "angle") == 0 && len(field[[][2]float64](arrow, "points")) == 2
}

func (e *edit) redrawArrow(arrow Element) error {
	if !straightArrow(arrow) {
		return &Failure{"INVALID_INPUT"}
	}
	startID, endID := boundID(arrow, "startBinding"), boundID(arrow, "endBinding")
	points := field[[][2]float64](arrow, "points")
	x, y := field[float64](arrow, "x"), field[float64](arrow, "y")
	sx, sy := x+points[0][0], y+points[0][1]
	ex, ey := x+points[1][0], y+points[1][1]
	nodes := [2]Element{}
	for i, id := range []string{startID, endID} {
		if id == "" {
			continue
		}
		node, err := e.checked(id)
		if err != nil {
			return err
		}
		if !bindable(node) {
			return &Failure{"INVALID_INPUT"}
		}
		nodes[i] = node
	}
	switch {
	case nodes[0] != nil && nodes[1] != nil:
		arrowGeometry(arrow, nodes[0], nodes[1])
	case nodes[0] != nil:
		cx, cy := center(nodes[0])
		dx, dy := direction(ex-cx, ey-cy)
		sx, sy = anchor(nodes[0], dx, dy)
		putArrowPoints(arrow, sx, sy, ex, ey)
	case nodes[1] != nil:
		cx, cy := center(nodes[1])
		dx, dy := direction(sx-cx, sy-cy)
		ex, ey = anchor(nodes[1], dx, dy)
		putArrowPoints(arrow, sx, sy, ex, ey)
	}
	return e.updateLabels(arrow)
}

func direction(dx, dy float64) (float64, float64) {
	if dx == 0 && dy == 0 {
		return 1, 0
	}
	return dx, dy
}
