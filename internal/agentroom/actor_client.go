package agentroom

// WithSession returns a client with an explicit actor request namespace.
// Reads of the room root still use the original room bearer.
func (c *Client) WithSession(i Invite, s Session) (*Client, error) {
	if err := s.Validate(i); err != nil {
		return nil, err
	}
	scoped := *c
	scoped.actor = s
	return &scoped, nil
}

func (c *Client) ActorID() string { return c.actor.ID }

func (c *Client) requestPath(i Invite) string {
	path := "/" + i.Room
	if c.actor.ID != "" {
		path += "/actors/" + c.actor.ID
	}
	return path
}

func (c *Client) actorHeaders(i Invite, headers map[string]string) map[string]string {
	if c.actor.ID != "" {
		if headers == nil {
			headers = make(map[string]string)
		}
		headers["X-Agent-Epoch"] = i.Epoch
		headers["X-Agent-Session"] = c.actor.Token
	}
	return headers
}

func (c *Client) documentNamespace(i Invite) string {
	if c.actor.ID == "" {
		return i.Room
	}
	return i.Room + "/actor/" + c.actor.ID
}

func (c *Client) intentDigest(i Invite, intent any) (string, error) {
	if c.actor.ID == "" {
		return i.intentDigest(intent)
	}
	return i.intentDigest(struct {
		Actor  string `json:"actor"`
		Intent any    `json:"intent"`
	}{c.actor.ID, intent})
}

func (c *Client) outcomeScope() string {
	if c.actor.ID == "" {
		return ""
	}
	return "/agent-actor/" + c.actor.ID
}
