package doctender

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"strings"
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
	if port == "" {
		port = "443"
		if u.Scheme == "http" {
			port = "80"
		}
	}
	addr, parseErr := netip.ParseAddr(host)
	var peers []netip.Addr
	switch {
	case local:
		// Local HTTP is only an explicit pinned IP with the standard API base;
		// a plain remote network address never receives an API key.
		if parseErr != nil || addr.Zone() != "" || !inference.LocalIP(addr) || strings.TrimSuffix(u.Path, "/") != "/v1" ||
			u.Scheme != "https" && u.Scheme != "http" || u.Scheme == "http" && expectKey && !addr.IsLoopback() {
			return "", nil, inference.ErrDenied
		}
		peers = []netip.Addr{addr.Unmap()}
	default:
		if u.Scheme != "https" || !expectKey {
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
		if parseErr == nil {
			if addr.Zone() != "" || !netpolicy.PublicIP(net.IP(addr.AsSlice())) {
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
				if !ok || ip.Zone != "" || !netpolicy.PublicIP(ip.IP) {
					return "", nil, inference.ErrDenied
				}
				peers = append(peers, v.Unmap())
			}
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
				return nil, inference.ErrRetryableProvider
			},
		},
	}
	return strings.TrimSuffix(u.String(), "/"), client, nil
}

type pasuRoundTripper struct {
	transport       *http.Transport
	authorize       func(context.Context) (string, error)
	intent          func(context.Context) error
	provider        string
	model           string
	expectKey       bool
	status          int
	key             string
	started         bool
	networkDeadline bool
	written         atomic.Bool
	capture         bool
	replyRead       bool
	structuredReply bool
	reply           pasuWireReply
}

type pasuWireReply struct {
	Error json.RawMessage `json:"error"`
	Model *string         `json:"model"`
	Usage struct {
		Prompt     *int `json:"prompt_tokens"`
		Completion *int `json:"completion_tokens"`
		Input      *int `json:"input_tokens"`
		Output     *int `json:"output_tokens"`
	} `json:"usage"`
	valid bool
}

// PasuAttemptFacts reports only safe typed facts. Missing usage is not zero;
// a reported model is distinct from the approved request's model.
type PasuAttemptFacts struct {
	Sent             bool   `json:"sent"`
	WireState        string `json:"wire_state"`
	ModelReported    bool   `json:"model_reported"`
	ModelMatched     bool   `json:"model_matched"`
	UsageReported    bool   `json:"usage_reported"`
	PromptTokens     *int   `json:"prompt_tokens,omitempty"`
	CompletionTokens *int   `json:"completion_tokens,omitempty"`
}

func (p *pasuRoundTripper) facts() (PasuAttemptFacts, bool) {
	f := PasuAttemptFacts{Sent: p.written.Load(), WireState: "not_sent"}
	if f.Sent {
		f.WireState = "request_written"
	} else if p.started {
		f.WireState = "uncertain"
	}
	f.ModelReported = p.reply.Model != nil
	f.ModelMatched = f.ModelReported && *p.reply.Model == p.model
	if !p.reply.valid {
		return f, false
	}
	in, out := p.reply.Usage.Prompt, p.reply.Usage.Completion
	if p.provider == ProviderAnthropic {
		in, out = p.reply.Usage.Input, p.reply.Usage.Output
	}
	valid := func(n *int) bool { return n == nil || *n >= zero && *n <= domain.PasuInferenceMaxReportedTokens }
	if !valid(in) || !valid(out) {
		return f, false
	}
	f.PromptTokens, f.CompletionTokens = in, out
	f.UsageReported = in != nil && out != nil
	return f, true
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
	host, port := r.URL.Hostname(), r.URL.Port()
	if port == "" {
		port = "443"
		if r.URL.Scheme == "http" {
			port = "80"
		}
	}
	addr := net.JoinHostPort(host, port)
	// The supplied dialer only uses the vetted peers collected at URL validation.
	conn, err := p.transport.DialContext(ctx, "tcp", addr)
	if err != nil {
		p.networkDeadline = errors.Is(ctx.Err(), context.DeadlineExceeded)
		return nil, err
	}
	transferred := false
	defer func() {
		if !transferred {
			_ = conn.Close()
		}
	}()
	if r.URL.Scheme == "https" {
		tlsConn := tls.Client(conn, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
		conn = tlsConn
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			p.networkDeadline = errors.Is(ctx.Err(), context.DeadlineExceeded)
			return nil, err
		}
	}
	// TCP/TLS are now established with the vetted host. Persist intent before
	// any HTTP bytes; recheck live scope, evidence and credentials after the
	// intent commit, on the same already-connected peer.
	if p.intent != nil {
		if err := p.intent(ctx); err != nil {
			return nil, err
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
		p.replyRead = true
		trimmed := bytes.TrimSpace(raw)
		p.structuredReply = bytes.HasPrefix(trimmed, []byte("{")) || bytes.HasPrefix(trimmed, []byte("["))
		var attribution struct {
			Model *string `json:"model"`
		}
		modelErr := json.Unmarshal(raw, &attribution)
		p.reply.valid = json.Unmarshal(raw, &p.reply) == nil && modelErr == nil
		p.reply.Model = attribution.Model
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
	wire := &pasuRoundTripper{transport: client.Transport.(*http.Transport), authorize: authorize, intent: intent, provider: provider, model: d.Model, expectKey: d.Connection.CredentialRef != "", capture: true}
	defer func() { facts, _ = wire.facts() }()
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
	facts, validUsage := wire.facts()
	if err != nil {
		if ctx.Err() != nil {
			if wire.networkDeadline {
				return Response{}, PasuAttemptFacts{}, inference.ErrRetryableProvider
			}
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
		case facts.ModelReported && !facts.ModelMatched || wire.structuredReply && !validUsage:
			return Response{}, facts, inference.ErrProvider
		case !wire.started && errors.Is(err, inference.ErrRetryableProvider):
			return Response{}, facts, inference.ErrRetryableProvider
		// Only explicit rate limiting is retryable once a request has
		// been sent. Server and gateway errors can conceal upstream work.
		case wire.replyRead && wire.status == http.StatusTooManyRequests:
			return Response{}, facts, inference.ErrRetryableProvider
		default:
			return Response{}, facts, inference.ErrProvider
		}
	}
	if !validUsage || facts.ModelReported && !facts.ModelMatched || pasuProviderError(wire.reply.Error) {
		return Response{}, facts, inference.ErrProvider
	}
	// A missing counter remains absent in typed facts and usage history.
	// The request response retains whichever provider counts were reported.
	ans.PromptTokens, ans.CompletionTokens = zero, zero
	if facts.PromptTokens != nil {
		ans.PromptTokens = *facts.PromptTokens
	}
	if facts.CompletionTokens != nil {
		ans.CompletionTokens = *facts.CompletionTokens
	}
	if strings.TrimSpace(ans.Text) == "" {
		// A 2xx body with no answer can be a refusal/content filter, even
		// when metered. Only an explicit retryable wire failure qualifies.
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
	provider, err := pasuProvider(c)
	if err != nil {
		return nil, false, err
	}
	caller := ctx
	ctx, cancel := context.WithTimeout(caller, p.Timeout)
	defer cancel()
	expectKey := c.CredentialRef != ""
	base, client, err := p.client(ctx, c, expectKey)
	if err != nil {
		if caller.Err() != nil {
			return nil, false, caller.Err()
		}
		if ctx.Err() != nil {
			return nil, false, inference.ErrProvider
		}
		return nil, false, err
	}
	wire := &pasuRoundTripper{transport: client.Transport.(*http.Transport), authorize: authorize, provider: provider, expectKey: expectKey}
	client.Transport = wire
	return discoverPasuPages(caller, ctx, client, wire, base, provider)
}

func discoverPasuPages(caller, ctx context.Context, client *http.Client, wire *pasuRoundTripper, base, provider string) ([]string, bool, error) {
	seen := map[string]bool{}
	cursors := map[string]bool{}
	ids := []string{}
	cursor := ""
	for range domain.PasuInferenceCatalogMaxPages {
		path := base + "/models"
		if cursor != "" {
			path += "?after_id=" + url.QueryEscape(cursor)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
		if err != nil {
			return nil, false, inference.ErrConfig
		}
		resp, err := client.Do(req)
		if errors.Is(err, inference.ErrDenied) {
			return nil, false, inference.ErrDenied
		}
		if err != nil {
			if caller.Err() != nil {
				return nil, false, caller.Err()
			}
			return nil, false, inference.ErrProvider
		}
		raw, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		var out struct {
			Data    *[]struct{ ID string } `json:"data"`
			Error   json.RawMessage        `json:"error"`
			HasMore *bool                  `json:"has_more"`
			Next    string                 `json:"next"`
			LastID  string                 `json:"last_id"`
		}
		if resp.StatusCode != http.StatusOK || err != nil || len(raw) > domain.PasuInferenceReplyMaxBytes ||
			json.Unmarshal(raw, &out) != nil || out.Data == nil || pasuProviderError(out.Error) {
			if caller.Err() != nil {
				return nil, false, caller.Err()
			}
			return nil, false, inference.ErrProvider
		}
		for _, v := range *out.Data {
			if !inference.ValidModelID(v.ID) || wire.key != "" && strings.Contains(v.ID, wire.key) {
				return nil, false, inference.ErrProvider
			}
			if !seen[v.ID] {
				seen[v.ID] = true
				ids = append(ids, v.ID)
			}
		}
		if provider == ProviderAnthropic && out.HasMore == nil {
			return nil, false, inference.ErrProvider
		}
		hasMore := out.HasMore != nil && *out.HasMore
		if !hasMore && out.Next == "" {
			return ids, true, nil
		}
		// Claude documents after_id/last_id. OpenAI's model list has
		// no documented cursor. Never request provider-supplied URLs.
		if provider != ProviderAnthropic || !hasMore {
			return ids, false, nil
		}
		page := *out.Data
		if len(page) == 0 || out.LastID != page[len(page)-one].ID || cursors[out.LastID] {
			return nil, false, inference.ErrProvider
		}
		cursor = out.LastID
		cursors[cursor] = true
	}
	return ids, false, nil
}
