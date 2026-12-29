package agentroom

import (
	"encoding/json"
	"maps"
)

func validateImportReferences(elements []Element, files map[string]json.RawMessage) error {
	index := indexElements(elements)
	for _, element := range elements {
		if raw, ok := element["isDeleted"]; ok {
			var deleted *bool
			if json.Unmarshal(raw, &deleted) != nil || deleted == nil {
				return &Failure{"INVALID_INPUT"}
			}
		}
	}
	parents := make(map[string]string)
	expected := make(map[string]map[string]string)
	addBinding := func(target, source, kind string) {
		if expected[target] == nil {
			expected[target] = make(map[string]string)
		}
		expected[target][source] = kind
	}
	labels := make(map[string]bool)
	for _, element := range elements {
		if field[bool](element, "isDeleted") {
			// Tombstones can retain historical links that no longer have a live
			// reciprocal binding. Live elements cannot reference tombstones.
			continue
		}
		id, kind := field[string](element, "id"), field[string](element, "type")
		if parent := field[string](element, "frameId"); parent != "" {
			target := index[parent]
			if !liveElement(target) || !frameElement(target) {
				return &Failure{"CONFLICT"}
			}
			parents[id] = parent
		}
		if container := field[string](element, "containerId"); container != "" {
			target := index[container]
			if kind != "text" || !liveElement(target) ||
				(!node(target) && field[string](target, "type") != "arrow") || labels[container] {
				return &Failure{"CONFLICT"}
			}
			labels[container] = true
			addBinding(container, id, "text")
		}
		for _, key := range []string{"startBinding", "endBinding"} {
			bound := boundID(element, key)
			if bound == "" {
				continue
			}
			if kind != "arrow" || !liveElement(index[bound]) || !importArrowTarget(index[bound]) {
				return &Failure{"CONFLICT"}
			}
			addBinding(bound, id, "arrow")
		}
		if kind != "image" && field[string](element, "fileId") != "" {
			return &Failure{"CONFLICT"}
		}
	}

	for _, element := range elements {
		if !liveElement(element) {
			continue
		}
		id := field[string](element, "id")
		actual := make(map[string]string)
		for _, ref := range field[[]reference](element, "boundElements") {
			if _, duplicate := actual[ref.ID]; duplicate {
				return &Failure{"CONFLICT"}
			}
			actual[ref.ID] = ref.Type
		}
		if !maps.Equal(actual, expected[id]) {
			return &Failure{"CONFLICT"}
		}
	}
	if !acyclicFrames(parents) {
		return &Failure{"CONFLICT"}
	}
	return validateImageResources(elements, files)
}

func liveElement(element Element) bool {
	return element != nil && !field[bool](element, "isDeleted")
}

func frameElement(element Element) bool {
	kind := field[string](element, "type")
	return kind == "frame" || kind == "magicframe"
}

// Use the pinned editor's binding types independently of the CLI's narrower
// geometry editing support for imported objects.
func importArrowTarget(element Element) bool {
	switch field[string](element, "type") {
	case "rectangle", "diamond", "ellipse", "image", "iframe", "embeddable", "frame", "magicframe":
		return true
	case "text":
		return field[string](element, "containerId") == ""
	default:
		return false
	}
}

func acyclicFrames(parents map[string]string) bool {
	const visiting, done = 1, 2
	state := make(map[string]int, len(parents))
	var visit func(string) bool
	visit = func(id string) bool {
		switch state[id] {
		case visiting:
			return false
		case done:
			return true
		}
		state[id] = visiting
		if parent := parents[id]; parent != "" && !visit(parent) {
			return false
		}
		state[id] = done
		return true
	}
	for id := range parents {
		if !visit(id) {
			return false
		}
	}
	return true
}
