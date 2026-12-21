package doctender

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// The category model (Laya, an optional decision model available as the laya
// service) picks a document's category from the text Doc Tender already read. When it
// is at least doctender.review_confidence sure, its pick is applied; otherwise, or
// when it cannot be reached, the language model picks (PRD 8.21 step 4).

// layaAnswer is the category model's answer.
type layaAnswer struct {
	Category   string  `json:"category"`
	Confidence float64 `json:"confidence"`
	Model      string  `json:"model"`
	Device     string  `json:"device"`
	attempted  bool
}

// layaTextChars is how much of the document the model reads.
const layaTextChars = domain.DocTenderLayaTextChars

// askLaya asks the category model. An empty doctender.laya_url means the firm turned it
// off, and the answer is errLayaOff.
func (s *Service) askLaya(ctx context.Context, name, text string) (layaAnswer, error) {
	base, err := s.setting(ctx, "doctender.laya_url")
	if err != nil {
		return layaAnswer{}, fmt.Errorf("category model setting could not be read")
	}
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return layaAnswer{}, errLayaOff
	}
	if !settings.InternalAddress(base) {
		return layaAnswer{}, fmt.Errorf("doctender.laya_url is not a service inside this install")
	}
	// The category model gets the AI tab's wait before fallback (ai.timeout), covering
	// the answer's body too, so a stalled service sends the file to the language model
	// and never holds the worker.
	wait, err := s.duration(ctx, "ai.timeout")
	if err != nil {
		return layaAnswer{}, fmt.Errorf("category model timeout could not be read")
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if r := []rune(text); len(r) > layaTextChars {
		text = string(r[:layaTextChars])
	}
	body, _ := json.Marshal(map[string]string{"name": name, "text": text})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/categorize", bytes.NewReader(body))
	if err != nil {
		return layaAnswer{}, fmt.Errorf("category model request could not be prepared")
	}
	req.Header.Set("Content-Type", "application/json")
	client := categoryHTTPClient(s.d.Laya, wait, req.URL.Scheme == "https")
	resp, err := client.Do(req)
	if err != nil {
		return layaAnswer{attempted: true}, fmt.Errorf("category model request failed")
	}
	defer resp.Body.Close()
	// These errors become a published Markdown check note, so neither a
	// response body nor untrusted parser diagnostics may be copied into them.
	if resp.StatusCode != http.StatusOK {
		return layaAnswer{attempted: true}, fmt.Errorf("category model answered %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return layaAnswer{attempted: true}, fmt.Errorf("category model answer could not be read")
	}
	a := layaAnswer{Confidence: -1, attempted: true}
	if err := json.Unmarshal(raw, &a); err != nil {
		return layaAnswer{attempted: true}, fmt.Errorf("category model answer was not valid JSON")
	}
	return a, nil
}

func categoryHTTPClient(client *http.Client, wait time.Duration, secure bool) http.Client {
	if client == nil {
		// Never use an HTTP proxy. Validate each destination before sending data.
		// Transport may detach its dial from the request, so cap the DNS/TCP and
		// TLS phases independently as well as honoring the request deadline.
		client = &http.Client{Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				ctx, cancel := context.WithTimeout(ctx, wait)
				defer cancel()
				return dialCategoryService(ctx, network, address, secure)
			},
			TLSHandshakeTimeout: wait,
			DisableKeepAlives:   true,
		}}
	}
	noRedirects := *client
	noRedirects.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return noRedirects
}

func dialCategoryService(ctx context.Context, network, address string, secure bool) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	var ips []netip.Addr
	var link []netip.Prefix
	switch ip, err := netip.ParseAddr(host); {
	case err == nil:
		ips = []netip.Addr{ip}
	case host == "localhost":
		ips = []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.IPv6Loopback()}
	default:
		if !secure {
			link = categoryLinkPrefixes()
			if len(link) == zero {
				return nil, fmt.Errorf("the private category network is not attached")
			}
		}
		// Compose service aliases are absolute. Never expand them with a
		// configured DNS search suffix when the private service is absent.
		ips, err = net.DefaultResolver.LookupNetIP(ctx, "ip", host+".")
		if err != nil {
			return nil, err
		}
	}
	if !internalCategoryIPs(host, ips, secure, link) {
		return nil, fmt.Errorf("category model address did not resolve only to permitted internal IPs")
	}
	var dialer net.Dialer
	var dialErr error
	for _, ip := range ips {
		// Use the checked IP, not the hostname, to avoid a second DNS lookup.
		// Only the TCP address changes; Transport still verifies TLS against the URL host.
		var conn net.Conn
		conn, dialErr = dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		if dialErr == nil {
			return conn, nil
		}
	}
	return nil, dialErr
}

// The bridge driver gives only the dedicated category network this link
// prefix (compose.yaml). The prefix follows every supervisor replacement.
const categoryLinkPrefix = "tgvdec"

func categoryLink(ifaces []net.Interface) *net.Interface {
	var link *net.Interface
	for i := range ifaces {
		if strings.HasPrefix(ifaces[i].Name, categoryLinkPrefix) {
			if link != nil {
				return nil
			}
			link = &ifaces[i]
		}
	}
	if link != nil && link.Flags&net.FlagUp != net.Flags(zero) {
		return link
	}
	return nil
}

func categoryLinkPrefixes() []netip.Prefix {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	link := categoryLink(ifaces)
	if link == nil {
		return nil
	}
	addrs, err := link.Addrs()
	if err != nil {
		return nil
	}
	var prefixes []netip.Prefix
	for _, addr := range addrs {
		if p, err := netip.ParsePrefix(addr.String()); err == nil && p.Addr().IsPrivate() {
			prefixes = append(prefixes, p)
		}
	}
	return prefixes
}

func internalCategoryIPs(host string, ips []netip.Addr, secure bool, link []netip.Prefix) bool {
	if len(ips) == zero {
		return false
	}
	numeric, err := netip.ParseAddr(host)
	for _, ip := range ips {
		ip = ip.Unmap()
		switch {
		case err == nil:
			if ip != numeric.Unmap() || !(ip.IsLoopback() || (secure && ip.IsPrivate())) {
				return false
			}
		case host == "localhost":
			if !ip.IsLoopback() {
				return false
			}
		default:
			// Private DNS alone cannot authorize plaintext: a missing Compose
			// alias can fall through to a firm's DNS and resolve elsewhere.
			if !ip.IsPrivate() || (!secure && !slices.ContainsFunc(link, func(p netip.Prefix) bool {
				// The shipped bridge has no host-side IP. Also reject the default
				// reserved gateway address in case a local override assigns one.
				network := p.Masked().Addr()
				return p.Contains(ip) && ip != p.Addr() && ip != network && ip != network.Next()
			})) {
				return false
			}
		}
	}
	return true
}

var errLayaOff = fmt.Errorf("the category model is turned off")

// courtDomains reads doctender.court_email_domains: the court email domains the firm
// lists, such as courts.mo.gov, separated by commas, spaces or new lines. Empty by
// default, so no state's courts are built in.
func courtDomains(raw string) []string {
	var out []string
	for _, d := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ';' || unicode.IsSpace(r) }) {
		d = strings.ToLower(strings.Trim(d, "@."))
		if d != "" {
			out = append(out, d)
		}
	}
	return out
}

// fromCourt is mail sent from one of the domains, or a subdomain of one: the address
// ends in the domain and closes with > or a quote, as a sender's address does.
func fromCourt(head string, domains []string) bool {
	low := strings.ToLower(head)
	for _, d := range domains {
		if regexp.MustCompile(`[@.]` + regexp.QuoteMeta(d) + `[>"]`).MatchString(low) {
			return true
		}
	}
	return false
}

// ruleCategory is a category decided without a model: a Zoom
// recording is a call or meeting, and mail from one of the firm's court email domains
// is a court notice. Empty when no rule applies.
func ruleCategory(source, head string, domains []string) string {
	switch {
	case strings.EqualFold(source, "zoom"):
		return "call_meeting"
	case strings.EqualFold(source, "email") && fromCourt(head, domains):
		return "court_notice"
	}
	return ""
}

// Only a compact model identifier, not free-form service text, belongs in
// logs or the published Markdown model field.
var layaModelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$`)

func layaModel(a layaAnswer) string {
	if m := strings.TrimSpace(a.Model); layaModelID.MatchString(m) {
		return m
	}
	return "laya"
}
