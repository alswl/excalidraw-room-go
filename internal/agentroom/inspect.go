package agentroom

import (
	"math"
	"slices"
)

type Inspection struct {
	Element Element    `json:"element"`
	Token   string     `json:"token"`
	Bounds  [4]float64 `json:"bounds"`
	Asset   string     `json:"asset,omitempty"`
}

// Inspect selects scene elements in their existing layer order. A nil region
// reads one ID. Bounds describe geometry, excluding stroke and render padding.
func (d Document) Inspect(id string, region *[4]float64, includeDeleted bool) ([]Inspection, error) {
	elements, err := d.Elements()
	if err != nil {
		return nil, err
	}
	files := field[mapFiles](Element(d), "files")
	if region != nil {
		for _, number := range region {
			if math.IsNaN(number) || math.Abs(number) > 2e6 {
				return nil, &Failure{"INVALID_INPUT"}
			}
		}
		if region[0] > region[2] || region[1] > region[3] {
			return nil, &Failure{"INVALID_INPUT"}
		}
	}
	result := make([]Inspection, 0)
	assets := make(map[string]string)
	for _, element := range elements {
		if !matchesInspection(element, id, includeDeleted) {
			continue
		}
		bounds, err := geometryBounds(element)
		if err != nil {
			return nil, err
		}
		if region != nil && (bounds[0] > region[2] || bounds[1] > region[3] ||
			bounds[2] < region[0] || bounds[3] < region[1]) {
			continue
		}
		entry := Inspection{Element: element, Token: digest(element), Bounds: bounds}
		if field[string](element, "type") == "image" {
			fileID := field[string](element, "fileId")
			if _, ok := assets[fileID]; !ok {
				assets[fileID] = "embedded"
				if _, err := extractAsset(files, fileID); err != nil {
					assets[fileID] = "unavailable"
				}
			}
			entry.Asset = assets[fileID]
		}
		result = append(result, entry)
	}
	if id != "" && len(result) == 0 {
		return nil, &Failure{"RESOURCE_UNAVAILABLE"}
	}
	return result, nil
}

func matchesInspection(element Element, id string, includeDeleted bool) bool {
	return (id == "" || field[string](element, "id") == id) && (includeDeleted || liveElement(element))
}

// LegacyInspection keeps the raw element even when its bounds cannot be
// calculated using the supported geometry.
type LegacyInspection struct {
	Element Element     `json:"element"`
	Token   string      `json:"token"`
	Bounds  *[4]float64 `json:"bounds,omitempty"`
	Asset   string      `json:"asset,omitempty"`
}

func (o LegacyObservation) InspectID(id string, includeDeleted bool) (LegacyInspection, error) {
	if id == "" {
		return LegacyInspection{}, &Failure{"INVALID_INPUT"}
	}
	elements, err := o.Document.Elements()
	if err != nil {
		return LegacyInspection{}, err
	}
	for _, element := range elements {
		if !matchesInspection(element, id, includeDeleted) {
			continue
		}
		entry := LegacyInspection{Element: element, Token: digest(element)}
		if box, err := geometryBounds(element); err == nil && !slices.ContainsFunc(box[:], func(value float64) bool {
			return math.IsNaN(value) || math.IsInf(value, 0)
		}) {
			entry.Bounds = &box
		}
		if field[string](element, "type") == "image" {
			entry.Asset = "unavailable"
		}
		return entry, nil
	}
	return LegacyInspection{}, &Failure{"RESOURCE_UNAVAILABLE"}
}

func geometryBounds(element Element) ([4]float64, error) {
	x, y := field[float64](element, "x"), field[float64](element, "y")
	w, h := field[float64](element, "width"), field[float64](element, "height")
	s, c := math.Sincos(field[float64](element, "angle"))
	cx, cy := x+w/2, y+h/2
	switch field[string](element, "type") {
	case "ellipse":
		dx, dy := math.Hypot(w*c/2, h*s/2), math.Hypot(w*s/2, h*c/2)
		return [4]float64{cx - dx, cy - dy, cx + dx, cy + dy}, nil
	case "diamond":
		dx, dy := max(math.Abs(w*c), math.Abs(h*s))/2, max(math.Abs(w*s), math.Abs(h*c))/2
		return [4]float64{cx - dx, cy - dy, cx + dx, cy + dy}, nil
	default:
		points, err := elementOutline(element)
		if err != nil {
			return [4]float64{}, err
		}
		minX, minY, maxX, maxY := bounds(points)
		return [4]float64{minX, minY, maxX, maxY}, nil
	}
}
