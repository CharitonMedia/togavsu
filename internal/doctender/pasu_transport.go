package doctender

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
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
				return "", nil, inference.ErrConfig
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
	transport http.RoundTripper
	authorize func(context.Context) (string, error)
	provider  string
	expectKey bool
	status    int
	key       string
	started   bool
}

type pasuBoundedBody struct {
	io.Reader
	io.Closer
}

func (p *pasuRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	if p.authorize == nil {
		return nil, inference.ErrDenied
	}
	key, err := p.authorize(r.Context())
	if err != nil {
		return nil, err
	}
	if p.expectKey != (key != "") {
		return nil, inference.ErrDenied
	}
	req := r.Clone(r.Context())
	(&Router{}).auth(req, p.provider, key)
	p.key, p.started = key, true
	resp, err := p.transport.RoundTrip(req)
	if err == nil {
		p.status = resp.StatusCode
		resp.Body = pasuBoundedBody{io.LimitReader(resp.Body, domain.PasuInferenceReplyMaxBytes), resp.Body}
	}
	return resp, err
}

// Call selects exactly one vetted named connection. It reuses the existing
// provider wire formats without using Router.Call or its fallback behavior.
func (p PasuTransport) Call(ctx context.Context, d inference.Dispatch, authorize func(context.Context) (string, error), req Request) (ans Response, sent bool, err error) {
	// This one-shot adapter is text/vision chat only; speech/media exports
	// must not silently route through a capability they did not approve.
	if req.Task == TaskTranscription {
		return Response{}, false, inference.ErrConfig
	}
	provider, err := pasuProvider(d.Connection)
	if err != nil {
		return Response{}, false, err
	}
	ctx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()
	base, client, err := p.client(ctx, d.Connection, d.Connection.CredentialRef != "")
	if err != nil {
		return Response{}, false, err
	}
	wire := &pasuRoundTripper{transport: client.Transport, authorize: authorize, provider: provider, expectKey: d.Connection.CredentialRef != ""}
	defer func() { sent = wire.started }()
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
	if err != nil {
		if ctx.Err() != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) && wire.started && wire.status == zero {
				return Response{}, false, inference.ErrRetryableProvider
			}
			return Response{}, false, ctx.Err()
		}
		switch {
		case errors.Is(err, inference.ErrConfig):
			return Response{}, false, inference.ErrConfig
		case errors.Is(err, inference.ErrDenied):
			return Response{}, false, inference.ErrDenied
		case errors.Is(err, inference.ErrRetryableProvider), wire.status == http.StatusRequestTimeout,
			wire.status == http.StatusTooManyRequests, wire.status >= http.StatusInternalServerError:
			return Response{}, false, inference.ErrRetryableProvider
		default:
			return Response{}, false, inference.ErrProvider
		}
	}
	if strings.TrimSpace(ans.Text) == "" {
		return Response{}, false, inference.ErrRetryableProvider
	}
	ans.Provider, ans.Model = provider, d.Model
	return ans, wire.started, nil
}

// Discover reads only model identifiers, not model input, using the same
// vetted network boundary. It never upgrades or grants route privacy.
func (p PasuTransport) Discover(ctx context.Context, c inference.Connection, authorize func(context.Context) (string, error)) ([]string, error) {
	provider, err := pasuProvider(c)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()
	expectKey := c.CredentialRef != ""
	base, client, err := p.client(ctx, c, expectKey)
	if err != nil {
		return nil, err
	}
	wire := &pasuRoundTripper{transport: client.Transport, authorize: authorize, provider: provider, expectKey: expectKey}
	client.Transport = wire
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/models", nil)
	if err != nil {
		return nil, inference.ErrConfig
	}
	resp, err := client.Do(req)
	if errors.Is(err, inference.ErrDenied) {
		return nil, inference.ErrDenied
	}
	if err != nil {
		return nil, inference.ErrProvider
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, inference.ErrProvider
	}
	var out struct {
		Data *[]struct{ ID string } `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.Data == nil {
		return nil, inference.ErrProvider
	}
	seen := map[string]bool{}
	ids := []string{}
	for _, v := range *out.Data {
		if !inference.ValidModelID(v.ID) || seen[v.ID] || wire.key != "" && strings.Contains(v.ID, wire.key) {
			continue
		}
		seen[v.ID] = true
		ids = append(ids, v.ID)
	}
	return ids, nil
}
