package scanner

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/netpolicy"
)

type proxyKey struct{}

// toolEnvironment replaces inherited proxy bypasses, including lowercase variants.
func toolEnvironment(ctx context.Context) []string {
	env := []string{}
	for _, pair := range os.Environ() {
		key, _, _ := strings.Cut(pair, "=")
		switch strings.ToLower(key) {
		case "http_proxy", "https_proxy", "all_proxy", "no_proxy", "tmpdir":
		default:
			env = append(env, pair)
		}
	}
	if dir, ok := ctx.Value(tempDirectoryKey{}).(string); ok {
		env = append(env, "TMPDIR="+dir)
	}
	if proxy, ok := ctx.Value(proxyKey{}).(string); ok {
		for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "ALL_PROXY", "all_proxy"} {
			env = append(env, key+"="+proxy)
		}
		env = append(env, "NO_PROXY=", "no_proxy=")
	}
	return env
}

// networkProxy resolves and vets the entire answer on each connection, then dials
// an IP from that answer. Redirects and token services receive the same policy.
// The insecure registry setting never exempts a destination here.
type networkProxy struct {
	resolver netpolicy.Resolver
	dial     func(context.Context, string, string) (net.Conn, error)
}

func (p networkProxy) connect(ctx context.Context, network, authority string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(authority)
	if err != nil {
		return nil, err
	}
	resolver := p.resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	var ips []net.IPAddr
	if ip := net.ParseIP(host); ip != nil {
		ips = []net.IPAddr{{IP: ip}}
	} else {
		ips, err = resolver.LookupIPAddr(ctx, host)
	}
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, errors.New("destination has no addresses")
	}
	for _, addr := range ips {
		if !netpolicy.PublicIP(addr.IP) {
			return nil, errors.New("non-public destination refused")
		}
	}
	dial := p.dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	for _, addr := range ips {
		conn, dialErr := dial(ctx, network, net.JoinHostPort(addr.IP.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		err = dialErr
	}
	return nil, err
}

func (p networkProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		upstream, err := p.connect(r.Context(), "tcp", r.Host)
		if err != nil {
			http.Error(w, "Destination refused or unavailable", http.StatusForbidden)
			return
		}
		defer upstream.Close()
		hijack, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "Tunnelling unavailable", http.StatusInternalServerError)
			return
		}
		client, buffered, err := hijack.Hijack()
		if err != nil {
			return
		}
		defer client.Close()
		stop := context.AfterFunc(r.Context(), func() { client.Close(); upstream.Close() })
		defer stop()
		if _, err = buffered.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		if err = buffered.Flush(); err != nil {
			return
		}
		sent := make(chan struct{})
		go func() {
			defer close(sent)
			_, _ = io.Copy(upstream, buffered)
			if c, ok := upstream.(interface{ CloseWrite() error }); ok {
				_ = c.CloseWrite()
			} else {
				_ = upstream.Close()
			}
		}()
		_, _ = io.Copy(client, upstream)
		_ = client.Close()
		_ = upstream.Close()
		<-sent
		return
	}
	// Origin-form requests are direct tool requests, never proxy traffic.
	if !strings.HasPrefix(r.RequestURI, "http://") || r.URL.Scheme != "http" || r.URL.Host == "" || r.URL.User != nil {
		http.Error(w, "Absolute HTTP URL required", http.StatusBadRequest)
		return
	}
	out := r.Clone(r.Context())
	out.RequestURI = ""
	out.Host = r.URL.Host
	stripProxyHop(out.Header)
	transport := &http.Transport{DialContext: p.connect}
	defer transport.CloseIdleConnections()
	res, err := transport.RoundTrip(out)
	if err != nil {
		http.Error(w, "Destination refused or unavailable", http.StatusForbidden)
		return
	}
	defer res.Body.Close()
	stripProxyHop(res.Header)
	for key, values := range res.Header {
		w.Header()[key] = values
	}
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, res.Body)
}

func stripProxyHop(h http.Header) {
	for _, value := range h.Values("Connection") {
		for _, key := range strings.Split(value, ",") {
			h.Del(strings.TrimSpace(key))
		}
	}
	for _, key := range []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"} {
		h.Del(key)
	}
}

func (s *Service) proxyContext(ctx context.Context) (context.Context, func(), error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return ctx, nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	server := &http.Server{Handler: networkProxy{resolver: s.settings.RegistryResolver}, BaseContext: func(net.Listener) context.Context { return ctx }}
	go func() { _ = server.Serve(listener) }()
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	return context.WithValue(ctx, proxyKey{}, "http://"+listener.Addr().String()), func() { cancel(); stop(); _ = server.Close() }, nil
}
