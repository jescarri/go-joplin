package sync

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const expiredSessionResponse = `{"error":"Your session has expired. Please login again."}`

func testClient(serverURL string) *Client {
	return &Client{
		baseURL:    serverURL,
		username:   "user@example.com",
		password:   "password",
		sessionID:  "expired-session",
		httpClient: http.DefaultClient,
	}
}

func TestClientRenewsExpiredSessionAndRetriesGet(t *testing.T) {
	var loginCalls atomic.Int32
	var getCalls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sessions":
			loginCalls.Add(1)
			if got := r.Header.Get("X-API-AUTH"); got != "" {
				t.Errorf("session renewal sent stale X-API-AUTH header %q", got)
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":"replacement-session"}`)
		case "/api/items/root:/info.json:":
			getCalls.Add(1)
			if r.Header.Get("X-API-AUTH") == "expired-session" {
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, expiredSessionResponse)
				return
			}
			if got := r.Header.Get("X-API-AUTH"); got != "replacement-session" {
				t.Errorf("retried request used session %q", got)
			}
			fmt.Fprint(w, "sync-info")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := testClient(server.URL)
	data, err := client.Get("/api/items/root:/info.json:")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(data) != "sync-info" {
		t.Fatalf("Get returned %q", data)
	}
	if loginCalls.Load() != 1 || getCalls.Load() != 2 {
		t.Fatalf("login calls = %d, GET calls = %d", loginCalls.Load(), getCalls.Load())
	}
}

func TestClientReplaysPutBodyAfterSessionRenewal(t *testing.T) {
	const content = "binary sync item"
	var bodies []string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/sessions" {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":"replacement-session"}`)
			return
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("ReadAll: %v", err)
		}
		if got := r.Header.Get("Content-Type"); got != "application/octet-stream" {
			t.Errorf("Content-Type = %q", got)
		}
		bodies = append(bodies, string(data))
		if r.Header.Get("X-API-AUTH") == "expired-session" {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, expiredSessionResponse)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	if err := testClient(server.URL).Put("/api/items/note.md", []byte(content)); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if len(bodies) != 2 || bodies[0] != content || bodies[1] != content {
		t.Fatalf("PUT bodies = %#v", bodies)
	}
}

func TestClientDoesNotRenewUnrelatedForbiddenResponse(t *testing.T) {
	var loginCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/sessions" {
			loginCalls.Add(1)
		}
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"error":"Account is disabled"}`)
	}))
	defer server.Close()

	_, err := testClient(server.URL).Get("/api/items/root:/info.json:")
	if err == nil || !strings.Contains(err.Error(), "Account is disabled") {
		t.Fatalf("Get error = %v", err)
	}
	if loginCalls.Load() != 0 {
		t.Fatalf("login calls = %d", loginCalls.Load())
	}
}

func TestConcurrentExpiredRequestsShareOneRenewal(t *testing.T) {
	loginStarted := make(chan struct{})
	releaseLogin := make(chan struct{})
	secondRequestStarted := make(chan struct{})
	var loginCalls atomic.Int32
	var requestCalls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/sessions" {
			loginCalls.Add(1)
			close(loginStarted)
			<-releaseLogin
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":"replacement-session"}`)
			return
		}

		if requestCalls.Add(1) == 2 {
			close(secondRequestStarted)
		}
		switch r.Header.Get("X-API-AUTH") {
		case "expired-session":
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, expiredSessionResponse)
		case "replacement-session":
			fmt.Fprint(w, "ok")
		default:
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error":"Authentication required"}`)
		}
	}))
	defer server.Close()

	client := testClient(server.URL)
	errs := make(chan error, 2)
	go func() {
		_, err := client.Get("/api/items/root:/info.json:")
		errs <- err
	}()
	<-loginStarted
	go func() {
		_, err := client.Get("/api/items/root:/info.json:")
		errs <- err
	}()
	<-secondRequestStarted
	close(releaseLogin)

	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Errorf("Get: %v", err)
		}
	}
	if loginCalls.Load() != 1 {
		t.Fatalf("login calls = %d, want 1", loginCalls.Load())
	}
}

func TestClientRetriesExpiredSessionOnlyOnce(t *testing.T) {
	var loginCalls atomic.Int32
	var requestCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/sessions" {
			loginCalls.Add(1)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":"replacement-session"}`)
			return
		}
		requestCalls.Add(1)
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, expiredSessionResponse)
	}))
	defer server.Close()

	_, err := testClient(server.URL).Get("/api/items/root:/info.json:")
	if err == nil || !strings.Contains(err.Error(), "session has expired") {
		t.Fatalf("Get error = %v", err)
	}
	if loginCalls.Load() != 1 || requestCalls.Load() != 2 {
		t.Fatalf("login calls = %d, request calls = %d", loginCalls.Load(), requestCalls.Load())
	}
}

func TestClientReportsSessionRenewalFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/sessions" {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":"Invalid email or password"}`)
			return
		}
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, expiredSessionResponse)
	}))
	defer server.Close()

	_, err := testClient(server.URL).Get("/api/items/root:/info.json:")
	if err == nil || !strings.Contains(err.Error(), "session expired and renewal failed") {
		t.Fatalf("Get error = %v", err)
	}
}
