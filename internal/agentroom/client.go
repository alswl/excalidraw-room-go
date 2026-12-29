package agentroom

import (
	"bytes"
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
}

func NewClient(endpoint string) (*Client, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, &Failure{"INVALID_INPUT"}
	}
	safeHTTP := u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback()
	if u.Scheme != "https" && !safeHTTP {
		return nil, &Failure{"INVALID_INPUT"}
	}
	return &Client{
		endpoint: strings.TrimSuffix(u.String(), "/"),
		http: &http.Client{
			Timeout:       5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func (c *Client) call(method, path, token string, input, output any) error {
	return c.callWith(method, path, token, input, output, nil, nil)
}

type responseMeta struct {
	status   int
	proposal string
	missing  bool
}

func (c *Client) callWith(method, path, token string, input, output any, headers map[string]string, meta *responseMeta) error {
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
	req, err := http.NewRequest(method, c.endpoint+Path+path, body)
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
		if strings.Contains(path, "/requests/") {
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
	var root Root
	if err := c.call(http.MethodGet, "/"+invite.Room, invite.Token, nil, &root); err != nil {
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

// LookupReceipt distinguishes a definite missing ledger entry from a failed lookup.
func (c *Client) LookupReceipt(invite Invite, id string) (Receipt, bool, error) {
	if !requestPattern.MatchString(id) {
		return Receipt{}, false, &Failure{"INVALID_INPUT"}
	}
	var receipt Receipt
	var meta responseMeta
	err := c.callWith(http.MethodGet, "/"+invite.Room+"/requests/"+id, invite.Token, nil, &receipt, nil, &meta)
	if meta.missing {
		return Receipt{}, false, nil
	}
	if err != nil {
		return Receipt{}, false, err
	}
	if !validReceipt(receipt, invite.Epoch, id, meta.proposal) {
		return Receipt{}, false, &Failure{"UNCONFIRMED"}
	}
	receipt.Proposal = meta.proposal
	return receipt, true, nil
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
			return doc.Apply(invite.Room, batch)
		}
		before, err := doc.Elements()
		if err != nil {
			return Change{}, err
		}
		change, err := doc.Apply(invite.Room, batch)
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
		record.Proposal = input.proposal()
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
		digest, err = invite.intentDigest(intent)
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
		receipt, found, err := c.LookupReceipt(invite, id)
		if err != nil {
			return Receipt{}, Change{}, false, err
		}
		if found {
			if receipt.Digest != digest {
				return Receipt{}, Change{}, false, &Failure{"REQUEST_ID_REUSED"}
			}
			return receipt, Change{}, true, nil
		}
	}
	change, err := plan(root.Revision, doc)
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
	input := Commit{id, digest, next}
	if prepare != nil {
		if err := prepare(input, change); err != nil {
			return Receipt{}, change, false, err
		}
	}
	receipt, repeated, err := c.submit(invite, input)
	return receipt, change, repeated, err
}

func (c *Client) ResumeTracked(invite Invite, pending PendingUndo) (Receipt, bool, error) {
	if _, _, err := c.Read(invite); err != nil {
		return Receipt{}, false, err
	}
	return c.submit(invite, pending.Commit)
}

func (c *Client) submit(invite Invite, input Commit) (Receipt, bool, error) {
	var receipt Receipt
	var meta responseMeta
	err := c.callWith(http.MethodPut, "/"+invite.Room, invite.Token, input, &receipt, nil, &meta)
	if err != nil {
		return Receipt{}, false, err
	}
	if !validReceipt(receipt, invite.Epoch, input.ID, meta.proposal) || receipt.Digest != input.Digest ||
		receipt.Revision > input.Revision {
		return Receipt{}, false, &Failure{"UNCONFIRMED"}
	}
	if meta.status == http.StatusCreated && (receipt.Revision != input.Revision || meta.proposal != input.proposal()) {
		return Receipt{}, false, &Failure{"UNCONFIRMED"}
	}
	receipt.Proposal = meta.proposal
	return receipt, meta.status == http.StatusOK, nil
}
