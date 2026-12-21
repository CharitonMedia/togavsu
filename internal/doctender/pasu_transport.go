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

const pasuMaxWireReply = 1 << 20

var pasuTailnet = netip.MustParsePrefix("100.64.0.0/10")

func pasuLocalIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsValid() && (ip.IsLoopback() || ip.IsPrivate() || pasuTailnet.Contains(ip))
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

func (p PasuTransport) client(ctx context.Context, c inference.Connection, key string) (string, *http.Client, error) {
	if demo.Enabled {
		return "", nil, inference.ErrDenied
	}
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	if p.Timeout <= 0 {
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
		if parseErr != nil || addr.Zone() != "" || !pasuLocalIP(addr) || strings.TrimSuffix(u.Path, "/") != "/v1" ||
			u.Scheme != "https" && u.Scheme != "http" || u.Scheme == "http" && key != "" && !addr.IsLoopback() {
			return "", nil, inference.ErrDenied
		}
		peers = []netip.Addr{addr.Unmap()}
	default:
		if u.Scheme != "https" || key == "" {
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
	status    int
}

type pasuBoundedBody struct {
	io.Reader
	io.Closer
}

func (p *pasuRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := p.transport.RoundTrip(r)
	if err == nil {
		p.status = resp.StatusCode
		resp.Body = pasuBoundedBody{io.LimitReader(resp.Body, pasuMaxWireReply), resp.Body}
	}
	return resp, err
}

// Call selects exactly one vetted named connection. It reuses the existing
// provider wire formats without using Router.Call or its fallback behavior.
func (p PasuTransport) Call(ctx context.Context, d inference.Dispatch, key string, req Request) (Response, error) {
	// This one-shot adapter is text/vision chat only; speech/media exports
	// must not silently route through a capability they did not approve.
	if req.Task == TaskTranscription {
		return Response{}, inference.ErrConfig
	}
	provider, err := pasuProvider(d.Connection)
	if err != nil {
		return Response{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()
	base, client, err := p.client(ctx, d.Connection, key)
	if err != nil {
		return Response{}, err
	}
	wire := &pasuRoundTripper{transport: client.Transport}
	client.Transport = wire
	r := &Router{HTTP: client}
	route := Route{Provider: provider, Model: d.Model}
	if req.System != "" {
		req.System += "\n\n" + dataRule
	}
	var ans Response
	if provider == ProviderAnthropic {
		ans, err = r.anthropic(ctx, base, key, route, req)
	} else {
		ans, err = r.chat(ctx, base, key, route, req)
	}
	if err != nil {
		if ctx.Err() != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) && wire.status == 0 {
				return Response{}, inference.ErrRetryableProvider
			}
			return Response{}, ctx.Err()
		}
		switch {
		case errors.Is(err, inference.ErrDenied):
			return Response{}, inference.ErrDenied
		case errors.Is(err, inference.ErrRetryableProvider), wire.status == http.StatusRequestTimeout,
			wire.status == http.StatusTooManyRequests, wire.status >= http.StatusInternalServerError:
			return Response{}, inference.ErrRetryableProvider
		default:
			return Response{}, inference.ErrProvider
		}
	}
	if strings.TrimSpace(ans.Text) == "" {
		return Response{}, inference.ErrRetryableProvider
	}
	ans.Provider, ans.Model = provider, d.Model
	return ans, nil
}

// Discover reads only model identifiers, not model input, using the same
// vetted network boundary. It never upgrades or grants route privacy.
func (p PasuTransport) Discover(ctx context.Context, c inference.Connection, key string) ([]string, error) {
	provider, err := pasuProvider(c)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()
	base, client, err := p.client(ctx, c, key)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/models", nil)
	if err != nil {
		return nil, inference.ErrConfig
	}
	(&Router{}).auth(req, provider, key)
	resp, err := client.Do(req)
	if err != nil {
		return nil, inference.ErrProvider
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, inference.ErrProvider
	}
	var out struct{ Data []struct{ ID string } }
	if err := json.NewDecoder(io.LimitReader(resp.Body, pasuMaxWireReply)).Decode(&out); err != nil {
		return nil, inference.ErrProvider
	}
	seen := map[string]bool{}
	ids := []string{}
	for _, v := range out.Data {
		if v.ID == "" || len(v.ID) > 256 || strings.ContainsAny(v.ID, " \t\r\n") || seen[v.ID] {
			continue
		}
		seen[v.ID] = true
		ids = append(ids, v.ID)
	}
	return ids, nil
}
