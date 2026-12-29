package agentroom

import (
	"net/http"
	"strconv"
)

func (c *Client) Membership(i Invite) (Presence, error) {
	return c.presence(http.MethodGet, i, nil, "")
}

func (c *Client) Join(i Invite, s Session) (Presence, error) {
	return c.presence(http.MethodPost, i, &s, "")
}

func (c *Client) Leave(i Invite, s Session) (Presence, error) {
	return c.presence(http.MethodDelete, i, &s, "")
}

func (c *Client) Changes(i Invite, s Session, after uint64) (Presence, error) {
	return c.presence(http.MethodGet, i, &s, "/events?after="+strconv.FormatUint(after, 10))
}

func (c *Client) presence(method string, i Invite, s *Session, suffix string) (Presence, error) {
	path := "/" + i.Room + "/members"
	headers := map[string]string{"X-Agent-Epoch": i.Epoch}
	if s != nil {
		if err := s.Validate(i); err != nil {
			return Presence{}, err
		}
		path += "/" + s.ID + suffix
		headers["X-Agent-Session"] = s.Token
	}
	var result Presence
	err := c.callWith(method, path, i.Token, nil, &result, headers, nil)
	return result, err
}
