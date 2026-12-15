package zulip

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newTestClient(t *testing.T, handler http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	c, err := New(srv.URL, "me@example.com", "apikey", srv.Client())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c, srv
}

func TestNewNormalizesSite(t *testing.T) {
	cases := []struct{ in, want string }{
		{"chat.example.com", "https://chat.example.com"},
		{"https://chat.example.com/", "https://chat.example.com"},
		{"https://chat.example.com/api/v1", "https://chat.example.com"},
		{"https://chat.example.com/api/v1/", "https://chat.example.com"},
	}
	for _, tc := range cases {
		c, err := New(tc.in, "a@b.c", "k", nil)
		if err != nil {
			t.Errorf("New(%q): %v", tc.in, err)
			continue
		}
		if got := c.base.String(); got != tc.want {
			t.Errorf("New(%q) base = %q, want %q", tc.in, got, tc.want)
		}
	}
	if _, err := New("", "a@b.c", "k", nil); err == nil {
		t.Error("empty site should error")
	}
	if _, err := New("https://chat.example.com", "", "k", nil); err == nil {
		t.Error("empty email should error")
	}
}

func TestSetStatusSendsBothFields(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		if r.URL.Path != "/api/v1/users/me/status" {
			t.Errorf("path = %s", r.URL.Path)
		}
		user, pass, ok := r.BasicAuth()
		if !ok || user != "me@example.com" || pass != "apikey" {
			t.Errorf("basic auth = %q, %q, %v", user, pass, ok)
		}
		if got := r.Header.Get("User-Agent"); !strings.HasPrefix(got, "ztatus/") {
			t.Errorf("user agent = %q", got)
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
		}
		if got := r.Form.Get("status_text"); got != "In a meeting" {
			t.Errorf("status_text = %q", got)
		}
		if got := r.Form.Get("emoji_name"); got != "calendar" {
			t.Errorf("emoji_name = %q", got)
		}
		_, _ = w.Write([]byte(`{"result":"success","msg":""}`))
	})

	err := c.SetStatus(context.Background(), Status{Text: "In a meeting", Emoji: "calendar"})
	if err != nil {
		t.Fatalf("SetStatus: %v", err)
	}
}

func TestSetStatusClearsBothFields(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if got := r.Form.Get("status_text"); got != "" {
			t.Errorf("status_text = %q, want empty", got)
		}
		if got := r.Form.Get("emoji_name"); got != "" {
			t.Errorf("emoji_name = %q, want empty (clears the emoji)", got)
		}
		_, _ = w.Write([]byte(`{"result":"success","msg":""}`))
	})
	if err := c.SetStatus(context.Background(), Status{}); err != nil {
		t.Fatalf("SetStatus: %v", err)
	}
}

func TestGetStatus(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %s", r.Method)
		}
		_, _ = w.Write([]byte(`{"result":"success","msg":"","status":{"status_text":"on vacation","emoji_name":"palm_tree"}}`))
	})
	got, err := c.GetStatus(context.Background())
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	if got.Text != "on vacation" || got.Emoji != "palm_tree" {
		t.Errorf("got %+v", got)
	}
}

func TestGetStatusEmpty(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"result":"success","msg":""}`))
	})
	got, err := c.GetStatus(context.Background())
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	if got != (Status{}) {
		t.Errorf("got %+v, want zero", got)
	}
}

func TestAPIError(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"result":"error","msg":"Invalid API key","code":"UNAUTHORIZED"}`))
	})
	err := c.SetStatus(context.Background(), Status{Text: "x"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("want APIError, got %v", err)
	}
	if apiErr.HTTPStatus != http.StatusUnauthorized || apiErr.Code != "UNAUTHORIZED" || apiErr.Msg != "Invalid API key" {
		t.Errorf("got %+v", apiErr)
	}
}

func TestAPIErrorOnSuccessStatus(t *testing.T) {
	// Zulip may return HTTP 200 with result:error.
	c, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"result":"error","msg":"User not authorized","code":"UNAUTHORIZED"}`))
	})
	err := c.SetStatus(context.Background(), Status{Text: "x"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Msg != "User not authorized" {
		t.Fatalf("want APIError, got %v", err)
	}
}

func TestRateLimitError(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"result":"error","msg":"Too many requests"}`))
	})
	err := c.SetStatus(context.Background(), Status{Text: "x"})
	var rl *RateLimitError
	if !errors.As(err, &rl) {
		t.Fatalf("want RateLimitError, got %v", err)
	}
	if rl.RetryAfter != 7*time.Second {
		t.Errorf("RetryAfter = %s", rl.RetryAfter)
	}
}

func TestRateLimitErrorFallback(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	})
	err := c.SetStatus(context.Background(), Status{Text: "x"})
	var rl *RateLimitError
	if !errors.As(err, &rl) || rl.RetryAfter != time.Minute {
		t.Fatalf("want RateLimitError with default retry, got %v", err)
	}
}
