package doctender

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/harness"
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
	// Harness answers for accounts signed in on a provider's website.
	Harness Harness
}

// Harness is what this package needs of harness.Manager.
type Harness interface {
	Models(ctx context.Context, endpoint string) ([]harness.Model, error)
	Call(ctx context.Context, endpoint string, req harness.Request) (harness.Reply, error)
	Transcribe(ctx context.Context, endpoint string, r harness.Recording) ([]byte, error)
	Decide(ctx context.Context, endpoint string, q harness.Question) (harness.Decided, error)
}

// ErrKeyRefused means the provider turned the saved key away.
var ErrKeyRefused = errors.New("the provider refused the key")

// Refusal says in plain words why a provider turned a key away. The words are ours: a
// provider's own text can hold the key or an account number.
type Refusal string

func (r Refusal) Error() string { return string(r) }

// refusals are the reasons providers give, by what their answers say.
var refusals = []struct {
	google bool // only Google says it this way
	says   []string
	why    Refusal
}{
	{true, []string{"free_tier", "freetier"}, "Google counts this key as free plan. That plan doesn't cover this model, or its limit is used up, and Google may use what you send on it. Turn on billing for the key's project in Google AI Studio."},
	{false, []string{"leaked"}, "The provider blocked this key because it was found somewhere public. Make a new key and use that one."},
	{true, []string{"service_disabled", "has not been used in project"}, "The Gemini API is switched off for the project this key belongs to. Turn it on in Google Cloud, or make a key in Google AI Studio."},
	{true, []string{"_blocked", "are blocked"}, "This key's own limits keep Togavsu out. In the key's settings, allow the Gemini API and take off any limit to certain websites or addresses."},
	{true, []string{"denied access"}, "Google has restricted the project this key belongs to. Google AI Studio shows why. It may need a payment method."},
	{false, []string{"location is not supported"}, "The provider doesn't offer this service where this server is."},
	{false, []string{"prepay", "credit balance", "insufficient_quota"}, "The provider took the key, but its account is out of credit. Add credit there, then try again."},
}

// refused tells why a provider turned a request away, as far as its answer says. A list of
// models can only fail for the key, and a question can also fail for its model.
func refused(base string, status int, raw []byte, list bool) error {
	err := errors.Join(inference.ErrProvider, fmt.Errorf("HTTP %d", status))
	said := strings.ToLower(string(raw))
	for _, r := range refusals {
		if (base == geminiBase || !r.google) && slices.ContainsFunc(r.says, func(s string) bool { return strings.Contains(said, s) }) {
			return errors.Join(err, ErrKeyRefused, r.why)
		}
	}
	switch {
	case status == http.StatusPaymentRequired:
		return errors.Join(err, ErrKeyRefused, refusals[len(refusals)-one].why)
	case status == http.StatusTooManyRequests:
		return errors.Join(err, Refusal("The provider took the key, but its limit is used up for now. Try again later, or use a key from a paid plan."))
	case status == http.StatusUnauthorized, list && (status == http.StatusForbidden || status == http.StatusBadRequest): // Gemini answers 400 to a wrong key
		return errors.Join(err, ErrKeyRefused)
	case list:
		return err
	case status == http.StatusForbidden, status == http.StatusNotFound:
		return errors.Join(err, Refusal("The provider took the key, but doesn't offer this model to its account."))
	case status == http.StatusBadRequest:
		return errors.Join(err, Refusal("The provider did not accept the request."))
	case status >= http.StatusInternalServerError:
		return errors.Join(err, Refusal("The provider has a problem of its own right now. Try again in a few minutes."))
	}
	return err
}

// CheckKey asks for a model that does not exist. A provider that lists its models to
// everyone still checks the key first, so only a wrong key is refused here. Nothing is
// generated or billed.
func (p PasuTransport) CheckKey(ctx context.Context, c inference.Connection, authorize func(context.Context) (string, error)) error {
	ctx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()
	base, client, err := p.client(ctx, c, true)
	if err != nil {
		return err
	}
	provider, err := pasuProvider(c)
	if err != nil {
		return err
	}
	wire := &pasuRoundTripper{transport: client.Transport.(*http.Transport), authorize: authorize, provider: provider, expectKey: true, rootCAs: p.RootCAs}
	client.Transport = wire
	r := &Router{HTTP: client}
	_ = r.postJSON(ctx, base+"/chat/completions", provider, "", map[string]any{"model": "togavsu-key-check", "max_tokens": 1, "messages": []map[string]any{{"role": "user", "content": "x"}}}, &struct{}{})
	switch wire.status {
	case zero:
		return inference.ErrProvider
	case http.StatusUnauthorized, http.StatusForbidden:
		return errors.Join(inference.ErrProvider, ErrKeyRefused)
	}
	return nil
}

// harnessContext leaves a sign-in program time to start, or to be downloaded the first time.
func (p PasuTransport) harnessContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, max(p.Timeout, domain.HarnessMinCall))
}

// withinTokens cuts an answer that ran past the caller's limit, as an API does. A sign-in
// program takes no limit of its own; the time limit is what stops it.
func withinTokens(got harness.Reply, limit int) string {
	if limit <= zero || got.OutputTokens > zero && got.OutputTokens <= limit {
		return got.Text
	}
	if words := []rune(got.Text); len(words) > limit*domain.HarnessCharsPerToken {
		return strings.TrimSpace(string(words[:limit*domain.HarnessCharsPerToken]))
	}
	return got.Text
}

// callHarness asks an account's own program. The program holds the sign-in, so no
// credential passes through here; the same live checks and the same record of intent run
// right before the question leaves.
func (p PasuTransport) callHarness(ctx context.Context, d inference.Dispatch, authorize func(context.Context) (string, error), intent func(context.Context) error, req Request) (Response, PasuAttemptFacts, error) {
	facts := PasuAttemptFacts{WireState: "not_sent"}
	if demo.Enabled || p.Harness == nil || authorize == nil {
		return Response{}, facts, inference.ErrDenied
	}
	wait := p
	if req.Task == TaskTranscription {
		wait.Timeout = max(p.Timeout, domain.SpeechMinCall)
	}
	ctx, cancel := wait.harnessContext(ctx)
	defer cancel()
	if _, err := authorize(ctx); err != nil {
		return Response{}, facts, err
	}
	var stopped error
	sending := func(ctx context.Context) error {
		if intent != nil {
			if stopped = intent(ctx); stopped != nil {
				return stopped
			}
		}
		if _, stopped = authorize(ctx); stopped != nil {
			return stopped
		}
		facts.Sent, facts.WireState = true, "request_written"
		return nil
	}
	if req.Task == TaskTranscription || len(req.Choices) > zero {
		var got Response
		var err error
		if req.Task == TaskTranscription {
			sound := recorded(req)
			var raw []byte
			if raw, err = p.Harness.Transcribe(ctx, d.Connection.EndpointID, harness.Recording{Model: d.Model, Sending: sending, Terms: req.Terms,
				Audio: harness.Part{MediaType: sound.MediaType, Name: sound.Name, Data: sound.Data}}); err == nil {
				got, err = readSpeech(raw)
			}
		} else {
			var a harness.Decided
			if a, err = p.Harness.Decide(ctx, d.Connection.EndpointID, harness.Question{Model: d.Model, Ask: req.System, Text: asked(req), Choices: req.Choices, Sending: sending}); err == nil {
				got = Response{Text: jsonText(CategoryAnswer{Category: a.Key, Confidence: a.Confidence}), PromptTokens: a.InputTokens, CompletionTokens: a.OutputTokens}
			}
		}
		switch {
		case stopped != nil:
			return Response{}, facts, stopped
		case ctx.Err() != nil:
			return Response{}, facts, ctx.Err()
		case err != nil:
			return Response{}, facts, errors.Join(inference.ErrProvider, err)
		}
		got.Provider, got.Model = string(inference.Harness), d.Model
		return got, facts, nil
	}
	req = req.within(Controls(d.Connection, d.Model))
	ask := harness.Request{Model: d.Model, Effort: req.Effort, System: req.System, Sending: sending, Settings: req.Settings, Words: req.Words}
	if req.JSON {
		ask.System += "\nAnswer with one JSON object and nothing else."
	}
	for _, part := range req.Parts {
		ask.Parts = append(ask.Parts, harness.Part{Text: part.Text, MediaType: part.MediaType, Name: part.Name, Data: part.Data})
	}
	got, err := p.Harness.Call(ctx, d.Connection.EndpointID, ask)
	switch {
	case stopped != nil:
		return Response{}, facts, stopped
	case ctx.Err() != nil:
		return Response{}, facts, ctx.Err()
	case err != nil || strings.TrimSpace(got.Text) == "":
		return Response{}, facts, errors.Join(inference.ErrProvider, err)
	}
	if req.JSON {
		got.Text = unfence(got.Text)
	}
	got.Text = withinTokens(got, req.MaxTokens)
	return Response{Text: got.Text, Provider: string(inference.Harness), Model: d.Model, PromptTokens: got.InputTokens, CompletionTokens: got.OutputTokens}, facts, nil
}

// unfence drops the code block that chat models like to put around JSON.
func unfence(text string) string {
	body := strings.TrimSpace(text)
	if !strings.HasPrefix(body, "```") || !strings.HasSuffix(body, "```") {
		return text
	}
	body = strings.TrimSuffix(body, "```")
	if _, rest, ok := strings.Cut(body, "\n"); ok {
		return strings.TrimSpace(rest)
	}
	return text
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
	plainHTTP bool
	transport *http.Transport
	authorize func(context.Context) (string, error)
	intent    func(context.Context) error
	provider  string
	model     string
	expectKey bool
	rootCAs   *x509.CertPool
	status    int
	key       string
	started   bool
	written   atomic.Bool
	capture   bool
	words     func(string) // gets each piece of a streamed answer
	// limit is the largest answer to keep, when it isn't the usual one.
	limit      int
	reply      pasuWireReply
	said       []byte // what the provider answered to a request that it turned away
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
	if googleOwn(req.URL) {
		req.Header.Set("x-goog-api-key", key) // Google's own address takes the key here
		req.Header.Del("Authorization")
	}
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
		limit := cmp.Or(p.limit, domain.PasuInferenceReplyMaxBytes)
		var raw []byte
		var readErr error
		if streams(resp) {
			say, rest := guarded(p.key, func(s string) {
				if p.words != nil {
					p.words(s)
				}
			})
			raw, readErr = gather(resp.Body, say)
			rest()
			resp.Header.Set("Content-Type", "application/json")
			resp.ContentLength = int64(len(raw))
		} else {
			raw, readErr = io.ReadAll(io.LimitReader(resp.Body, int64(limit)+int64(one)))
		}
		_ = resp.Body.Close()
		if readErr != nil || len(raw) > limit {
			return nil, inference.ErrProvider
		}
		// Record only reply attribution for dispatch evidence; a reply that
		// does not parse reports no model at all.
		var reply pasuWireReply
		if json.Unmarshal(raw, &reply) == nil {
			p.reply = reply
		}
		if resp.StatusCode >= http.StatusMultipleChoices {
			p.said = raw
		}
		resp.Body = io.NopCloser(bytes.NewReader(raw))
	} else {
		resp.Body = pasuBoundedBody{io.LimitReader(resp.Body, int64(domain.PasuInferenceReplyMaxBytes)+int64(one)), resp.Body}
		transferred = true
	}
	return resp, nil
}

// SystemText is the system prompt as Call sends it.
func SystemText(system string) string {
	if system == "" || strings.HasSuffix(system, dataRule) {
		return system
	}
	return system + "\n\n" + dataRule
}

// Call selects exactly one vetted named connection. It reuses the existing
// provider wire formats without using Router.Call or its fallback behavior.
func (p PasuTransport) Call(ctx context.Context, d inference.Dispatch, authorize func(context.Context) (string, error), intent func(context.Context) error, req Request) (ans Response, facts PasuAttemptFacts, err error) {
	// Chats and bots are text and pictures only; speech goes to the connection that the
	// administrator picked for it.
	if req.Task == TaskTranscription && d.Operation != inference.Automation || req.Make != nil && d.Connection.BaseURL != geminiBase {
		return Response{}, PasuAttemptFacts{WireState: "not_sent"}, inference.ErrConfig
	}
	req.System = SystemText(req.System)
	if d.Connection.Provider == inference.Harness {
		return p.callHarness(ctx, d, authorize, intent, req)
	}
	provider, err := pasuProvider(d.Connection)
	if err != nil {
		return Response{}, PasuAttemptFacts{WireState: "not_sent"}, err
	}
	switch {
	case req.Task == TaskTranscription:
		p.Timeout = max(p.Timeout, domain.SpeechMinCall)
	case req.Make != nil:
		p.Timeout = max(p.Timeout, domain.MakeMinCall)
	}
	ctx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()
	base, client, err := p.client(ctx, d.Connection, d.Connection.CredentialRef != "")
	if err != nil {
		return Response{}, PasuAttemptFacts{WireState: "not_sent"}, err
	}
	wire := &pasuRoundTripper{plainHTTP: strings.HasPrefix(base, "http://"), transport: client.Transport.(*http.Transport), authorize: authorize, intent: intent, provider: provider, model: d.Model, expectKey: d.Connection.CredentialRef != "", rootCAs: p.RootCAs, capture: true, words: req.Words}
	defer func() { facts = wire.facts() }()
	client.Transport = wire
	r := &Router{HTTP: client}
	route := Route{Provider: provider, Model: d.Model}
	req.noLogging = d.Class == inference.Protected
	req = req.within(Controls(d.Connection, d.Model))
	switch {
	case req.Make != nil:
		wire.limit = domain.MakeReplyMaxBytes
		ans, err = r.make(ctx, d.Model, *req.Make)
	case len(req.Choices) > zero:
		ans, err = r.decide(ctx, base, "", route, req)
	case req.Task == TaskTranscription:
		ans, err = r.transcribe(ctx, base, "", route, req)
	case provider == ProviderAnthropic:
		ans, err = r.anthropic(ctx, base, "", route, req)
	default:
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
		case errors.Is(err, inference.ErrDeclined):
			return Response{}, facts, errors.Join(inference.ErrProvider, inference.ErrDeclined)
		case errors.Is(err, inference.ErrNoCredit):
			return Response{}, facts, errors.Join(inference.ErrProvider, inference.ErrNoCredit)
		case wire.status >= http.StatusMultipleChoices:
			return Response{}, facts, refused(base, wire.status, wire.said, false)
		default:
			return Response{}, facts, inference.ErrProvider
		}
	}
	// An approval for one exact model needs that model back. One for the whole connection
	// takes the provider's own name for it, such as a dated version.
	if facts.ModelReported && !facts.ModelMatched && !d.Receipt.AnyModel || pasuProviderError(wire.reply.Error) {
		return Response{}, facts, inference.ErrProvider
	}
	if strings.TrimSpace(ans.Text) == "" && req.Task != TaskTranscription && len(ans.Made.Data) == zero {
		// A 2xx body with no answer can be a refusal or content filter. A recording can
		// simply be silent.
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
	list, err := p.DiscoverCatalogMetadata(ctx, c, authorize)
	return list.IDs, list.Complete, err
}

// DiscoverCatalogMetadata discovers model IDs alongside any provider-advertised
// effort options per model ID, and which models only transcribe. Only valid, explicitly
// advertised effort tokens are retained; nothing is inferred or synthesized.
func (p PasuTransport) DiscoverCatalogMetadata(ctx context.Context, c inference.Connection, authorize func(context.Context) (string, error)) (inference.Listing, error) {
	if c.Provider == inference.Harness {
		return p.discoverHarness(ctx, c, authorize)
	}
	provider, err := pasuProvider(c)
	if err != nil {
		return inference.Listing{}, err
	}
	caller := ctx
	ctx, cancel := context.WithTimeout(caller, p.Timeout)
	defer cancel()
	expectKey := c.CredentialRef != ""
	base, client, err := p.client(ctx, c, expectKey)
	if err != nil {
		if caller.Err() != nil {
			return inference.Listing{}, caller.Err()
		}
		if ctx.Err() != nil {
			return inference.Listing{}, inference.ErrProvider
		}
		return inference.Listing{}, err
	}
	wire := &pasuRoundTripper{plainHTTP: strings.HasPrefix(base, "http://"), transport: client.Transport.(*http.Transport), authorize: authorize, provider: provider, expectKey: expectKey, rootCAs: p.RootCAs}
	client.Transport = wire
	var list inference.Listing
	list, err = discoverPasuPages(caller, ctx, client, wire, base, provider)
	if err == nil && listsToEveryone[c.BaseURL] {
		err = p.CheckKey(caller, c, authorize)
	}
	if err == nil {
		list = withMakers(ctx, client, base, withDecisions(ctx, client, base, withSpeech(ctx, client, base, list)))
	}
	return list, err
}

// listsToEveryone are the providers whose model list says nothing about the key.
var listsToEveryone = map[string]bool{"https://integrate.api.nvidia.com/v1": true, "https://opencode.ai/inference/openai/v1": true}

func (p PasuTransport) discoverHarness(ctx context.Context, c inference.Connection, authorize func(context.Context) (string, error)) (inference.Listing, error) {
	if demo.Enabled || p.Harness == nil || authorize == nil {
		return inference.Listing{}, inference.ErrDenied
	}
	if _, err := authorize(ctx); err != nil {
		return inference.Listing{}, err
	}
	wait, cancel := p.harnessContext(ctx)
	defer cancel()
	models, err := p.Harness.Models(wait, c.EndpointID)
	if ctx.Err() != nil {
		return inference.Listing{}, ctx.Err()
	}
	if err != nil {
		return inference.Listing{}, errors.Join(inference.ErrProvider, err)
	}
	list := inference.Listing{IDs: []string{}, Efforts: map[string][]string{}, Names: map[string]string{}, Speech: map[string]bool{}, Decision: map[string]bool{}, Complete: true}
	for _, m := range models {
		if !inference.ValidModelID(m.ID) || m.ID == inference.AnyModel {
			continue
		}
		list.IDs, list.Efforts[m.ID], list.Names[m.ID] = append(list.IDs, m.ID), m.Efforts, m.Name
		if m.Speech {
			list.Speech[m.ID] = true
		}
		if m.Decision {
			list.Decision[m.ID] = true
		}
	}
	return list, nil
}

// catalogAddress is where a provider lists its models. Most list them beside the calls.
func catalogAddress(base string) string {
	switch base {
	case "https://openrouter.ai/api/v1":
		return base + "/models/user" // only what this account may use, and only with a good key
	case "https://opencode.ai/inference/openai/v1":
		return "https://opencode.ai/inference/v1/models"
	}
	return base + "/models"
}

type pasuDiscoveredModel struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	DisplayName      string   `json:"display_name"`
	Efforts          []string `json:"efforts"`
	SupportedEfforts []string `json:"supported_efforts"`
	ReasoningEfforts []string `json:"reasoning_efforts"`
	// Type and Endpoints are how OpenCode and NVIDIA mark a decision model.
	Type         string   `json:"type"`
	Endpoints    []string `json:"supported_endpoints"`
	Capabilities *struct {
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

func discoverPasuPages(caller, ctx context.Context, client *http.Client, wire *pasuRoundTripper, base, provider string) (inference.Listing, error) {
	seen := map[string]bool{}
	cursors := map[string]bool{}
	list := inference.Listing{IDs: []string{}, Efforts: map[string][]string{}, Names: map[string]string{}, Decision: map[string]bool{}}
	cursor := ""
	for range domain.PasuInferenceCatalogMaxPages {
		path := catalogAddress(base)
		if cursor != "" {
			path += "?after_id=" + url.QueryEscape(cursor)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
		if err != nil {
			return inference.Listing{}, inference.ErrConfig
		}
		resp, err := client.Do(req)
		if errors.Is(err, inference.ErrDenied) {
			return inference.Listing{}, inference.ErrDenied
		}
		if err != nil {
			if caller.Err() != nil {
				return inference.Listing{}, caller.Err()
			}
			return inference.Listing{}, inference.ErrProvider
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
				return inference.Listing{}, caller.Err()
			}
			if wire.key == "" && resp.StatusCode == http.StatusBadRequest {
				return inference.Listing{}, inference.ErrProvider
			}
			return inference.Listing{}, refused(base, resp.StatusCode, raw, true)
		}
		for _, v := range *out.Data {
			// Gemini lists "models/x" and takes "x".
			v.ID = strings.TrimPrefix(v.ID, "models/")
			if !inference.ValidModelID(v.ID) || wire.key != "" && strings.Contains(v.ID, wire.key) {
				return inference.Listing{}, inference.ErrProvider
			}
			if !seen[v.ID] {
				seen[v.ID] = true
				list.IDs = append(list.IDs, v.ID)
				if v.decides() {
					list.Decision[v.ID] = true
				}
				if name := cmp.Or(v.Name, v.DisplayName); wire.key == "" || !strings.Contains(name, wire.key) {
					list.Names[v.ID] = name
				}
			}
			modelEfforts, ok := v.advertisedEfforts(wire.key)
			if !ok {
				return inference.Listing{}, inference.ErrProvider
			}
			list.Efforts[v.ID] = modelEfforts
		}
		if provider == ProviderAnthropic && out.HasMore == nil {
			return inference.Listing{}, inference.ErrProvider
		}
		hasMore := out.HasMore != nil && *out.HasMore
		if !hasMore && out.Next == "" {
			list.Complete = true
			return list, nil
		}
		// Claude documents after_id/last_id. OpenAI's model list has
		// no documented cursor. Never request provider-supplied URLs.
		if provider != ProviderAnthropic || !hasMore {
			return list, nil
		}
		page := *out.Data
		if len(page) == 0 || out.LastID != page[len(page)-one].ID || cursors[out.LastID] {
			return inference.Listing{}, inference.ErrProvider
		}
		cursor = out.LastID
		cursors[cursor] = true
	}
	return list, nil
}
