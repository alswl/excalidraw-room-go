package agentroom

import (
	"bytes"
	"encoding/json"
	"fmt"
)

type receiptOutcome struct {
	Receipt
	Outcome      []byte `json:"outcome,omitempty"`
	baseProposal string
}

func (i Invite) outcomeContext(r Receipt) []byte {
	return fmt.Appendf(i.context(r.Revision), "/outcome/%s/%s/%s", r.ID, r.Digest, r.Proposal)
}

func (i Invite) sealOutcome(input Commit, change Change) ([]byte, error) {
	return i.sealScopedOutcome("", input, change)
}

func (i Invite) scopedOutcomeContext(target string, r Receipt) []byte {
	context := i.outcomeContext(r)
	if target != "" {
		context = fmt.Appendf(context, "/browser-writer/%s", target)
	}
	return context
}

func (i Invite) sealScopedOutcome(target string, input Commit, change Change) ([]byte, error) {
	data, err := json.Marshal(change)
	if err != nil {
		return nil, err
	}
	aead, err := i.aead()
	if err != nil {
		return nil, err
	}
	r := Receipt{ID: input.ID, Digest: input.Digest, Revision: input.Revision, Proposal: input.proposal()}
	return aead.Seal(nil, nil, data, i.scopedOutcomeContext(target, r)), nil
}

func (i Invite) openOutcome(r receiptOutcome) (Change, error) {
	return i.openScopedOutcome("", r)
}

func (i Invite) openScopedOutcome(target string, r receiptOutcome) (Change, error) {
	if r.Epoch != i.Epoch {
		return Change{}, &Failure{"UNCONFIRMED"}
	}
	if len(r.Outcome) == 0 {
		return Change{}, nil
	}
	aead, err := i.aead()
	if err != nil {
		return Change{}, err
	}
	data, err := aead.Open(nil, nil, r.Outcome, i.scopedOutcomeContext(target, r.Receipt))
	var change Change
	if err != nil || Decode(bytes.NewReader(data), &change) != nil {
		return Change{}, &Failure{"UNCONFIRMED"}
	}
	return change, nil
}
