// Package egress enforces installed modules' approved internet destinations.
package egress

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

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
	Settings map[string]string
}

// Proxy never trusts client forwarding headers or resolves a destination in a dialer.
// Denied aggregates identified module refusals. Unknown callers never reach it.
type Proxy struct {
	Modules     func(context.Context) ([]Module, error)
	Resolver    Resolver
	DialContext func(context.Context, string, string) (net.Conn, error)
	Denied      func(context.Context, Module, string) error
	// InterfaceAddrs defaults to the core container's current interface addresses.
	InterfaceAddrs func() ([]net.Addr, error)

	callerMu           sync.Mutex
	moduleIDs          []string
	callerIPs          map[string]string // empty ID means the address is ambiguous
	misses             map[string]bool
	callerRebuildAt    time.Time
	callerLookupFailed bool
	callerNow          func() time.Time // nil uses the monotonic system clock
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
	now := time.Now()
	if p.callerNow != nil {
		now = p.callerNow()
	}
	_, cached := p.callerIPs[key]
	changed := !slices.Equal(ids, p.moduleIDs)
	due := !now.Before(p.callerRebuildAt)
	unknownDue := !cached && (!p.misses[key] || due)
	ambiguousDue := cached && p.callerIPs[key] == "" && due
	if p.callerIPs == nil || changed || (unknownDue || ambiguousDue) && (!p.callerLookupFailed || due) {
		p.rebuildCallers(ctx, mods, ids, now)
	} else if id := p.callerIPs[key]; cached && id != "" {
		// Container addresses can swap without an install change. Docker DNS,
		// never request headers, must confirm identity before policy or audit.
		addresses, err := p.resolver().LookupIPAddr(ctx, "togavsu-mod-"+id)
		if err != nil {
			delete(p.callerIPs, key)
			return Module{}, errors.New("caller DNS unavailable")
		}
		if !slices.ContainsFunc(addresses, func(addr net.IPAddr) bool { return source.Equal(addr.IP) }) {
			p.rebuildCallers(ctx, mods, ids, now)
		}
	}
	id, ok := p.callerIPs[key]
	if !ok {
		if !p.callerLookupFailed {
			p.misses[key] = true
		}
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

func (p *Proxy) rebuildCallers(ctx context.Context, mods []Module, ids []string, now time.Time) {
	ips := make(map[string]string)
	failed := false
	for _, m := range mods {
		addresses, err := p.resolver().LookupIPAddr(ctx, "togavsu-mod-"+m.ID)
		if err != nil || len(addresses) == 0 {
			failed = true
			continue
		}
		valid := false
		for _, addr := range addresses {
			if addr.IP == nil {
				continue
			}
			valid = true
			key := addr.IP.String()
			if previous, ok := ips[key]; ok && previous != m.ID {
				ips[key] = "" // refuse IPs shared by multiple modules
			} else {
				ips[key] = m.ID
			}
		}
		if !valid {
			failed = true
		}
	}
	// Never cache misses from an incomplete rebuild. Retry after a bounded
	// interval shared across connections, so transient DNS cannot lock out an IP.
	p.misses = make(map[string]bool)
	p.moduleIDs, p.callerIPs = ids, ips
	p.callerLookupFailed = failed
	p.callerRebuildAt = now.Add(domain.ModuleCallerRebuildInterval)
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
	// Match the saved setting against the requested authority before DNS
	// normalization removes a trailing dot. Only trimming and case folding apply.
	requestedHost, _, _ := net.SplitHostPort(r.Host)
	allowed, settingBased := false, false
	for _, entry := range m.Network {
		allowed = allowed || entry.Matches(host, port)
		value := entry.SettingHost(m.Settings[entry.HostSetting])
		if r.Method == http.MethodConnect && entry.HostSetting != "" && (modules.MailPort(port) || port == domain.ModuleNetworkDefaultPort) && port == entry.Port && value != "" && strings.EqualFold(value, requestedHost) {
			settingBased, allowed = true, true
		}
	}
	if !allowed {
		p.deny(w, r, m, host)
		return
	}
	var ips []net.IPAddr
	if ip := net.ParseIP(host); ip != nil {
		ips = []net.IPAddr{{IP: ip}}
	} else {
		ips, err = p.resolver().LookupIPAddr(r.Context(), host)
	}
	if err != nil || len(ips) == 0 {
		p.deny(w, r, m, host)
		return
	}
	var subnets []*net.IPNet
	if settingBased {
		addresses := p.InterfaceAddrs
		if addresses == nil {
			addresses = net.InterfaceAddrs
		}
		local, err := addresses()
		if err != nil {
			p.deny(w, r, m, host)
			return
		}
		for _, addr := range local {
			_, subnet, err := net.ParseCIDR(addr.String())
			if err != nil {
				p.deny(w, r, m, host)
				return
			}
			subnets = append(subnets, subnet)
		}
	}
	for _, addr := range ips {
		permitted := PublicIP(addr.IP)
		if settingBased {
			permitted = serverIP(addr.IP)
			for _, subnet := range subnets {
				if subnet.Contains(addr.IP) {
					permitted = false
					break
				}
			}
		}
		if !permitted {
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

// serverIP widens the public policy only for RFC 1918, ULA and CGNAT. The
// global-unicast check excludes loopback, link-local, unspecified, multicast and
// limited broadcast; interface subnets (including their broadcasts) are checked
// separately. Translation/transition addresses keep the public policy's refusal.
func serverIP(ip net.IP) bool {
	if !ip.IsGlobalUnicast() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return false
	}
	if PublicIP(ip) || ip.IsPrivate() {
		return true
	}
	_, cgnat, _ := net.ParseCIDR("100.64.0.0/10")
	return cgnat.Contains(ip)
}
