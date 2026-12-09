// Package msgraph is the Microsoft Graph v1.0 calendar client for two-way
// calendar sync (PRD 6.2). It signs in with an Entra app registration that
// has the application permission Calendars.ReadWrite, using the client
// credentials grant, and talks only to graph.microsoft.com and
// login.microsoftonline.com. It uses the standard library only.
package msgraph

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	loginBase  = "https://login.microsoftonline.com"
	graphBase  = "https://graph.microsoft.com/v1.0"
	graphScope = "https://graph.microsoft.com/.default"
	// maxBody caps how much of one response the client reads.
	maxBody = 16 << 20
)

// Config holds the runtime credential the admin enters on Connected calendars.
// ClientSecret comes from the secret store and is never logged or printed.
type Config struct {
	TenantID     string
	ClientID     string
	ClientSecret string
	// HTTPClient defaults to http.DefaultClient. Tests pass the fake's client.
	HTTPClient *http.Client
	// Now defaults to time.Now. It decides when a cached token has expired.
	Now func() time.Time
}

// String keeps the secret out of %v and %s output.
func (c Config) String() string {
	return fmt.Sprintf("msgraph.Config{TenantID:%q ClientID:%q ClientSecret:[hidden]}", c.TenantID, c.ClientID)
}

// GoString keeps the secret out of %#v output.
func (c Config) GoString() string { return c.String() }

// LogValue keeps the secret out of slog output.
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(slog.String("tenant_id", c.TenantID), slog.String("client_id", c.ClientID))
}

// Client is safe for concurrent use. It caches one access token and fetches a
// new one when the cached token has expired or Graph rejects it.
type Client struct {
	cfg  Config
	http *http.Client
	now  func() time.Time

	// sem guards token and expires. It's a channel so a caller waiting on
	// another caller's token request can still give up when its ctx ends.
	sem     chan struct{}
	token   string
	expires time.Time
}

// String keeps the secret and the cached token out of %v and %s output.
func (c *Client) String() string { return "msgraph.Client{" + c.cfg.String() + "}" }

// GoString keeps the secret and the cached token out of %#v output.
func (c *Client) GoString() string { return c.String() }

// LogValue keeps the secret and the cached token out of slog output.
func (c *Client) LogValue() slog.Value { return c.cfg.LogValue() }

// New checks the credential's shape and returns a client. It makes no request.
func New(cfg Config) (*Client, error) {
	cfg.TenantID = strings.TrimSpace(cfg.TenantID)
	cfg.ClientID = strings.TrimSpace(cfg.ClientID)
	if cfg.TenantID == "" || cfg.ClientID == "" || cfg.ClientSecret == "" {
		return nil, &Error{Kind: KindConfig, Plain: "Enter the tenant id, client id and client secret from the Entra app registration."}
	}
	switch strings.ToLower(cfg.TenantID) {
	case "consumers", msaTenantID:
		return nil, &Error{Kind: KindPersonalAccount, Plain: personalPlain}
	case "common", "organizations":
		return nil, &Error{Kind: KindConfig, Plain: "Enter your organization's own tenant id, not \"common\" or \"organizations\". It's on the app registration's overview page in Entra."}
	}
	if strings.ContainsAny(cfg.TenantID, "/?#%") {
		return nil, &Error{Kind: KindConfig, Plain: "The tenant id should be a GUID or a domain like example.onmicrosoft.com. Copy it from the app registration's overview page in Entra."}
	}
	c := &Client{cfg: cfg, http: cfg.HTTPClient, now: cfg.Now, sem: make(chan struct{}, 1)}
	if c.http == nil {
		c.http = http.DefaultClient
	}
	if c.now == nil {
		c.now = time.Now
	}
	return c, nil
}

// msaTenantID is the tenant that holds personal Microsoft accounts.
const msaTenantID = "9188040d-6c67-4c5b-b112-36a304b66dad"

type tokenResponse struct {
	TokenType   string `json:"token_type"`
	ExpiresIn   int64  `json:"expires_in"`
	AccessToken string `json:"access_token"`
}

type tokenError struct {
	Error       string `json:"error"`
	Description string `json:"error_description"`
	Codes       []int  `json:"error_codes"`
}

// accessToken returns the cached token, or fetches one when there is none,
// it has expired, or stale names the token Graph just rejected.
func (c *Client) accessToken(ctx context.Context, stale string) (string, error) {
	select {
	case c.sem <- struct{}{}:
	case <-ctx.Done():
		return "", c.networkError(ctx.Err())
	}
	defer func() { <-c.sem }()
	if c.token != "" && c.token != stale && c.now().Before(c.expires) {
		return c.token, nil
	}
	form := url.Values{
		"client_id":     {c.cfg.ClientID},
		"client_secret": {c.cfg.ClientSecret},
		"scope":         {graphScope},
		"grant_type":    {"client_credentials"},
	}
	endpoint := loginBase + "/" + url.PathEscape(c.cfg.TenantID) + "/oauth2/v2.0/token"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	started := c.now()
	resp, err := c.http.Do(req)
	if err != nil {
		return "", c.networkError(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return "", c.networkError(err)
	}
	if resp.StatusCode != http.StatusOK {
		var te tokenError
		_ = json.Unmarshal(body, &te)
		return "", c.scrub(tokenFailure(resp.StatusCode, te), "")
	}
	var tr tokenResponse
	if err := json.Unmarshal(body, &tr); err != nil || tr.AccessToken == "" || !strings.EqualFold(tr.TokenType, "Bearer") {
		return "", &Error{Kind: KindProvider, Status: resp.StatusCode, Plain: "Microsoft sent a sign-in reply Togavsu couldn't read. Try again, and check the tenant id if it keeps happening."}
	}
	c.token = tr.AccessToken
	// The lifetime counts from when the request was sent, so the cached
	// token never outlives the one Microsoft issued.
	c.expires = started.Add(time.Duration(tr.ExpiresIn) * time.Second)
	return c.token, nil
}

// do sends one Graph request. path is relative to the v1.0 root, or a full
// @odata.nextLink or @odata.deltaLink, which must point at Graph. When out is
// non-nil the JSON reply is decoded into it. A 401 gets one retry with a new
// token, since a cached token can be revoked or expire in flight.
func (c *Client) do(ctx context.Context, method, path string, header http.Header, in, out any) (*http.Response, error) {
	target, err := c.resolve(path)
	if err != nil {
		return nil, err
	}
	var payload []byte
	if in != nil {
		if payload, err = json.Marshal(in); err != nil {
			return nil, err
		}
	}
	stale := ""
	for retried := false; ; retried = true {
		tok, err := c.accessToken(ctx, stale)
		if err != nil {
			return nil, err
		}
		var body io.Reader
		if payload != nil {
			body = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, target, body)
		if err != nil {
			return nil, err
		}
		for k, v := range header {
			req.Header[k] = v
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/json")
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, c.networkError(err)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
		resp.Body.Close()
		if err != nil {
			return nil, c.networkError(err)
		}
		if resp.StatusCode == http.StatusUnauthorized && !retried {
			stale = tok
			continue
		}
		if resp.StatusCode >= http.StatusMultipleChoices {
			return resp, c.scrub(graphFailure(resp, data), tok)
		}
		if out != nil && len(data) > 0 {
			if err := json.Unmarshal(data, out); err != nil {
				return resp, &Error{Kind: KindProvider, Status: resp.StatusCode, Plain: "Microsoft sent a reply Togavsu couldn't read. Try again."}
			}
		}
		return resp, nil
	}
}

// resolve turns a relative path or a Graph paging link into a full URL. A
// link to any other host is refused, so the access token never leaves Graph.
func (c *Client) resolve(path string) (string, error) {
	if !strings.HasPrefix(path, "https://") && !strings.HasPrefix(path, "http://") {
		return graphBase + path, nil
	}
	u, err := url.Parse(path)
	if err != nil || u.Scheme != "https" || u.Host != "graph.microsoft.com" || u.User != nil || !strings.HasPrefix(u.Path, "/v1.0/") {
		return "", &Error{Kind: KindBadLink, Plain: "Microsoft sent a paging link outside Microsoft Graph, so Togavsu stopped. Sync the calendar again from the start."}
	}
	return path, nil
}

// scrub removes the client secret and the access token from any provider
// text before it reaches an error message.
func (c *Client) scrub(err *Error, token string) *Error {
	for _, s := range []string{c.cfg.ClientSecret, token} {
		if s != "" {
			err.Message = strings.ReplaceAll(err.Message, s, "[hidden]")
		}
	}
	return err
}

func (c *Client) networkError(err error) *Error {
	return &Error{Kind: KindNetwork, Plain: "Togavsu couldn't reach Microsoft. Check the server's internet connection and try again.", cause: err}
}

func retryAfter(resp *http.Response) time.Duration {
	if resp == nil {
		return 0
	}
	if n, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	return 0
}

func userPath(userID string) (string, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return "", &Error{Kind: KindConfig, Plain: "Choose a Microsoft 365 user for this calendar."}
	}
	if personalAddress(userID) {
		return "", &Error{Kind: KindPersonalAccount, Plain: personalPlain}
	}
	return "/users/" + url.PathEscape(userID), nil
}

func calendarPath(userID, calendarID string) (string, error) {
	p, err := userPath(userID)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(calendarID) == "" {
		return "", &Error{Kind: KindConfig, Plain: "Choose a calendar for this user."}
	}
	return p + "/calendars/" + url.PathEscape(calendarID), nil
}

// personalDomains are Microsoft's consumer mail domains. Application access
// can't reach mailboxes on them.
var personalDomains = []string{"outlook.com", "hotmail.com", "live.com", "msn.com", "passport.com"}

func personalAddress(id string) bool {
	at := strings.LastIndexByte(id, '@')
	if at < 0 {
		return false
	}
	domain := strings.ToLower(id[at+1:])
	for _, d := range personalDomains {
		if domain == d {
			return true
		}
		// Regional variants like hotmail.co.uk, live.fr and outlook.com.au,
		// but not a firm's own host like outlook.example.com.
		rest, ok := strings.CutPrefix(domain, strings.TrimSuffix(d, ".com")+".")
		if ok && regionalSuffix(rest) {
			return true
		}
	}
	return false
}

func regionalSuffix(rest string) bool {
	labels := strings.Split(rest, ".")
	if len(labels) > 2 {
		return false
	}
	for _, l := range labels {
		if len(l) < 2 || len(l) > 3 {
			return false
		}
	}
	return true
}
