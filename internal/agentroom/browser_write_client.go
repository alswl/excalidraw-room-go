package agentroom

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
)

// PrepareBrowserWrite authenticates a retrieved snapshot and applies the
// existing conditional batch implementation in the writer's ID namespace.
func (i Invite) PrepareBrowserWrite(target string, snapshot BrowserWriteSnapshot, batch Batch) (BrowserWriteCandidate, error) {
	if !requestPattern.MatchString(target) || !tokenPattern.MatchString(snapshot.Ticket) {
		return BrowserWriteCandidate{}, &Failure{"INVALID_INPUT"}
	}
	plaintext, err := i.Open(snapshot.Root)
	if err != nil {
		return BrowserWriteCandidate{}, err
	}
	doc, err := ReadDocument(plaintext)
	if err != nil {
		return BrowserWriteCandidate{}, err
	}
	change, err := doc.Apply(i.Room+"/browser/"+target, batch)
	if err != nil {
		return BrowserWriteCandidate{}, err
	}
	digest, err := i.intentDigest(struct {
		Target string `json:"browser_writer"`
		Batch  Batch  `json:"batch"`
	}{target, batch})
	if err != nil {
		return BrowserWriteCandidate{}, err
	}
	data, err := json.Marshal(doc)
	if err != nil {
		return BrowserWriteCandidate{}, err
	}
	root, err := i.Seal(snapshot.Root.Revision+1, data)
	if err != nil {
		return BrowserWriteCandidate{}, err
	}
	commit := Commit{ID: batch.ID, Digest: digest, Root: root}
	commit.Outcome, err = i.sealScopedOutcome("/browser-writer/"+target, commit, change)
	if err != nil {
		return BrowserWriteCandidate{}, err
	}
	return BrowserWriteCandidate{snapshot.Ticket, snapshot.Root.Revision, AssetID(snapshot.Root.Sealed), commit}, nil
}

// OpenBrowserWriteReceipt verifies the named writer and opens its encrypted
// commit outcome. The caller obtains the receipt from the trusted coordinator
// using a separately issued writer credential.
func (i Invite) OpenBrowserWriteReceipt(target, request string, result BrowserWriteReceipt) (Change, error) {
	r := result.Receipt
	digest, err := hex.DecodeString(r.Digest)
	if !requestPattern.MatchString(target) || !requestPattern.MatchString(request) || result.Target != target ||
		!validReceipt(r, i.Epoch, request, r.Proposal) || err != nil || len(digest) != 32 || len(result.Outcome) < 28 {
		return Change{}, &Failure{"UNCONFIRMED"}
	}
	return i.openScopedOutcome("/browser-writer/"+target, receiptOutcome{Receipt: r, Outcome: result.Outcome})
}

// VerifyBrowserWriteReceipt additionally reconciles a submit response with
// the exact candidate, including the encrypted outcome.
func (i Invite) VerifyBrowserWriteReceipt(target string, candidate BrowserWriteCandidate, result BrowserWriteReceipt) (Change, error) {
	change := candidate.Commit
	r := result.Receipt
	if r.Digest != change.Digest || r.Epoch != change.Epoch || r.Revision != change.Revision ||
		r.Proposal != change.proposal() || !bytes.Equal(result.Outcome, change.Outcome) {
		return Change{}, &Failure{"UNCONFIRMED"}
	}
	return i.OpenBrowserWriteReceipt(target, change.ID, result)
}
