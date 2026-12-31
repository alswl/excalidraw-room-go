package agentroom

import (
	"context"
	"time"
)

type Effect struct {
	ID     string  `json:"id"`
	Token  string  `json:"expected_token"`
	Fields Element `json:"expected_fields"`
}

type ItemObservation struct {
	ID            string     `json:"id"`
	Expected      Element    `json:"expected_fields"`
	Actual        Element    `json:"observed_fields,omitempty"`
	ObservedToken string     `json:"observed_token,omitempty"`
	Satisfied     bool       `json:"satisfied"`
	Independent   bool       `json:"independent"`
	Gap           string     `json:"gap,omitempty"`
	At            *time.Time `json:"observed_at,omitempty"`
}

type Outcome struct {
	Code              string             `json:"code"`
	Operation         string             `json:"operation_id"`
	Sender            string             `json:"sender,omitempty"`
	RoomTag           string             `json:"room_tag,omitempty"`
	Observer          string             `json:"observer,omitempty"`
	Effects           []Effect           `json:"effects,omitempty"`
	Items             []ItemObservation  `json:"items,omitempty"`
	Conflicts         []string           `json:"conflict_ids,omitempty"`
	Frames            int                `json:"write_frames"`
	Gap               string             `json:"gap,omitempty"`
	IntentIDs         map[string]string  `json:"intent_ids,omitempty"`
	VerifiedBaseline  map[string]Element `json:"verified_baseline,omitempty"`
	Preserved         []IntentDifference `json:"preserved,omitempty"`
	ModelCalls        int                `json:"model_calls"`
	SemanticSatisfied *bool              `json:"semantic_satisfied,omitempty"`
	Undo              *UndoRecord        `json:"undo,omitempty"`
	Selection         *SelectionResult   `json:"selection,omitempty"`
}

func (s *Session) Readback(ctx context.Context, sent Outcome) (Outcome, error) {
	result := Outcome{Code: "UNCONFIRMED", Operation: sent.Operation, Sender: sent.Sender, RoomTag: sent.RoomTag}
	err := s.call(ctx, func(r *replica) error {
		result.Observer = r.snapshot.Connection
		if sent.RoomTag != roomTag(s.invite.room) || !operationPattern.MatchString(sent.Operation) ||
			len(sent.Effects) == 0 || sent.Sender == "" || sent.Frames != 1 {
			result.Gap = "No attributable native update."
			return nil
		}
		if !r.ready || result.Observer == "" || result.Observer == sent.Sender {
			result.Gap = "A separate online replica is required."
			return nil
		}
		all := true
		current := byID(r.elements)
		for _, expected := range sent.Effects {
			actual := current[expected.ID]
			row := ItemObservation{ID: expected.ID, Expected: expected.Fields}
			if actual == nil {
				row.Gap = "Element missing from current replica."
			} else {
				row.Actual = make(Element, len(expected.Fields))
				row.Satisfied = true
				for key, value := range expected.Fields {
					row.Actual[key] = actual[key]
					if key != "version" && key != "versionNonce" && key != "updated" {
						row.Satisfied = row.Satisfied && equalJSON(actual[key], value)
					}
				}
				row.ObservedToken = token(actual)
				w := r.witnesses[expected.ID]
				row.Independent = row.Satisfied && row.ObservedToken == expected.Token &&
					w.sender == sent.Sender && w.token == expected.Token
				if row.Independent {
					row.At = &w.at
				} else {
					row.Gap = "No matching update from the submitting connection."
				}
			}
			all = all && row.Independent
			result.Items = append(result.Items, row)
		}
		if all {
			result.Code = "OBSERVED"
			if len(sent.IntentIDs) > 0 {
				result.VerifiedBaseline = make(map[string]Element, len(sent.IntentIDs))
				for logical, key := range sent.IntentIDs {
					fields := intentFields(current, key)
					if fields == nil {
						result.Code = "UNCONFIRMED"
						result.Gap = "A requested baseline has missing or unsafe references."
						result.VerifiedBaseline = nil
						return nil
					}
					result.VerifiedBaseline[logical] = fields
				}
			}
		}
		return nil
	})
	return result, err
}
