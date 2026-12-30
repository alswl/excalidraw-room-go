package agentroom

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type Client struct {
	endpoint string
	http     *http.Client
	actor    Session
}

func NewClient(endpoint string) (*Client, error) {
	u, err := parseEndpoint(endpoint)
	if err != nil {
		return nil, err
	}
	return &Client{
		endpoint: strings.TrimSuffix(u.String(), "/"),
		http: &http.Client{
			Timeout:       5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// ValidateEndpoint checks an origin without contacting it.
func ValidateEndpoint(endpoint string) error {
	_, err := parseEndpoint(endpoint)
	return err
}

func parseEndpoint(endpoint string) (*url.URL, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, &Failure{"INVALID_INPUT"}
	}
	safeHTTP := u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback()
	if u.Scheme != "https" && !safeHTTP {
		return nil, &Failure{"INVALID_INPUT"}
	}
	return u, nil
}

func (c *Client) call(method, path, token string, input, output any) error {
	return c.callWith(method, path, token, input, output, nil, nil)
}

type responseMeta struct {
	status   int
	proposal string
	missing  bool
	rejected bool
}

func (c *Client) callWith(method, path, token string, input, output any, headers map[string]string, meta *responseMeta) error {
	return c.callWithContext(context.Background(), method, path, token, input, output, headers, meta)
}

func (c *Client) callWithContext(ctx context.Context, method, path, token string, input, output any, headers map[string]string, meta *responseMeta) error {
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return &Failure{"INVALID_INPUT"}
		}
		if len(data) > MaxBody {
			return &Failure{"LIMIT_EXCEEDED"}
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint+Path+path, body)
	if err != nil {
		return &Failure{"INVALID_INPUT"}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return uncertain(method)
	}
	defer res.Body.Close()
	if meta != nil {
		meta.status = res.StatusCode
		meta.proposal = res.Header.Get(proposalHeader)
		meta.rejected = res.Header.Get(decisionHeader) == "rejected"
	}
	limited := io.LimitReader(res.Body, MaxBody+1)
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if err := Decode(limited, output); err != nil {
			return uncertain(method)
		}
		return nil
	case http.StatusUnauthorized:
		return &Failure{"ACCESS_DENIED"}
	case http.StatusNotFound:
		if strings.Contains(path, "/requests/") || strings.Contains(path, "/applications/") {
			var failure Failure
			if Decode(limited, &failure) == nil && failure.Code == "UNCONFIRMED" {
				if meta != nil {
					meta.missing = true
				}
				return &failure
			}
		}
		return &Failure{"UNSUPPORTED_PROFILE"}
	case http.StatusRequestEntityTooLarge:
		return &Failure{"LIMIT_EXCEEDED"}
	case http.StatusBadRequest:
		return &Failure{"INVALID_INPUT"}
	case http.StatusConflict:
		var failure Failure
		if Decode(limited, &failure) == nil {
			switch failure.Code {
			case "CONFLICT", "HEAD_MOVED", "REQUEST_ID_REUSED", "UNSYNCED", "SESSION_EXPIRED", "SESSION_LEFT":
				return &failure
			}
		}
	}
	return uncertain(method)
}

func uncertain(method string) error {
	if method == http.MethodGet {
		return &Failure{"DISCONNECTED"}
	}
	return &Failure{"UNCONFIRMED"}
}

func (c *Client) Create(invite Invite, token string, doc Document) error {
	data, err := json.Marshal(doc)
	if err != nil {
		return &Failure{"INVALID_INPUT"}
	}
	root, err := invite.Seal(1, data)
	if err != nil {
		return err
	}
	var result struct {
		Epoch string `json:"epoch"`
	}
	err = c.call(http.MethodPost, "", token, Create{invite.Room, invite.Token, root}, &result)
	if err == nil && result.Epoch != invite.Epoch {
		return &Failure{"UNCONFIRMED"}
	}
	return err
}

func (c *Client) Read(invite Invite) (Root, Document, error) {
	return c.ReadContext(context.Background(), invite)
}

func (c *Client) ReadContext(ctx context.Context, invite Invite) (Root, Document, error) {
	var root Root
	if err := c.callWithContext(ctx, http.MethodGet, "/"+invite.Room, invite.Token, nil, &root, nil, nil); err != nil {
		return Root{}, nil, err
	}
	data, err := invite.Open(root)
	if err != nil {
		return Root{}, nil, err
	}
	doc, err := ReadDocument(data)
	if err != nil {
		return Root{}, nil, &Failure{"UNSYNCED"}
	}
	return root, doc, nil
}

func (c *Client) Status(invite Invite, id string) (Receipt, error) {
	receipt, found, err := c.LookupReceipt(invite, id)
	if err == nil && !found {
		return Receipt{}, &Failure{"UNCONFIRMED"}
	}
	return receipt, err
}

// Outcome returns the first committed result, with the original receipt. Legacy
// entries have only the receipt and leave HasChange false.
func (c *Client) Outcome(invite Invite, id string) (Receipt, Change, error) {
	r, found, err := c.lookupOutcome(invite, id, true)
	if err == nil && !found {
		err = &Failure{"UNCONFIRMED"}
	}
	if err != nil {
		return Receipt{}, Change{}, err
	}
	if r.rejected {
		return Receipt{}, Change{}, c.openActorRejection(invite, r)
	}
	change, err := invite.openScopedOutcome(c.outcomeScope(), r)
	return r.Receipt, change, err
}

// LookupReceipt distinguishes a definite missing ledger entry from a failed lookup.
func (c *Client) LookupReceipt(invite Invite, id string) (Receipt, bool, error) {
	r, found, err := c.lookupOutcome(invite, id, false)
	if err == nil && r.rejected {
		// Recovery requires the authenticated rejection details.
		r, found, err = c.lookupOutcome(invite, id, true)
		if err == nil && found {
			err = c.openActorRejection(invite, r)
		}
	}
	return r.Receipt, found, err
}

func (c *Client) lookupOutcome(invite Invite, id string, includeChange bool) (receiptOutcome, bool, error) {
	if !requestPattern.MatchString(id) {
		return receiptOutcome{}, false, &Failure{"INVALID_INPUT"}
	}
	var result receiptOutcome
	var meta responseMeta
	var headers map[string]string
	if includeChange {
		headers = map[string]string{outcomeHeader: "1"}
	}
	err := c.callWith(http.MethodGet, c.requestPath(invite)+"/requests/"+id, invite.Token, nil, &result, c.actorHeaders(invite, headers), &meta)
	if meta.missing {
		return receiptOutcome{}, false, nil
	}
	if err != nil {
		return receiptOutcome{}, false, err
	}
	if !acceptOutcome(&result, invite, id, meta) {
		return receiptOutcome{}, false, &Failure{"UNCONFIRMED"}
	}
	return result, true, nil
}

func acceptOutcome(result *receiptOutcome, invite Invite, id string, meta responseMeta) bool {
	result.Proposal = meta.proposal
	result.rejected = meta.rejected
	result.HasChange = !result.rejected && len(result.Outcome) != 0
	if result.rejected {
		return result.ID == id && result.Epoch == invite.Epoch && result.Revision > 0 &&
			hashString(result.Digest) && hashString(result.Proposal)
	}
	return validReceipt(result.Receipt, invite.Epoch, id, meta.proposal)
}

func validReceipt(receipt Receipt, epoch, id, proposal string) bool {
	data, err := hex.DecodeString(proposal)
	return receipt.Epoch == epoch && receipt.ID == id && receipt.Revision >= 2 && err == nil && len(data) == 32
}

func (c *Client) Apply(invite Invite, batch Batch, preview bool) (Receipt, Change, bool, error) {
	return c.apply(invite, batch, preview, nil)
}

func (c *Client) ApplyTracked(invite Invite, batch Batch, save func(PendingUndo) error) (Receipt, Change, bool, error) {
	return c.apply(invite, batch, false, save)
}

func (c *Client) apply(invite Invite, batch Batch, preview bool, save func(PendingUndo) error) (Receipt, Change, bool, error) {
	if err := batch.Validate(); err != nil {
		return Receipt{}, Change{}, false, err
	}
	var record UndoRecord
	plan := func(revision uint64, doc Document) (Change, error) {
		record = UndoRecord{}
		if save == nil {
			return doc.Apply(c.documentNamespace(invite), batch)
		}
		before, err := doc.Elements()
		if err != nil {
			return Change{}, err
		}
		change, err := doc.Apply(c.documentNamespace(invite), batch)
		if err != nil || len(change.Affected) == 0 {
			return change, err
		}
		record, err = newUndoRecord(invite, batch, revision+1, change, before, doc)
		return change, err
	}
	prepare := func(input Commit, change Change) error {
		if len(record.Elements) == 0 {
			return nil
		}
		record.Proposal, record.Digest = input.proposal(), input.Digest
		return save(PendingUndo{Commit: input, Record: record, Change: change})
	}
	return c.mutatePrepared(invite, batch.ID, batch, preview, plan, prepare)
}

func (c *Client) mutate(invite Invite, id string, intent any, preview bool, plan func(uint64, Document) (Change, error)) (Receipt, Change, bool, error) {
	return c.mutatePrepared(invite, id, intent, preview, plan, nil)
}

func (c *Client) mutatePrepared(invite Invite, id string, intent any, preview bool, plan func(uint64, Document) (Change, error), prepare func(Commit, Change) error) (Receipt, Change, bool, error) {
	if !requestPattern.MatchString(id) {
		return Receipt{}, Change{}, false, &Failure{"INVALID_INPUT"}
	}
	var digest string
	if !preview {
		var err error
		digest, err = c.intentDigest(invite, intent)
		if err != nil {
			return Receipt{}, Change{}, false, err
		}
	}
	for attempt := 0; ; attempt++ {
		receipt, change, repeated, err := c.mutateHead(invite, id, digest, preview, plan, prepare)
		var failure *Failure
		if preview || attempt == 2 || !errors.As(err, &failure) || failure.Code != "HEAD_MOVED" {
			return receipt, change, repeated, err
		}
		// An explicit CAS rejection proves the candidate did not land.
		// Recheck the original intent on a fresh authenticated snapshot.
	}
}

func (c *Client) mutateHead(invite Invite, id, digest string, preview bool, plan func(uint64, Document) (Change, error), prepare func(Commit, Change) error) (Receipt, Change, bool, error) {
	root, doc, err := c.Read(invite)
	if err != nil {
		return Receipt{}, Change{}, false, err
	}
	if !preview {
		result, found, err := c.lookupOutcome(invite, id, true)
		if err != nil {
			return Receipt{}, Change{}, false, err
		}
		if found {
			if result.Digest != digest {
				return Receipt{}, Change{}, false, &Failure{"REQUEST_ID_REUSED"}
			}
			return c.resolveOutcome(invite, result, true)
		}
	}
	change, err := plan(root.Revision, doc)
	if !preview && c.actor.ID != "" {
		if conflict := AsConflict(err); conflict != nil {
			return c.recordConflict(invite, id, digest, root, *conflict)
		}
	}
	if err != nil || preview {
		return Receipt{}, change, false, err
	}
	data, err := json.Marshal(doc)
	if err != nil {
		return Receipt{}, Change{}, false, &Failure{"INVALID_INPUT"}
	}
	next, err := invite.Seal(root.Revision+1, data)
	if err != nil {
		return Receipt{}, Change{}, false, err
	}
	input := Commit{ID: id, Digest: digest, Root: next}
	input.Outcome, err = invite.sealScopedOutcome(c.outcomeScope(), input, change)
	if err != nil {
		return Receipt{}, Change{}, false, err
	}
	if prepare != nil {
		if err := prepare(input, change); err != nil {
			return Receipt{}, change, false, err
		}
	}
	return c.submit(invite, input)
}

func (c *Client) ResumeTracked(invite Invite, pending PendingUndo) (Receipt, Change, bool, error) {
	if _, _, err := c.Read(invite); err != nil {
		return Receipt{}, Change{}, false, err
	}
	receipt, change, repeated, err := c.submit(invite, pending.Commit)
	if err == nil && !receipt.HasChange && pending.Record.Matches(receipt) {
		// A pre-outcome journal can still prove that its own proposal landed.
		receipt.HasChange = true
		change = pending.Change
	}
	return receipt, change, repeated, err
}

func (c *Client) submit(invite Invite, input Commit) (Receipt, Change, bool, error) {
	var result receiptOutcome
	var meta responseMeta
	headers := map[string]string{outcomeHeader: "1"}
	err := c.callWith(http.MethodPut, c.requestPath(invite), invite.Token, input, &result, c.actorHeaders(invite, headers), &meta)
	if err != nil {
		return Receipt{}, Change{}, false, err
	}
	if !acceptOutcome(&result, invite, input.ID, meta) || result.Digest != input.Digest {
		return Receipt{}, Change{}, false, &Failure{"UNCONFIRMED"}
	}
	if meta.status == http.StatusCreated && (result.rejected || result.Revision != input.Revision || meta.proposal != input.proposal() ||
		!bytes.Equal(result.Outcome, input.Outcome)) {
		return Receipt{}, Change{}, false, &Failure{"UNCONFIRMED"}
	}
	return c.resolveOutcome(invite, result, meta.status == http.StatusOK)
}

func (c *Client) resolveOutcome(invite Invite, result receiptOutcome, repeated bool) (Receipt, Change, bool, error) {
	if result.rejected {
		return Receipt{}, Change{}, repeated, c.openActorRejection(invite, result)
	}
	change, err := invite.openScopedOutcome(c.outcomeScope(), result)
	return result.Receipt, change, repeated, err
}
