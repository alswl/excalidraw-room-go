package agentroom

import (
	"encoding/json"
	"math"
	"slices"
)

const routeEpsilon = 1e-6

var bindingKeys = [2]string{"startBinding", "endBinding"}

func initializeArrow(arrow, start, end Element) error {
	points, gaps, err := straightRoute(start, end, [2]float64{4, 4})
	if err != nil {
		return err
	}
	for i, node := range []Element{start, end} {
		binding := endpoint(node)
		binding["gap"] = gaps[i]
		put(arrow, bindingKeys[i], binding)
	}
	return writeArrowRoute(arrow, points, nil)
}

func straightRoute(start, end Element, preferred [2]float64) ([]point, [2]float64, error) {
	a, b := centerPoint(start), centerPoint(end)
	u, ok := unit(subtract(b, a))
	if !ok {
		return nil, [2]float64{}, &Failure{"CONFLICT"}
	}
	a = onOutline(start, u)
	b = onOutline(end, scale(u, -1))
	span := dot(subtract(b, a), u)
	if span <= routeEpsilon {
		return nil, [2]float64{}, &Failure{"CONFLICT"}
	}
	gaps := [2]float64{min(preferred[0], span/3), min(preferred[1], span/3)}
	return []point{add(a, scale(u, gaps[0])), subtract(b, scale(u, gaps[1]))}, gaps, nil
}

func (e *edit) refreshArrow(arrow Element, moved string) error {
	changes := [2]bool{boundID(arrow, bindingKeys[0]) == moved, boundID(arrow, bindingKeys[1]) == moved}
	if !changes[0] && !changes[1] {
		return &Failure{"CONFLICT"}
	}
	return e.routeArrow(arrow, changes)
}

func (e *edit) redrawArrow(arrow Element) error {
	return e.routeArrow(arrow, [2]bool{true, true})
}

func (e *edit) routeArrow(arrow Element, changes [2]bool) error {
	old, err := arrowWorldPoints(arrow)
	if err != nil {
		return err
	}
	if field[bool](arrow, "startIsSpecial") || field[bool](arrow, "endIsSpecial") {
		return &Failure{"CONFLICT"}
	}
	next := slices.Clone(old)
	var targets [2]Element
	var bindings [2]Element
	gaps := [2]float64{4, 4}
	for i, key := range bindingKeys {
		if len(arrow[key]) == 0 {
			continue
		}
		if json.Unmarshal(arrow[key], &bindings[i]) != nil {
			return &Failure{"INVALID_INPUT"}
		}
		if bindings[i] == nil {
			continue
		}
		id := field[string](bindings[i], "elementId")
		target, err := e.checked(id)
		if err != nil {
			return err
		}
		if !bindable(target) || !hasReference(target, reference{field[string](arrow, "id"), "arrow"}) {
			return &Failure{"CONFLICT"}
		}
		targets[i] = target
		gaps[i] = max(4, field[float64](bindings[i], "gap"))
	}
	elbow := field[bool](arrow, "elbowed")
	if elbow && !orthogonalRoute(old) {
		return &Failure{"CONFLICT"}
	}
	if len(old) == 2 && targets[0] != nil && targets[1] != nil {
		next, gaps, err = straightRoute(targets[0], targets[1], gaps)
		if err != nil {
			return err
		}
		changes = [2]bool{true, true}
		if elbow {
			for i, node := range targets {
				out, _ := unit(subtract(next[1-i], next[i]))
				setFixedPoint(bindings[i], node, subtract(next[i], scale(out, gaps[i])))
			}
		}
	} else {
		for i, target := range targets {
			if target == nil || !changes[i] {
				continue
			}
			end, guide := 0, 1
			if i == 1 {
				end, guide = len(old)-1, len(old)-2
			}
			out, ok := unit(subtract(old[guide], old[end]))
			if !ok {
				return &Failure{"CONFLICT"}
			}
			if !elbow {
				out, ok = unit(subtract(next[guide], centerPoint(target)))
				if !ok {
					return &Failure{"CONFLICT"}
				}
			}
			boundary := onOutline(target, out)
			if elbow {
				if raw := bindings[i]["fixedPoint"]; len(raw) != 0 && string(raw) != "null" {
					var fixed []float64
					if json.Unmarshal(raw, &fixed) != nil || len(fixed) != 2 ||
						fixed[0] < -routeEpsilon || fixed[0] > 1+routeEpsilon ||
						fixed[1] < -routeEpsilon || fixed[1] > 1+routeEpsilon {
						return &Failure{"INVALID_INPUT"}
					}
					w, h := field[float64](target, "width"), field[float64](target, "height")
					local := point{(fixed[0] - .5) * w, (fixed[1] - .5) * h}
					ray, ok := unit(rotate(local, field[float64](target, "angle")))
					if !ok || dot(ray, out) <= routeEpsilon {
						return &Failure{"CONFLICT"}
					}
					boundary = onOutline(target, ray)
				}
				setFixedPoint(bindings[i], target, boundary)
			}
			span := dot(subtract(next[guide], boundary), out)
			if span <= routeEpsilon {
				return &Failure{"CONFLICT"}
			}
			gaps[i] = min(gaps[i], span/3)
			next[end] = add(boundary, scale(out, gaps[i]))
			if elbow && len(old) > 2 {
				// Keep the original segment heading and slide the neighboring
				// corner only perpendicular to that heading.
				perpendicular := point{-out[1], out[0]}
				next[guide] = add(next[guide], scale(perpendicular, dot(subtract(next[end], next[guide]), perpendicular)))
			}
		}
	}
	for i := 1; i < len(next); i++ {
		v, ok := unit(subtract(next[i], next[i-1]))
		if !ok {
			return &Failure{"CONFLICT"}
		}
		if elbow || len(next) > 2 {
			u, ok := unit(subtract(old[i], old[i-1]))
			if !ok || dot(u, v) <= routeEpsilon || (elbow && dot(u, v) < 1-routeEpsilon) {
				return &Failure{"CONFLICT"}
			}
		}
	}
	for _, target := range targets {
		if target != nil && !frameElement(target) && routeEntersNode(next, target) {
			return &Failure{"CONFLICT"}
		}
	}
	fixed, err := preservedSegments(arrow, old, next)
	if err != nil {
		return err
	}
	if err := writeArrowRoute(arrow, next, fixed); err != nil {
		return err
	}
	for i, binding := range bindings {
		if binding != nil && changes[i] {
			put(binding, "gap", gaps[i])
			put(arrow, bindingKeys[i], binding)
		}
	}
	return e.updateLabels(arrow)
}

func arrowWorldPoints(arrow Element) ([]point, error) {
	if field[string](arrow, "type") != "arrow" {
		return nil, &Failure{"INVALID_INPUT"}
	}
	for _, key := range []string{"x", "y", "angle"} {
		var value float64
		if raw := arrow[key]; len(raw) != 0 && (json.Unmarshal(raw, &value) != nil || math.Abs(value) > 1e6) {
			return nil, &Failure{"INVALID_INPUT"}
		}
	}
	var local [][]float64
	if json.Unmarshal(arrow["points"], &local) != nil || len(local) < 2 || len(local) > 4096 {
		return nil, &Failure{"INVALID_INPUT"}
	}
	for _, p := range local {
		if len(p) != 2 || math.Abs(p[0]) > 2e6 || math.Abs(p[1]) > 2e6 {
			return nil, &Failure{"INVALID_INPUT"}
		}
	}
	// Reuse the same rotation pivot as rendering and region queries.
	path, err := worldPath(arrow)
	if err != nil {
		return nil, err
	}
	points := make([]point, len(path))
	for i, p := range path {
		points[i] = p
	}
	return points, nil
}

func orthogonalRoute(points []point) bool {
	first, ok := unit(subtract(points[1], points[0]))
	if !ok {
		return false
	}
	for i := 2; i < len(points); i++ {
		direction, ok := unit(subtract(points[i], points[i-1]))
		angle := math.Abs(dot(first, direction))
		if !ok || (angle > routeEpsilon && angle < 1-routeEpsilon) {
			return false
		}
	}
	return true
}

func preservedSegments(arrow Element, old, next []point) ([]Element, error) {
	var fixed []Element
	raw := arrow["fixedSegments"]
	if len(raw) == 0 {
		return nil, nil
	}
	if json.Unmarshal(raw, &fixed) != nil {
		return nil, &Failure{"INVALID_INPUT"}
	}
	local := field[[]point](arrow, "points")
	seen := make(map[int]bool)
	for _, segment := range fixed {
		i := field[int](segment, "index")
		if i <= 0 || i >= len(old) || seen[i] ||
			!samePoint(field[point](segment, "start"), local[i-1]) ||
			!samePoint(field[point](segment, "end"), local[i]) {
			return nil, &Failure{"INVALID_INPUT"}
		}
		if !samePoint(old[i-1], next[i-1]) || !samePoint(old[i], next[i]) {
			return nil, &Failure{"CONFLICT"}
		}
		seen[i] = true
	}
	return fixed, nil
}

func writeArrowRoute(arrow Element, points []point, fixed []Element) error {
	angle := field[float64](arrow, "angle")
	local := make([]point, len(points))
	for i, p := range points {
		local[i] = rotate(subtract(p, points[0]), -angle)
	}
	minX, minY, maxX, maxY := bounds(local)
	pivot := point{(minX + maxX) / 2, (minY + maxY) / 2}
	origin := subtract(add(points[0], rotate(pivot, angle)), pivot)
	for _, p := range points {
		if !position(&p[0], &p[1]) {
			return &Failure{"LIMIT_EXCEEDED"}
		}
	}
	if !position(&origin[0], &origin[1]) || maxX-minX > 1e6 || maxY-minY > 1e6 {
		return &Failure{"LIMIT_EXCEEDED"}
	}
	put(arrow, "x", origin[0])
	put(arrow, "y", origin[1])
	put(arrow, "width", maxX-minX)
	put(arrow, "height", maxY-minY)
	put(arrow, "points", local)
	if len(fixed) != 0 {
		for _, segment := range fixed {
			i := field[int](segment, "index")
			put(segment, "start", local[i-1])
			put(segment, "end", local[i])
		}
		put(arrow, "fixedSegments", fixed)
	}
	return nil
}

func onOutline(node Element, ray point) point {
	local := rotate(ray, -field[float64](node, "angle"))
	dx := math.Abs(local[0]) / (field[float64](node, "width") / 2)
	dy := math.Abs(local[1]) / (field[float64](node, "height") / 2)
	extent := max(dx, dy)
	switch field[string](node, "type") {
	case "diamond":
		extent = dx + dy
	case "ellipse":
		extent = math.Hypot(dx, dy)
	}
	return add(centerPoint(node), scale(ray, 1/extent))
}

func setFixedPoint(binding, node Element, boundary point) {
	local := rotate(subtract(boundary, centerPoint(node)), -field[float64](node, "angle"))
	normalized := point{
		.5 + local[0]/field[float64](node, "width"),
		.5 + local[1]/field[float64](node, "height"),
	}
	put(binding, "fixedPoint", normalized)
}

func routeEntersNode(points []point, node Element) bool {
	center := centerPoint(node)
	w, h := field[float64](node, "width")/2, field[float64](node, "height")/2
	angle, kind := field[float64](node, "angle"), field[string](node, "type")
	project := func(p point) point {
		p = rotate(subtract(p, center), -angle)
		p = point{p[0] / w, p[1] / h}
		if kind == "diamond" {
			return point{p[0] + p[1], p[0] - p[1]}
		}
		return p
	}
	a := project(points[0])
	for _, p := range points[1:] {
		b := project(p)
		if segmentEntersOutline(a, b, kind == "ellipse") {
			return true
		}
		a = b
	}
	return false
}

func segmentEntersOutline(a, b point, ellipse bool) bool {
	// Project against a slightly inset unit outline so tangency is valid.
	const edge = 1 - routeEpsilon
	d := subtract(b, a)
	if ellipse {
		n := dot(d, d)
		if n > 0 {
			a = add(a, scale(d, min(1, max(0, -dot(a, d)/n))))
		}
		return dot(a, a) < edge*edge
	}
	low, high := 0.0, 1.0
	for axis := range 2 {
		if d[axis] == 0 {
			if math.Abs(a[axis]) >= edge {
				return false
			}
			continue
		}
		start, end := (-edge-a[axis])/d[axis], (edge-a[axis])/d[axis]
		low, high = max(low, min(start, end)), min(high, max(start, end))
	}
	return low < high
}

func routeMidpoint(points []point) point {
	total := 0.0
	for i := 1; i < len(points); i++ {
		d := subtract(points[i], points[i-1])
		total += math.Hypot(d[0], d[1])
	}
	remaining := total / 2
	for i := 1; i < len(points); i++ {
		d := subtract(points[i], points[i-1])
		n := math.Hypot(d[0], d[1])
		if n > 0 && remaining <= n {
			return add(points[i-1], scale(d, remaining/n))
		}
		remaining -= n
	}
	return points[0]
}

func centerPoint(e Element) point {
	x, y := center(e)
	return point{x, y}
}

func unit(p point) (point, bool) {
	n := math.Hypot(p[0], p[1])
	if n <= routeEpsilon {
		return point{}, false
	}
	return scale(p, 1/n), true
}

func rotate(p point, angle float64) point {
	s, c := math.Sincos(angle)
	return point{p[0]*c - p[1]*s, p[0]*s + p[1]*c}
}

func subtract(a, b point) point      { return point{a[0] - b[0], a[1] - b[1]} }
func add(a, b point) point           { return point{a[0] + b[0], a[1] + b[1]} }
func scale(a point, n float64) point { return point{a[0] * n, a[1] * n} }
func dot(a, b point) float64         { return a[0]*b[0] + a[1]*b[1] }
func samePoint(a, b point) bool {
	return math.Abs(a[0]-b[0]) <= routeEpsilon && math.Abs(a[1]-b[1]) <= routeEpsilon
}
