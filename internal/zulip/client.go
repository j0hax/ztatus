// Package zulip is a small client for the Zulip user-status API.
//
// It only implements what ztatus needs:
//
//	GET  /api/v1/users/me/status  — read the current status
//	POST /api/v1/users/me/status  — set status_text and emoji_name
package zulip

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Version is stamped at build time via -ldflags -X zulip.Version=….
var Version = "dev"

// MaxStatusText is the server-side limit for status_text in Unicode code
// points. Zulip rejects longer values with a 400.
const MaxStatusText = 60

// Status is the user status as shown in Zulip. Empty Text and Emoji mean
// "no status".
type Status struct {
	Text  string `json:"status_text"`
	Emoji string `json:"emoji_name"`
}

// APIError is returned for non-success responses from the Zulip API.
type APIError struct {
	HTTPStatus int    // HTTP status code, 0 when the body reported the error
	Code       string // Zulip error code, e.g. BAD_REQUEST
	Msg        string // human-readable message
}

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("zulip: %s: %s (HTTP %d)", e.Code, e.Msg, e.HTTPStatus)
	}
	return fmt.Sprintf("zulip: %s (HTTP %d)", e.Msg, e.HTTPStatus)
}

// RateLimitError is returned when the server answers 429.
type RateLimitError struct {
	RetryAfter time.Duration
	Msg        string
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("zulip: rate limited, retry after %s: %s", e.RetryAfter, e.Msg)
}

// Client talks to one Zulip server with a single account's credentials.
type Client struct {
	base      *url.URL
	email     string
	apiKey    string
	userAgent string
	http      *http.Client
}

// New creates a Client. site may omit the scheme (https is assumed) and a
// trailing /api/v1 is tolerated. A nil hc falls back to a client with a
// 30-second timeout.
func New(site, email, apiKey string, hc *http.Client) (*Client, error) {
	base, err := normalizeSite(site)
	if err != nil {
		return nil, fmt.Errorf("zulip site: %w", err)
	}
	if email == "" {
		return nil, fmt.Errorf("zulip: email is required")
	}
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{
		base:      base,
		email:     email,
		apiKey:    apiKey,
		userAgent: "ztatus/" + Version,
		http:      hc,
	}, nil
}

func normalizeSite(site string) (*url.URL, error) {
	s := strings.TrimSpace(site)
	if s == "" {
		return nil, fmt.Errorf("site is empty")
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("missing host in %q", site)
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	u.Path = strings.TrimSuffix(u.Path, "/api/v1")
	u.RawQuery = ""
	u.Fragment = ""
	return u, nil
}

type envelope struct {
	Result string `json:"result"`
	Msg    string `json:"msg"`
	Code   string `json:"code"`
}

type getStatusResponse struct {
	envelope
	Status *Status `json:"status"`
}

// GetStatus returns the account's current status. When no status is set the
// zero Status is returned.
func (c *Client) GetStatus(ctx context.Context) (Status, error) {
	body, err := c.do(ctx, http.MethodGet, "/api/v1/users/me/status", nil)
	if err != nil {
		return Status{}, err
	}
	var resp getStatusResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return Status{}, fmt.Errorf("zulip: decode get-status response: %w", err)
	}
	if resp.Result != "success" {
		return Status{}, &APIError{Code: resp.Code, Msg: resp.Msg}
	}
	if resp.Status == nil {
		return Status{}, nil
	}
	return *resp.Status, nil
}

// SetStatus sets the status text and emoji. The Zulip API only changes the
// parameters that are sent, so both are always sent: an empty string clears
// the respective part of the status.
func (c *Client) SetStatus(ctx context.Context, s Status) error {
	form := url.Values{}
	form.Set("status_text", s.Text)
	form.Set("emoji_name", s.Emoji)
	_, err := c.do(ctx, http.MethodPost, "/api/v1/users/me/status", form)
	return err
}

func (c *Client) do(ctx context.Context, method, path string, form url.Values) ([]byte, error) {
	var bodyReader io.Reader
	if form != nil {
		bodyReader = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base.String()+path, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("zulip: build request: %w", err)
	}
	req.SetBasicAuth(c.email, c.apiKey)
	req.Header.Set("User-Agent", c.userAgent)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("zulip: %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("zulip: read response: %w", err)
	}

	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, &RateLimitError{
			RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
			Msg:        extractMsg(body, resp.Status),
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e envelope
		_ = json.Unmarshal(body, &e)
		return nil, &APIError{
			HTTPStatus: resp.StatusCode,
			Code:       e.Code,
			Msg:        firstNonEmpty(e.Msg, extractMsg(body, resp.Status)),
		}
	}

	var env envelope
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("zulip: decode response: %w", err)
	}
	if env.Result != "success" {
		return nil, &APIError{HTTPStatus: resp.StatusCode, Code: env.Code, Msg: env.Msg}
	}
	return body, nil
}

func parseRetryAfter(header string) time.Duration {
	secs, err := strconv.ParseFloat(strings.TrimSpace(header), 64)
	if err != nil || secs < 0 {
		return time.Minute
	}
	return time.Duration(secs * float64(time.Second))
}

// extractMsg pulls a human-readable message out of a response body without
// assuming it is valid JSON.
func extractMsg(body []byte, fallback string) string {
	var e envelope
	if json.Unmarshal(body, &e) == nil && e.Msg != "" {
		return e.Msg
	}
	return firstNonEmpty(fallback, strings.TrimSpace(string(body)))
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
