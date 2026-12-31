package sync

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jescarri/go-joplin/internal/config"
)

const expiredSessionMessage = "session has expired"

// Client is an HTTP client for the Joplin Server API.
type Client struct {
	baseURL    string
	username   string
	password   string
	authMu     sync.Mutex
	sessionMu  sync.RWMutex
	sessionID  string
	httpClient *http.Client
}

// NewClient creates a new Joplin Server API client.
func NewClient(cfg *config.Config) (*Client, error) {
	baseURL := strings.TrimRight(cfg.ServerURL, "/")

	return &Client{
		baseURL:  baseURL,
		username: cfg.Username,
		password: cfg.Password,
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
		},
	}, nil
}

// doRequest performs an authenticated HTTP request. If Joplin Server reports
// that the current session expired, it obtains a replacement session and
// retries the request once.
func (c *Client) doRequest(method, path string, body []byte, contentType string) (*http.Response, error) {
	sessionID := c.currentSessionID()
	resp, err := c.doRequestWithSession(method, path, body, contentType, sessionID)
	if err != nil {
		return nil, err
	}

	expired, err := isExpiredSessionResponse(resp)
	if err != nil {
		return nil, err
	}
	if !expired {
		return resp, nil
	}
	resp.Body.Close()

	if err := c.renewSession(sessionID); err != nil {
		return nil, fmt.Errorf("Joplin Server session expired and renewal failed: %w", err)
	}

	return c.doRequestWithSession(method, path, body, contentType, c.currentSessionID())
}

// doRequestWithSession performs one HTTP request without retrying.
func (c *Client) doRequestWithSession(method, path string, body []byte, contentType, sessionID string) (*http.Response, error) {
	url := c.baseURL + path
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		return nil, err
	}

	if sessionID != "" {
		req.Header.Set("X-API-AUTH", sessionID)
	}
	if body != nil && contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	return c.httpClient.Do(req)
}

func (c *Client) currentSessionID() string {
	c.sessionMu.RLock()
	defer c.sessionMu.RUnlock()
	return c.sessionID
}

func (c *Client) setSessionID(sessionID string) {
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()
	c.sessionID = sessionID
}

func isExpiredSessionResponse(resp *http.Response) (bool, error) {
	if resp.StatusCode != http.StatusForbidden {
		return false, nil
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		resp.Body.Close()
		return false, err
	}
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(data))

	var payload struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return false, nil
	}
	return strings.Contains(strings.ToLower(payload.Error), expiredSessionMessage), nil
}

// Get performs an authenticated GET and returns the response body (SyncBackend interface).
func (c *Client) Get(path string) ([]byte, error) {
	return c.get(path)
}

// Put performs an authenticated PUT with binary content (SyncBackend interface).
func (c *Client) Put(path string, content []byte) error {
	return c.put(path, content)
}

// Delete performs an authenticated DELETE (SyncBackend interface).
func (c *Client) Delete(path string) error {
	return c.delete(path)
}

// SyncTarget returns the Joplin sync target id (9 = Joplin Server).
func (c *Client) SyncTarget() int {
	return 9
}

// get performs an authenticated GET request and returns the response body.
func (c *Client) get(path string) ([]byte, error) {
	resp, err := c.doRequest("GET", path, nil, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: status %d: %s", path, resp.StatusCode, string(data))
	}
	return data, nil
}

// put performs an authenticated PUT request with binary content.
func (c *Client) put(path string, content []byte) error {
	resp, err := c.doRequest("PUT", path, content, "application/octet-stream")
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("PUT %s: status %d: %s", path, resp.StatusCode, string(data))
	}
	return nil
}

// delete performs an authenticated DELETE request.
func (c *Client) delete(path string) error {
	resp, err := c.doRequest("DELETE", path, nil, "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		data, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("DELETE %s: status %d: %s", path, resp.StatusCode, string(data))
	}
	return nil
}

// post performs an authenticated POST request with JSON body.
func (c *Client) post(path string, payload interface{}) ([]byte, error) {
	var body []byte
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = data
	}

	resp, err := c.doRequest("POST", path, body, "application/json")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("POST %s: status %d: %s", path, resp.StatusCode, string(data))
	}
	return data, nil
}
