// Package egress enforces installed modules' approved internet destinations.
package egress

import (
	"context"
	"errors"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/netpolicy"
)

// Resolver is implemented by net.Resolver. Tests supply Docker and destination DNS.
type Resolver interface {
	LookupIPAddr(context.Context, string) ([]net.IPAddr, error)
}
type Module struct {
	ID, Name string
	Enabled  bool
	Network  []modules.NetworkEntry
}

// Proxy never trusts client forwarding headers or resolves a destination in a dialer.
// Denied aggregates identified module refusals. Unknown callers never reach it.
type Proxy struct {
	Modules     func(context.Context) ([]Module, error)
	Resolver    Resolver
	DialContext func(context.Context, string, string) (net.Conn, error)
	Denied      func(context.Context, Module, string) error

	callerMu  sync.Mutex
	moduleIDs []string
	callerIPs map[string]string // empty ID means the address is ambiguous
	misses    map[string]bool
}

func (p *Proxy) resolver() Resolver {
	if p.Resolver != nil {
		return p.Resolver
	}
	return net.DefaultResolver
}
func (p *Proxy) caller(ctx context.Context, remote string) (Module, error) {
	ip, _, err := net.SplitHostPort(remote)
	if err != nil || p.Modules == nil {
		return Module{}, errors.New("unknown caller")
	}
	source := net.ParseIP(ip)
	if source == nil {
		return Module{}, errors.New("unknown caller")
	}
	// Serialize refreshes, including negative results for an unknown-IP burst.
	// Current enabled state and permissions still come from each database snapshot.
	p.callerMu.Lock()
	defer p.callerMu.Unlock()
	mods, err := p.Modules(ctx)
	if err != nil {
		return Module{}, err
	}
	ids := make([]string, 0, len(mods))
	for _, m := range mods {
		ids = append(ids, m.ID)
	}
	slices.Sort(ids)
	key := source.String() // normalizes IPv4-mapped IPv6 too
	_, cached := p.callerIPs[key]
	if p.callerIPs == nil || !slices.Equal(ids, p.moduleIDs) || !cached && !p.misses[key] {
		p.rebuildCallers(ctx, mods, ids)
	}
	id, ok := p.callerIPs[key]
	if !ok {
		p.misses[key] = true
		return Module{}, errors.New("unknown caller")
	}
	if id == "" {
		return Module{}, errors.New("ambiguous caller")
	}
	for _, m := range mods {
		if m.ID == id {
			return m, nil
		}
	}
	return Module{}, errors.New("unknown caller")
}

func (p *Proxy) rebuildCallers(ctx context.Context, mods []Module, ids []string) {
	ips := make(map[string]string)
	for _, m := range mods {
		addresses, err := p.resolver().LookupIPAddr(ctx, "togavsu-mod-"+m.ID)
		if err != nil {
			continue
		}
		for _, addr := range addresses {
			if addr.IP == nil {
				continue
			}
			key := addr.IP.String()
			if previous, ok := ips[key]; ok && previous != m.ID {
				ips[key] = "" // refuse IPs shared by multiple modules
			} else {
				ips[key] = m.ID
			}
		}
	}
	// No timer: negative results last until the installed set or DNS map changes.
	if p.misses == nil || !slices.Equal(ids, p.moduleIDs) || !maps.Equal(ips, p.callerIPs) {
		p.misses = make(map[string]bool)
	}
	p.moduleIDs, p.callerIPs = ids, ips
}

func (p *Proxy) deny(w http.ResponseWriter, r *http.Request, m Module, host string) {
	if p.Denied != nil {
		if err := p.Denied(r.Context(), m, marketplace.SanitizeEgressHost(host)); err != nil {
			log.Printf("egress: record refusal: %v", err)
		}
	}
	http.Error(w, "This connection was blocked.", http.StatusForbidden)
}

// PublicIP shares the scanner registry address policy.
func PublicIP(ip net.IP) bool { return netpolicy.PublicIP(ip) }

func destination(r *http.Request) (string, int, error) {
	var authority string
	port := domain.ModuleNetworkDefaultPort
	if r.Method == http.MethodConnect {
		authority = r.Host
	} else {
		if r.URL.Scheme != "http" || r.URL.Host == "" || r.URL.User != nil {
			return "", 0, errors.New("absolute HTTP URL required")
		}
		authority = r.URL.Host
		port = domain.ModuleHTTPPort
	}
	host, explicit, err := net.SplitHostPort(authority)
	if err != nil {
		if r.Method == http.MethodConnect || strings.ContainsAny(authority, ":[]") {
			return "", 0, err
		}
		host = authority
	} else {
		port, err = strconv.Atoi(explicit)
		if err != nil {
			return "", 0, err
		}
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "" || strings.ContainsAny(host, " /\\\t\r\n") || port <= int(0) || port > domain.ModuleNetworkMaxPort {
		return host, port, errors.New("invalid destination")
	}
	return host, port, nil
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// The listener restricts peers to the modules network before parsing HTTP.
	// Forwarding headers never establish identity; unknown module-network peers
	// also lose their connection without an audit or digest write.
	m, callerErr := p.caller(r.Context(), r.RemoteAddr)
	if callerErr != nil {
		if hijack, ok := w.(http.Hijacker); ok {
			conn, _, err := hijack.Hijack()
			if err == nil {
				_ = conn.Close()
				return
			}
		}
		http.Error(w, "This connection was blocked.", http.StatusForbidden)
		return
	}
	host, port, err := destination(r)
	if err != nil || !m.Enabled {
		p.deny(w, r, m, host)
		return
	}
	allowed := false
	for _, entry := range m.Network {
		allowed = allowed || entry.Matches(host, port)
	}
	if !allowed {
		p.deny(w, r, m, host)
		return
	}
	ips, err := p.resolver().LookupIPAddr(r.Context(), host)
	if err != nil || len(ips) == 0 {
		p.deny(w, r, m, host)
		return
	}
	for _, addr := range ips {
		if !PublicIP(addr.IP) {
			p.deny(w, r, m, host)
			return
		}
	}
	dial := p.DialContext
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	// Every attempt uses an IP from this validated answer. No second DNS lookup.
	connect := func(ctx context.Context, _, _ string) (net.Conn, error) {
		var last error
		for _, addr := range ips {
			conn, err := dial(ctx, "tcp", net.JoinHostPort(addr.IP.String(), strconv.Itoa(port)))
			if err == nil {
				return conn, nil
			}
			last = err
		}
		return nil, last
	}
	if r.Method == http.MethodConnect {
		upstream, err := connect(r.Context(), "", "")
		if err != nil {
			http.Error(w, "The destination could not be reached.", http.StatusBadGateway)
			return
		}
		defer upstream.Close()
		hijack, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "Tunnelling is unavailable.", http.StatusInternalServerError)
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
	out := r.Clone(r.Context())
	out.RequestURI = ""
	out.Host = r.URL.Host
	stripHop(out.Header)
	tr := &http.Transport{DialContext: connect}
	defer tr.CloseIdleConnections()
	res, err := tr.RoundTrip(out)
	if err != nil {
		http.Error(w, "The destination could not be reached.", http.StatusBadGateway)
		return
	}
	defer res.Body.Close()
	stripHop(res.Header)
	for key, values := range res.Header {
		w.Header()[key] = values
	}
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, res.Body)
}

func stripHop(h http.Header) {
	for _, value := range h.Values("Connection") {
		for _, key := range strings.Split(value, ",") {
			h.Del(strings.TrimSpace(key))
		}
	}
	for _, key := range []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"} {
		h.Del(key)
	}
}
