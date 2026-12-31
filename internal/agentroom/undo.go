package agentroom

import (
	"maps"
	"slices"
)

type UndoRecord struct {
	Edits      []Edit            `json:"edits"`
	Depends    map[string]string `json:"dependencies"`
	CheckOrder bool              `json:"check_order,omitempty"`
	Order      string            `json:"order,omitempty"`
}

func (record UndoRecord) Draft(operation string, snapshot Snapshot) (Draft, []string, error) {
	draft := Draft{Operation: operation, Depends: maps.Clone(record.Depends), Edits: record.Edits, native: true, checkOrder: record.CheckOrder, undo: true}
	current := byID(snapshot.Elements)
	conflicts := staleDependencies(current, record.Depends)
	for key := range dependencyScope(current, plannedElements(current, record.Edits), record.Edits) {
		if !scopeContains(record.Depends, key) {
			conflicts = append(conflicts, key)
		}
	}
	if record.CheckOrder && record.Order != nativeOrderToken(current) {
		for _, change := range record.Edits {
			conflicts = append(conflicts, change.ID)
		}
	}
	slices.Sort(conflicts)
	if len(conflicts) > 0 {
		return draft, slices.Compact(conflicts), failure("CONFLICT")
	}
	draft.captureNativeScope(current)
	return draft, nil, nil
}
