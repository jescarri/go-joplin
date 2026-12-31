package sync

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
)

// sessionResponse represents the Joplin Server session API response.
type sessionResponse struct {
	ID string `json:"id"`
}

// Authenticate creates a new session with the Joplin Server (SyncBackend interface).
func (c *Client) Authenticate() error {
	c.authMu.Lock()
	defer c.authMu.Unlock()
	return c.authenticate()
}

// authenticate creates a new session. The caller must hold authMu.
func (c *Client) authenticate() error {
	payload := map[string]string{
		"email":    c.username,
		"password": c.password,
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("cannot encode authentication request: %w", err)
	}

	// Session creation is public. Do not send a stale session ID or route this
	// request through the automatic renewal path.
	httpResp, err := c.doRequestWithSession("POST", "/api/sessions", body, "application/json", "")
	if err != nil {
		return fmt.Errorf("authentication failed: %w", err)
	}
	defer httpResp.Body.Close()

	data, err := io.ReadAll(httpResp.Body)
	if err != nil {
		return fmt.Errorf("cannot read authentication response: %w", err)
	}
	if httpResp.StatusCode != http.StatusOK && httpResp.StatusCode != http.StatusCreated {
		return fmt.Errorf("authentication failed: status %d: %s", httpResp.StatusCode, string(data))
	}

	var resp sessionResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return fmt.Errorf("cannot parse session response: %w", err)
	}

	if resp.ID == "" {
		return fmt.Errorf("empty session ID returned")
	}

	c.setSessionID(resp.ID)
	slog.Info("authenticated with Joplin Server")
	return nil
}

// renewSession replaces an expired session. If another request already
// renewed it, the replacement is reused instead of creating another session.
func (c *Client) renewSession(expiredSessionID string) error {
	c.authMu.Lock()
	defer c.authMu.Unlock()

	if current := c.currentSessionID(); current != "" && current != expiredSessionID {
		return nil
	}
	return c.authenticate()
}

// IsAuthenticated returns whether the client has a session.
func (c *Client) IsAuthenticated() bool {
	return c.currentSessionID() != ""
}
