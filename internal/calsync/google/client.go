// Package google is Togavsu's Google Calendar API v3 client for calendar sync (PRD 6).
//
// It signs in the way Unified does: a service account key entered by the admin at runtime,
// a JWT bearer grant with the calendar scope, and optional domain-wide delegation, where the
// JWT's sub claim names the Workspace user whose calendar Togavsu reaches. It uses the
// standard library only and keeps no state but cached access tokens.
//
// The key, the signed assertion and access tokens never appear in an error, a log line or
// a formatted value of any type in this package.
package google

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Config sets up a Client.
type Config struct {
	// Key is the service account key file (JSON) from Google Cloud, read from the secret
	// store at runtime. It is parsed once and not kept as bytes.
	Key []byte
	// HTTP sends every request. Nil uses http.DefaultClient. No request deadline is added.
	HTTP *http.Client
	// BaseURL, TokenURL and ReportsURL override Google's addresses. Tests point them at
	// the fake.
	BaseURL, TokenURL, ReportsURL string
	// Now is the clock for JWT times and token expiry. Nil uses time.Now.
	Now func() time.Time
}

// Client calls the Calendar API as the service account, or as one Workspace user through
// domain-wide delegation (see As). It is safe for concurrent use.
type Client struct {
	sa       *serviceAccount
	subject  string
	scope    string // CalendarScope, or ReportsScope for the audit log lookup
	tokens   *tokenCache
	http     *http.Client
	base     string
	reports  string // the Reports API root
	tokenURL string
	now      func() time.Time
}

// New parses the key and returns a client acting as the service account itself.
func New(cfg Config) (*Client, error) {
	sa, err := parseKey(cfg.Key)
	if err != nil {
		return nil, err
	}
	c := &Client{sa: sa, scope: CalendarScope, tokens: &tokenCache{tokens: map[string]token{}, inflight: map[string]chan struct{}{}}, http: cfg.HTTP,
		base: BaseURL, reports: ReportsURL, tokenURL: TokenURL, now: cfg.Now}
	if c.http == nil {
		c.http = http.DefaultClient
	}
	if cfg.BaseURL != "" {
		c.base = strings.TrimRight(cfg.BaseURL, "/")
	}
	if cfg.TokenURL != "" {
		c.tokenURL = cfg.TokenURL
	}
	if cfg.ReportsURL != "" {
		c.reports = strings.TrimRight(cfg.ReportsURL, "/")
	}
	if c.now == nil {
		c.now = time.Now
	}
	return c, nil
}

// As returns a client that acts for a Workspace user through domain-wide delegation: the
// JWT's sub claim is set to email. An empty email returns a client acting as the service
// account. The returned client shares this one's token cache.
func (c *Client) As(email string) *Client {
	d := *c
	d.subject = strings.TrimSpace(email)
	return &d
}

// ServiceAccountEmail is the service account's address. Admins share calendars with it.
func (c *Client) ServiceAccountEmail() string { return c.sa.email }

// ServiceAccountClientID is the numeric client id the Google Admin console asks for when
// setting up domain-wide delegation.
func (c *Client) ServiceAccountClientID() string { return c.sa.clientID }

// Subject is the delegated user, or "" when acting as the service account.
func (c *Client) Subject() string { return c.subject }

// String and GoString keep the key and tokens out of any formatted output.
func (c *Client) String() string {
	if c.subject != "" {
		return "google.Client(" + c.sa.email + " as " + c.subject + ")"
	}
	return "google.Client(" + c.sa.email + ")"
}

// GoString implements fmt.GoStringer for %#v.
func (c *Client) GoString() string { return c.String() }

// Format implements fmt.Formatter so %v, %+v and %#v all print String.
func (c *Client) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, c.String()) }

// call sends one Calendar API request and decodes a 2xx JSON answer into out (when out is
// not nil). A 401 drops the cached token and the request is sent once more with a new one.
func (c *Client) call(ctx context.Context, op, method, path string, q url.Values, header http.Header, in, out any) (*http.Response, error) {
	var body []byte
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, localError(op, KindInvalid, "Togavsu couldn't put this request into the form Google takes, so nothing was sent to Google.")
		}
		body = b
	}
	u := c.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var resp *http.Response
	retried := false
	for {
		tok, err := c.accessToken(ctx)
		if err != nil {
			return nil, err
		}
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, u, rd)
		if err != nil {
			return nil, c.networkError(op, err)
		}
		for k, v := range header {
			req.Header[k] = v
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/json")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err = c.http.Do(req)
		if err != nil {
			return nil, c.networkError(op, err)
		}
		if resp.StatusCode == http.StatusUnauthorized && !retried {
			retried = true
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			c.dropToken(tok)
			continue
		}
		break
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return resp, c.fromResponse(op, resp)
	}
	if out != nil && resp.StatusCode != http.StatusNoContent {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return resp, &Error{Op: op, Kind: KindServer, HTTPStatus: resp.StatusCode, Subject: c.subject, Account: c.sa.email}
		}
	}
	return resp, nil
}

// calPath builds /calendars/{id}/... with each segment escaped.
func calPath(calendarID string, rest ...string) string {
	p := "/calendars/" + url.PathEscape(calendarID)
	for _, r := range rest {
		p += "/" + url.PathEscape(r)
	}
	return p
}
