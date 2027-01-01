package pasuconnect

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/netpolicy"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

// Wire makes the only HTTP clients that a connection gets. An address is looked up once, every
// answer is checked, and only those are dialed, so a name can't point somewhere else later. No
// redirect is followed: it could carry a key to another place.
type Wire struct {
	Roots *x509.CertPool
	// Loopback lets a test run its server on this machine.
	Loopback bool
}

// address reads what someone typed as the address of a server.
func address(text string) (*url.URL, error) {
	text = strings.TrimSpace(text)
	if text != "" && !strings.Contains(text, "://") {
		text = "https://" + text
	}
	u, err := url.Parse(text)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Scheme != "https" && u.Scheme != "http" {
		return nil, Problem{ProblemAddress, "Paste the whole address of the server, starting with https."}
	}
	return u, nil
}

// peers looks up where an address leads, and whether that is on the firm's own network.
func (w Wire) peers(ctx context.Context, u *url.URL) ([]netip.Addr, bool, error) {
	var found []netip.Addr
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil {
		found = append(found, ip)
	} else {
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, u.Hostname())
		if err != nil || len(ips) == 0 {
			return nil, false, nothing(u)
		}
		for _, ip := range ips {
			v, _ := netip.AddrFromSlice(ip.IP)
			found = append(found, v.WithZone(ip.Zone))
		}
	}
	var private, public bool
	for i, ip := range found {
		ip = ip.Unmap()
		found[i] = ip
		switch {
		case ip.Zone() != "":
			return nil, false, Problem{ProblemAddress, "Togavsu can't use that address."}
		case ip.IsLoopback() && w.Loopback:
			private = true
		case ip.IsLoopback() || ownNetwork(ip):
			return nil, false, Problem{ProblemAddress, "That address is Togavsu itself. For a server on the same computer, use the computer's address on your network."}
		case inference.LocalIP(ip):
			private = true
		case netpolicy.PublicIP(net.IP(ip.AsSlice())):
			public = true
		default:
			return nil, false, Problem{ProblemAddress, "Togavsu can't use that address."}
		}
	}
	if private && public {
		return nil, false, Problem{ProblemAddress, "That address leads to your own network and to the internet at once, so Togavsu won't use it."}
	}
	if public && u.Scheme != "https" {
		return nil, false, Problem{ProblemAddress, "A service on the internet needs an address that starts with https."}
	}
	return found, private, nil
}

// ownNetwork reports an address among Togavsu's own containers, such as its database.
func ownNetwork(ip netip.Addr) bool {
	if _, err := os.Stat("/.dockerenv"); err != nil {
		return false
	}
	nets, err := net.InterfaceAddrs()
	if err != nil {
		return true
	}
	for _, n := range nets {
		if p, err := netip.ParsePrefix(n.String()); err == nil && p.Masked().Contains(ip) {
			return true
		}
	}
	return false
}

func nothing(u *url.URL) error {
	return Problem{ProblemNothing, "Nothing answered at " + u.Host + ". Check the address, and that the server is on."}
}

// client is for one address alone. private is what the connection was set up as.
func (w Wire) client(ctx context.Context, u *url.URL, private bool, wait time.Duration) (*http.Client, error) {
	peers, local, err := w.peers(ctx, u)
	if err != nil {
		return nil, err
	}
	if local != private {
		return nil, Problem{ProblemAddress, "That address no longer leads where it did when it was added, so Togavsu stopped."}
	}
	want := u.Host
	if u.Port() == "" {
		want = net.JoinHostPort(u.Hostname(), map[string]string{"https": "443", "http": "80"}[u.Scheme])
	}
	return &http.Client{
		Timeout:       wait,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DisableKeepAlives: true,
			TLSClientConfig:   &tls.Config{RootCAs: w.Roots, MinVersion: tls.VersionTLS12},
			DialContext: func(ctx context.Context, network, target string) (net.Conn, error) {
				if !strings.EqualFold(target, want) {
					return nil, nothing(u)
				}
				_, port, err := net.SplitHostPort(target)
				if err != nil {
					return nil, err
				}
				for _, ip := range peers {
					c, dialErr := (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
					if dialErr == nil {
						return c, nil
					}
					err = dialErr
				}
				return nil, err
			},
		},
	}, nil
}

// answer is one HTTP reply, read whole unless it is a stream of events.
type answer struct {
	status int
	header http.Header
	body   []byte
}

// send makes one request and reads the reply. pick, when given, reads a reply of events and
// returns the one that matters.
func (w Wire) send(ctx context.Context, method string, u *url.URL, private bool, wait time.Duration, header http.Header, body []byte, pick func(io.Reader) ([]byte, error)) (answer, error) {
	client, err := w.client(ctx, u, private, wait)
	if err != nil {
		return answer{}, err
	}
	r, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return answer{}, Problem{ProblemAddress, "Togavsu can't use that address."}
	}
	for k, v := range header {
		r.Header[k] = v
	}
	r.Header.Set("User-Agent", "Togavsu")
	res, err := client.Do(r)
	if err != nil {
		if ctx.Err() != nil {
			return answer{}, ctx.Err()
		}
		var known Problem
		if errors.As(err, &known) {
			return answer{}, known
		}
		var late net.Error
		if errors.As(err, &late) && late.Timeout() {
			return answer{}, Problem{ProblemNothing, u.Host + " took too long to answer. Try again in a moment."}
		}
		var cert *tls.CertificateVerificationError
		if errors.As(err, &cert) {
			return answer{}, Problem{ProblemAddress, "The security certificate at " + u.Host + " isn't one that Togavsu can trust."}
		}
		return answer{}, nothing(u)
	}
	defer func() { _ = res.Body.Close() }()
	out := answer{status: res.StatusCode, header: res.Header}
	limited := io.LimitReader(res.Body, domain.ConnectAnswerMaxBytes)
	if pick != nil && strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		out.body, err = pick(limited)
	} else {
		out.body, err = io.ReadAll(limited)
	}
	if err != nil {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		return out, Problem{ProblemAnswer, u.Host + " broke off in the middle of its answer. Try again."}
	}
	return out, nil
}
