package doctender

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/netpolicy"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

// PasuTransport makes one request to one pinned, already-approved connection.
// It never reads legacy fallback settings. Its resolver and dialer are only
// injectable from trusted server/test code.
type PasuTransport struct {
	Timeout time.Duration
	Resolve func(context.Context, string) ([]net.IPAddr, error)
	Dial    func(context.Context, string, string) (net.Conn, error)
	// Nil uses the platform's normal certificate trust.
	RootCAs *x509.CertPool
}

func pasuProvider(c inference.Connection) (string, error) {
	switch c.Provider {
	case inference.OpenAI:
		return ProviderOpenAI, nil
	case inference.Anthropic:
		return ProviderAnthropic, nil
	case inference.Compatible:
		return ProviderCompatible, nil
	case inference.Local:
		return ProviderLocal, nil
	default:
		return "", inference.ErrConfig
	}
}

// localRouter pins HTTP peers without changing the configured API path.
func (r *Router) localRouter(ctx context.Context, provider, base string) (*Router, error) {
	if r.BaseURLs[provider] != "" {
		return r, nil
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" {
		return r, nil
	}
	if provider != ProviderLocal && provider != ProviderCompatible {
		return nil, inference.ErrDenied
	}
	c := inference.Connection{Provider: inference.Local}
	if !c.AllowsLocalHTTP(u) {
		if provider != ProviderLocal {
			return nil, inference.ErrDenied
		}
		allow, err := r.get(ctx, "ai.allow_private_http")
		if err != nil {
			return nil, err
		}
		c.AllowPrivateHTTP = allow == "true"
	}
	u.Path = "/v1"
	c.BaseURL = u.String()
	deadline, ok := ctx.Deadline()
	if !ok {
		return nil, inference.ErrConfig
	}
	_, client, err := (PasuTransport{Timeout: time.Until(deadline)}).client(ctx, c, false)
	if err != nil {
		return nil, err
	}
	copyRouter := *r
	copyRouter.HTTP = client
	return &copyRouter, nil
}

func (p PasuTransport) client(ctx context.Context, c inference.Connection, expectKey bool) (string, *http.Client, error) {
	if demo.Enabled {
		return "", nil, inference.ErrDenied
	}
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	if p.Timeout <= zeroDuration {
		return "", nil, inference.ErrConfig
	}
	u, err := url.Parse(c.BaseURL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" ||
		u.RawPath != "" || u.Path != strings.TrimSpace(u.Path) {
		return "", nil, inference.ErrConfig
	}
	local := c.Provider == inference.Local
	host := u.Hostname()
	port := u.Port()
	if u.Scheme != "https" && !c.AllowsLocalHTTP(u) {
		return "", nil, inference.ErrDenied
	}
	if port == "" {
		port = "443"
		if u.Scheme == "http" {
			port = "80"
		}
	}
	addr, parseErr := netip.ParseAddr(host)
	if local && strings.EqualFold(host, "localhost") {
		addr, parseErr = netip.ParseAddr("127.0.0.1")
	}
	if local {
		if strings.TrimSuffix(u.Path, "/") != "/v1" || parseErr != nil && !inference.LocalDNSName(host) {
			return "", nil, inference.ErrDenied
		}
	} else {
		if !expectKey {
			return "", nil, inference.ErrDenied
		}
		switch c.Provider {
		case inference.OpenAI:
			if u.Host != "api.openai.com" || u.Path != "/v1" {
				return "", nil, inference.ErrDenied
			}
		case inference.Anthropic:
			if u.Host != "api.anthropic.com" || u.Path != "/v1" {
				return "", nil, inference.ErrDenied
			}
		case inference.Compatible:
		default:
			return "", nil, inference.ErrDenied
		}
	}
	var peers []netip.Addr
	if parseErr == nil {
		if addr.Zone() != "" || local && !inference.LocalIP(addr) || !local && !netpolicy.PublicIP(net.IP(addr.AsSlice())) {
			return "", nil, inference.ErrDenied
		}
		peers = []netip.Addr{addr.Unmap()}
	} else {
		lookup := p.Resolve
		if lookup == nil {
			lookup = net.DefaultResolver.LookupIPAddr
		}
		ips, err := lookup(ctx, host)
		if err != nil || len(ips) == 0 {
			if ctx.Err() != nil {
				return "", nil, ctx.Err()
			}
			return "", nil, inference.ErrProvider
		}
		for _, ip := range ips {
			v, ok := netip.AddrFromSlice(ip.IP)
			if !ok || ip.Zone != "" || local && !inference.LocalTailnetIP(v) || !local && !netpolicy.PublicIP(ip.IP) {
				return "", nil, inference.ErrDenied
			}
			peers = append(peers, v.Unmap())
		}
	}
	dial := p.Dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	client := &http.Client{
		Timeout:       p.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DisableKeepAlives: true,
			// Proxy is intentionally nil. Resolve once and dial only those vetted
			// bytes; the TLS host identity still comes from the original URL.
			DialContext: func(ctx context.Context, network, target string) (net.Conn, error) {
				h, p, err := net.SplitHostPort(target)
				if err != nil || !strings.EqualFold(h, host) || p != port {
					return nil, inference.ErrDenied
				}
				for _, ip := range peers {
					c, err := dial(ctx, network, net.JoinHostPort(ip.String(), port))
					if err == nil {
						return c, nil
					}
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
				}
				return nil, inference.ErrProvider
			},
		},
	}
	return strings.TrimSuffix(u.String(), "/"), client, nil
}

type pasuRoundTripper struct {
	plainHTTP  bool
	transport  *http.Transport
	authorize  func(context.Context) (string, error)
	intent     func(context.Context) error
	provider   string
	model      string
	expectKey  bool
	rootCAs    *x509.CertPool
	status     int
	key        string
	started    bool
	written    atomic.Bool
	capture    bool
	reply      pasuWireReply
	intentOnce sync.Once
	intentErr  error
}

type pasuWireReply struct {
	Error json.RawMessage `json:"error"`
	Model *string         `json:"model"`
}

// PasuAttemptFacts reports only the safe typed delivery-state and model
// attribution facts dispatch validation needs. A reported model is distinct
// from the approved request's model.
type PasuAttemptFacts struct {
	Sent          bool   `json:"sent"`
	WireState     string `json:"wire_state"`
	ModelReported bool   `json:"model_reported"`
	ModelMatched  bool   `json:"model_matched"`
}

func (p *pasuRoundTripper) facts() PasuAttemptFacts {
	f := PasuAttemptFacts{Sent: p.written.Load(), WireState: "not_sent"}
	if f.Sent {
		f.WireState = "request_written"
	} else if p.started {
		f.WireState = "uncertain"
	}
	f.ModelReported = p.reply.Model != nil
	f.ModelMatched = f.ModelReported && *p.reply.Model == p.model
	return f
}

type pasuBoundedBody struct {
	io.Reader
	io.Closer
}

func (p *pasuRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	ctx := r.Context()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.authorize == nil {
		return nil, inference.ErrDenied
	}
	initial, err := p.authorize(ctx)
	if err != nil {
		return nil, err
	}
	if p.expectKey != (initial != "") {
		return nil, inference.ErrDenied
	}
	scheme := "https"
	if p.plainHTTP && p.provider == ProviderLocal {
		scheme = "http"
	}
	if r.URL.Scheme != scheme {
		return nil, inference.ErrDenied
	}
	host, port := r.URL.Hostname(), r.URL.Port()
	if port == "" {
		port = "443"
		if scheme == "http" {
			port = "80"
		}
	}
	addr := net.JoinHostPort(host, port)
	// The supplied dialer only uses the vetted peers collected at URL validation.
	conn, err := p.transport.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	transferred := false
	defer func() {
		if !transferred {
			_ = conn.Close()
		}
	}()
	if scheme == "https" {
		tlsConn := tls.Client(conn, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, RootCAs: p.rootCAs})
		conn = tlsConn
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			return nil, err
		}
	}
	// TCP and any required TLS are now established with the vetted host. Persist intent before
	// any HTTP bytes; recheck live scope, evidence and credentials after the
	// intent commit, on the same already-connected peer.
	if p.intent != nil {
		p.intentOnce.Do(func() {
			p.intentErr = p.intent(ctx)
		})
		if p.intentErr != nil {
			return nil, p.intentErr
		}
	}
	key, err := p.authorize(ctx)
	if err != nil {
		return nil, err
	}
	if key != initial || p.expectKey != (key != "") {
		return nil, inference.ErrDenied
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.key = key
	trace := &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
		if info.Err == nil {
			p.written.Store(true)
		}
	}}
	req := r.Clone(httptrace.WithClientTrace(ctx, trace))
	(&Router{}).auth(req, p.provider, key)
	// The real transport receives exactly one already connected connection.
	// It cannot open another socket or reuse a pooled connection.
	var handed atomic.Bool
	oneShot := func(_ context.Context, _ string, target string) (net.Conn, error) {
		if target != addr || !handed.CompareAndSwap(false, true) {
			return nil, inference.ErrDenied
		}
		return conn, nil
	}
	t := &http.Transport{DisableKeepAlives: true, DialContext: oneShot, DialTLSContext: oneShot}
	p.started = true
	resp, err := t.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	p.status = resp.StatusCode
	if p.capture {
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, int64(domain.PasuInferenceReplyMaxBytes)+int64(one)))
		_ = resp.Body.Close()
		if readErr != nil || len(raw) > domain.PasuInferenceReplyMaxBytes {
			return nil, inference.ErrProvider
		}
		// Record only reply attribution for dispatch evidence; a reply that
		// does not parse reports no model at all.
		var reply pasuWireReply
		if json.Unmarshal(raw, &reply) == nil {
			p.reply = reply
		}
		resp.Body = io.NopCloser(bytes.NewReader(raw))
	} else {
		resp.Body = pasuBoundedBody{io.LimitReader(resp.Body, int64(domain.PasuInferenceReplyMaxBytes)+int64(one)), resp.Body}
		transferred = true
	}
	return resp, nil
}

// Call selects exactly one vetted named connection. It reuses the existing
// provider wire formats without using Router.Call or its fallback behavior.
func (p PasuTransport) Call(ctx context.Context, d inference.Dispatch, authorize func(context.Context) (string, error), intent func(context.Context) error, req Request) (ans Response, facts PasuAttemptFacts, err error) {
	// This one-shot adapter is text/vision chat only; speech/media exports
	// must not silently route through a capability they did not approve.
	if req.Task == TaskTranscription {
		return Response{}, PasuAttemptFacts{WireState: "not_sent"}, inference.ErrConfig
	}
	provider, err := pasuProvider(d.Connection)
	if err != nil {
		return Response{}, PasuAttemptFacts{WireState: "not_sent"}, err
	}
	ctx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()
	base, client, err := p.client(ctx, d.Connection, d.Connection.CredentialRef != "")
	if err != nil {
		return Response{}, PasuAttemptFacts{WireState: "not_sent"}, err
	}
	wire := &pasuRoundTripper{plainHTTP: strings.HasPrefix(base, "http://"), transport: client.Transport.(*http.Transport), authorize: authorize, intent: intent, provider: provider, model: d.Model, expectKey: d.Connection.CredentialRef != "", rootCAs: p.RootCAs, capture: true}
	defer func() { facts = wire.facts() }()
	client.Transport = wire
	r := &Router{HTTP: client}
	route := Route{Provider: provider, Model: d.Model}
	if req.System != "" {
		req.System += "\n\n" + dataRule
	}
	if provider == ProviderAnthropic {
		ans, err = r.anthropic(ctx, base, "", route, req)
	} else {
		ans, err = r.chat(ctx, base, "", route, req)
	}
	facts = wire.facts()
	if err != nil {
		if ctx.Err() != nil {
			return Response{}, PasuAttemptFacts{}, ctx.Err()
		}
		switch {
		case errors.Is(err, inference.ErrConfig):
			return Response{}, PasuAttemptFacts{}, inference.ErrConfig
		case errors.Is(err, inference.ErrDenied):
			return Response{}, PasuAttemptFacts{}, inference.ErrDenied
		case wire.started && !wire.written.Load() && wire.status == zero:
			// An ambiguous partial write is not automatically replayed.
			return Response{}, PasuAttemptFacts{}, inference.ErrProvider
		default:
			return Response{}, facts, inference.ErrProvider
		}
	}
	if facts.ModelReported && !facts.ModelMatched || pasuProviderError(wire.reply.Error) {
		return Response{}, facts, inference.ErrProvider
	}
	if strings.TrimSpace(ans.Text) == "" {
		// A 2xx body with no answer can be a refusal or content filter.
		return Response{}, facts, inference.ErrProvider
	}
	// A compatible endpoint must not turn a write-only connection secret
	// into staff-visible output. Keep only the safe attempt accounting.
	if wire.key != "" {
		if strings.Contains(ans.Text, wire.key) {
			return Response{}, facts, inference.ErrProvider
		}
		for _, segment := range ans.Segments {
			if strings.Contains(segment.Speaker, wire.key) || strings.Contains(segment.Text, wire.key) {
				return Response{}, facts, inference.ErrProvider
			}
		}
	}
	ans.Provider, ans.Model = provider, d.Model
	return ans, facts, nil
}

func pasuProviderError(raw json.RawMessage) bool {
	return len(raw) != 0 && string(raw) != "null"
}

// Discover reads only model identifiers, not model input, using the same
// vetted network boundary. It never upgrades or grants route privacy.
func (p PasuTransport) Discover(ctx context.Context, c inference.Connection, authorize func(context.Context) (string, error)) ([]string, error) {
	ids, _, err := p.DiscoverCatalog(ctx, c, authorize)
	return ids, err
}

// DiscoverCatalog also reports whether absence from this response can be
// treated as evidence that a model is unavailable.
func (p PasuTransport) DiscoverCatalog(ctx context.Context, c inference.Connection, authorize func(context.Context) (string, error)) ([]string, bool, error) {
	ids, _, complete, err := p.DiscoverCatalogMetadata(ctx, c, authorize)
	return ids, complete, err
}

// DiscoverCatalogMetadata discovers model IDs alongside any provider-advertised
// effort options per model ID. Only valid, explicitly advertised effort tokens
// are retained; nothing is inferred or synthesized.
func (p PasuTransport) DiscoverCatalogMetadata(ctx context.Context, c inference.Connection, authorize func(context.Context) (string, error)) ([]string, map[string][]string, bool, error) {
	provider, err := pasuProvider(c)
	if err != nil {
		return nil, nil, false, err
	}
	caller := ctx
	ctx, cancel := context.WithTimeout(caller, p.Timeout)
	defer cancel()
	expectKey := c.CredentialRef != ""
	base, client, err := p.client(ctx, c, expectKey)
	if err != nil {
		if caller.Err() != nil {
			return nil, nil, false, caller.Err()
		}
		if ctx.Err() != nil {
			return nil, nil, false, inference.ErrProvider
		}
		return nil, nil, false, err
	}
	wire := &pasuRoundTripper{plainHTTP: strings.HasPrefix(base, "http://"), transport: client.Transport.(*http.Transport), authorize: authorize, provider: provider, expectKey: expectKey, rootCAs: p.RootCAs}
	client.Transport = wire
	return discoverPasuPages(caller, ctx, client, wire, base, provider)
}

type pasuDiscoveredModel struct {
	ID               string   `json:"id"`
	Efforts          []string `json:"efforts"`
	SupportedEfforts []string `json:"supported_efforts"`
	ReasoningEfforts []string `json:"reasoning_efforts"`
	Capabilities     *struct {
		Efforts          []string `json:"efforts"`
		SupportedEfforts []string `json:"supported_efforts"`
		ReasoningEfforts []string `json:"reasoning_efforts"`
	} `json:"capabilities"`
}

func (m pasuDiscoveredModel) advertisedEfforts(secret string) ([]string, bool) {
	raw := m.Efforts
	if len(raw) == 0 {
		raw = m.SupportedEfforts
	}
	if len(raw) == 0 {
		raw = m.ReasoningEfforts
	}
	if len(raw) == 0 && m.Capabilities != nil {
		switch {
		case len(m.Capabilities.Efforts) > 0:
			raw = m.Capabilities.Efforts
		case len(m.Capabilities.SupportedEfforts) > 0:
			raw = m.Capabilities.SupportedEfforts
		case len(m.Capabilities.ReasoningEfforts) > 0:
			raw = m.Capabilities.ReasoningEfforts
		}
	}
	if len(raw) == 0 {
		return nil, true
	}
	if len(raw) > domain.PasuInferenceMaxEfforts {
		return nil, false
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if secret != "" && strings.Contains(item, secret) {
			return nil, false
		}
		e := strings.ToLower(strings.TrimSpace(item))
		if !inference.ValidEffort(e) {
			continue
		}
		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	return out, true
}

func discoverPasuPages(caller, ctx context.Context, client *http.Client, wire *pasuRoundTripper, base, provider string) ([]string, map[string][]string, bool, error) {
	seen := map[string]bool{}
	cursors := map[string]bool{}
	ids := []string{}
	efforts := map[string][]string{}
	cursor := ""
	for range domain.PasuInferenceCatalogMaxPages {
		path := base + "/models"
		if cursor != "" {
			path += "?after_id=" + url.QueryEscape(cursor)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
		if err != nil {
			return nil, nil, false, inference.ErrConfig
		}
		resp, err := client.Do(req)
		if errors.Is(err, inference.ErrDenied) {
			return nil, nil, false, inference.ErrDenied
		}
		if err != nil {
			if caller.Err() != nil {
				return nil, nil, false, caller.Err()
			}
			return nil, nil, false, inference.ErrProvider
		}
		raw, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		var out struct {
			Data    *[]pasuDiscoveredModel `json:"data"`
			Error   json.RawMessage        `json:"error"`
			HasMore *bool                  `json:"has_more"`
			Next    string                 `json:"next"`
			LastID  string                 `json:"last_id"`
		}
		if resp.StatusCode != http.StatusOK || err != nil || len(raw) > domain.PasuInferenceReplyMaxBytes ||
			json.Unmarshal(raw, &out) != nil || out.Data == nil || pasuProviderError(out.Error) {
			if caller.Err() != nil {
				return nil, nil, false, caller.Err()
			}
			return nil, nil, false, inference.ErrProvider
		}
		for _, v := range *out.Data {
			if !inference.ValidModelID(v.ID) || wire.key != "" && strings.Contains(v.ID, wire.key) {
				return nil, nil, false, inference.ErrProvider
			}
			if !seen[v.ID] {
				seen[v.ID] = true
				ids = append(ids, v.ID)
			}
			modelEfforts, ok := v.advertisedEfforts(wire.key)
			if !ok {
				return nil, nil, false, inference.ErrProvider
			}
			efforts[v.ID] = modelEfforts
		}
		if provider == ProviderAnthropic && out.HasMore == nil {
			return nil, nil, false, inference.ErrProvider
		}
		hasMore := out.HasMore != nil && *out.HasMore
		if !hasMore && out.Next == "" {
			return ids, efforts, true, nil
		}
		// Claude documents after_id/last_id. OpenAI's model list has
		// no documented cursor. Never request provider-supplied URLs.
		if provider != ProviderAnthropic || !hasMore {
			return ids, efforts, false, nil
		}
		page := *out.Data
		if len(page) == 0 || out.LastID != page[len(page)-one].ID || cursors[out.LastID] {
			return nil, nil, false, inference.ErrProvider
		}
		cursor = out.LastID
		cursors[cursor] = true
	}
	return ids, efforts, false, nil
}
