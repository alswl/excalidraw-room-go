package agentroom

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// BrowserEvidence is the target's opaque report, separate from the room commit.
type BrowserEvidence struct {
	Commit Receipt `json:"commit"`
	Sealed []byte  `json:"sealed"`
}

type BrowserResult struct {
	Scene  string `json:"scene"`
	Assets string `json:"assets"`
}

func sameBrowserCommit(a, b Receipt) bool {
	return a.ID == b.ID && a.Epoch == b.Epoch && a.Revision == b.Revision &&
		a.Digest == b.Digest && a.Proposal == b.Proposal
}

func (i Invite) browserContext(target string, commit Receipt) ([]byte, bool) {
	digest, err := hex.DecodeString(commit.Digest)
	if !roomIDPattern.MatchString(i.Room) || !roomIDPattern.MatchString(i.Epoch) ||
		!requestPattern.MatchString(target) || !requestPattern.MatchString(commit.ID) ||
		!validReceipt(commit, i.Epoch, commit.ID, commit.Proposal) || err != nil || len(digest) != 32 {
		return nil, false
	}
	return fmt.Appendf(i.context(commit.Revision), "/browser-apply/%s/%s/%s/%s",
		target, commit.ID, commit.Digest, commit.Proposal), true
}

func (r BrowserResult) valid() bool {
	return r.Scene == "applied" && (r.Assets == "ready" || r.Assets == "none" || r.Assets == "unavailable")
}

// SealBrowserApplication is for an admitted target that has already applied
// and verified the exact committed snapshot and checked resource readiness.
func (i Invite) SealBrowserApplication(target string, commit Receipt, result BrowserResult) (BrowserEvidence, error) {
	context, ok := i.browserContext(target, commit)
	if !ok || !result.valid() {
		return BrowserEvidence{}, &Failure{"INVALID_INPUT"}
	}
	return i.sealBrowserResult(context, commit, result)
}

func (i Invite) sealBrowserResult(context []byte, commit Receipt, result BrowserResult) (BrowserEvidence, error) {
	aead, err := i.aead()
	if err != nil {
		return BrowserEvidence{}, err
	}
	data, err := json.Marshal(result)
	if err != nil {
		return BrowserEvidence{}, err
	}
	return BrowserEvidence{Commit: commit, Sealed: aead.Seal(nil, nil, data, context)}, nil
}

// VerifyBrowserApplication requires the original commit, the named target,
// and the caller's own knowledge of whether the request needs assets. Obtain
// evidence from the authenticated coordinator, which enforces target identity.
func (i Invite) VerifyBrowserApplication(target string, expected Receipt, evidence BrowserEvidence, needsAssets bool) (BrowserResult, error) {
	context, ok := i.browserContext(target, expected)
	if !ok || !sameBrowserCommit(expected, evidence.Commit) || len(evidence.Sealed) > maxBrowserEnvelope {
		return BrowserResult{}, &Failure{"UNCONFIRMED"}
	}
	return i.verifyBrowserResult(context, evidence.Sealed, needsAssets)
}

func (i Invite) verifyBrowserResult(context, sealed []byte, needsAssets bool) (BrowserResult, error) {
	aead, err := i.aead()
	if err != nil {
		return BrowserResult{}, err
	}
	data, err := aead.Open(nil, nil, sealed, context)
	var result BrowserResult
	if err != nil || Decode(bytes.NewReader(data), &result) != nil || !result.valid() {
		return BrowserResult{}, &Failure{"UNCONFIRMED"}
	}
	if result.Assets == "unavailable" || (needsAssets && result.Assets != "ready") {
		return result, &Failure{"UNCONFIRMED"}
	}
	return result, nil
}

// WaitBrowserApplication polls only the application ledger. The caller keeps
// the separate commit receipt even when application cannot be confirmed.
func (c *Client) WaitBrowserApplication(ctx context.Context, invite Invite, target string, commit Receipt, needsAssets bool) (BrowserResult, error) {
	if err := c.ValidateInvite(invite); err != nil {
		return BrowserResult{}, err
	}
	if _, ok := invite.browserContext(target, commit); !ok {
		return BrowserResult{}, &Failure{"INVALID_INPUT"}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	path := "/" + invite.Room + "/browser/" + target + "/applications/" + commit.ID
	verify := func(evidence BrowserEvidence) (BrowserResult, error) {
		return invite.VerifyBrowserApplication(target, commit, evidence, needsAssets)
	}
	var headers map[string]string
	if c.actor.ID != "" {
		path = "/" + invite.Room + "/browser/" + target + "/actor-applications/" + c.actor.ID + "/requests/" + commit.ID
		headers = c.actorHeaders(invite, nil)
		context, _ := invite.actorBrowserContext(c.actor.ID, target, commit)
		verify = func(evidence BrowserEvidence) (BrowserResult, error) {
			if !sameBrowserCommit(commit, evidence.Commit) || len(evidence.Sealed) > maxBrowserEnvelope {
				return BrowserResult{}, &Failure{"UNCONFIRMED"}
			}
			return invite.verifyBrowserResult(context, evidence.Sealed, needsAssets)
		}
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		var evidence BrowserEvidence
		var meta responseMeta
		err := c.callWithContext(ctx, http.MethodGet, path, invite.Token, nil, &evidence, headers, &meta)
		if err == nil {
			return verify(evidence)
		}
		if !meta.missing {
			var failure *Failure
			if errors.As(err, &failure) && (failure.Code == "ACCESS_DENIED" || failure.Code == "UNSUPPORTED_PROFILE") {
				return BrowserResult{}, err
			}
			return BrowserResult{}, &Failure{"UNCONFIRMED"}
		}
		select {
		case <-ctx.Done():
			return BrowserResult{}, &Failure{"UNCONFIRMED"}
		case <-ticker.C:
		}
	}
}
