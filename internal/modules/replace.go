package modules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sort"
	"strings"

	"github.com/CharitonMedia/togavsu/api"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// domainSetting is the admin-page setting that names a domain's replacing module.
var domainSetting = map[string]string{
	DomainTime:     "modules.replace_time",
	DomainTrust:    "modules.replace_trust",
	DomainCalendar: "modules.replace_calendar",
}

// domainPrefixes are the API paths and screens each replaceable domain owns. When a
// module replaces the domain, these requests go to the module (PRD 9.5).
var domainPrefixes = map[string][]string{
	DomainCalendar: {"/api/v1/calendar-events", "/api/v1/deadlines", "/api/v1/calendar/", "/api/v1/ical-feeds", "/ical/",
		"/api/v1/widgets/upcoming-deadlines", "/api/v1/widgets/todays-calendar", "/calendar"},
	DomainTime: {"/api/v1/time-entries", "/api/v1/timers", "/api/v1/expenses", "/api/v1/invoices", "/api/v1/payments",
		"/api/v1/fee-items", "/api/v1/widgets/my-time", "/api/v1/widgets/running-timer", "/api/v1/widgets/unbilled-time", "/billing"},
	DomainTrust: {"/api/v1/trust", "/api/v1/widgets/trust-alerts", "/api/v1/widgets/replenishment-requests", "/trust"},
}

func pathIn(path, prefix string) bool {
	if strings.HasSuffix(prefix, "/") {
		return strings.HasPrefix(path, prefix)
	}
	return path == prefix || strings.HasPrefix(path, prefix+"/") || strings.HasPrefix(path, prefix+":") || strings.HasPrefix(path, prefix+"-")
}

// DomainOf names the replaceable domain a path belongs to, or "".
func DomainOf(path string) string {
	for d, prefixes := range domainPrefixes {
		for _, p := range prefixes {
			if pathIn(path, p) {
				return d
			}
		}
	}
	return ""
}

// contractPaths are the core's OpenAPI paths for a domain: what a replacing module must
// implement.
func contractPaths(d string) ([]string, error) {
	var spec struct {
		Paths map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(api.OpenAPI, &spec); err != nil {
		return nil, err
	}
	var out []string
	for p := range spec.Paths {
		if DomainOf(p) == d {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}

// Replacement returns the module serving domain d, or "" when the core does. A setting
// that names a module that isn't enabled or doesn't declare the domain leaves the core
// serving it.
func (s *Service) Replacement(ctx context.Context, d string) (string, error) {
	return s.replacement(ctx, d, false)
}

// ReplacementBatchContext bounds a forwarded batch by the module recovery deadline.
func ReplacementBatchContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, moduleRecoveryTimeout())
}

// ReplacementForWrite requires the selected handler to be resolved before a
// caller decides where to commit data.
// WithReplacementLifecycle holds module enablement stable during a local domain write.
func (s *Service) WithReplacementLifecycle(write func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return write()
}

func (s *Service) ReplacementForWrite(ctx context.Context, d string) (string, error) {
	return s.replacement(ctx, d, true)
}

func (s *Service) replacement(ctx context.Context, d string, strict bool) (string, error) {
	key, ok := domainSetting[d]
	if !ok {
		return "", invalid("domain", "time, trust, or calendar")
	}
	id, err := s.d.Settings.Get(ctx, key)
	if err != nil || id == "" {
		return "", err
	}
	in, err := s.Installed(ctx, id)
	if err != nil && strict && (!isNotFound(err) || errors.Is(err, errInstalledManifest)) {
		return "", fmt.Errorf("resolve replacement for %s: %w", d, err)
	}
	if err != nil || !in.Enabled || in.Manifest.Replaces != d {
		log.Printf("modules: %s names %q, which isn't an enabled %s replacement; the core serves %s", key, id, d, d)
		return "", nil
	}
	return id, nil
}

func (s *Service) replacing(ctx context.Context, module string) (string, error) {
	for d, key := range domainSetting {
		v, err := s.d.Settings.Get(ctx, key)
		if err != nil {
			return "", err
		}
		if v == module {
			return d, nil
		}
	}
	return "", nil
}

// SwitchDomain hands domain d to module (or back to the core when module is ""). The
// module must be enabled, declare replaces: d and publish an OpenAPI document covering
// every core path of the domain. The switch is a registry setting, so it applies on the
// next request and its old and new values go to the audit log.
func (s *Service) SwitchDomain(ctx context.Context, p domain.Principal, d, module string) (DomainHandler, error) {
	if demo.Enabled {
		return DomainHandler{}, domain.Forbidden(demo.Unavailable)
	}
	if err := requireAdmin(p); err != nil {
		return DomainHandler{}, err
	}
	key, ok := domainSetting[d]
	if !ok {
		return DomainHandler{}, invalid("domain", "time, trust, or calendar")
	}
	if module != "" {
		in, err := s.Installed(ctx, module)
		if err != nil || !in.Enabled {
			return DomainHandler{}, invalid("module", "module "+module+" isn't enabled")
		}
		if in.Manifest.Replaces != d {
			return DomainHandler{}, invalid("module", "module "+module+" doesn't declare replaces: "+d)
		}
		if err := s.checkContract(ctx, module, d); err != nil {
			return DomainHandler{}, err
		}
	}
	if _, err := s.d.Settings.Set(ctx, key, module, p); err != nil {
		return DomainHandler{}, err
	}
	err := s.commit(ctx, func(ctx context.Context) error {
		summary := d + " is served by the core again"
		if module != "" {
			summary = d + " is served by module " + module
		}
		return s.event(ctx, p, "domain.switched", module, summary, "")
	})
	if err != nil {
		return DomainHandler{}, err
	}
	return s.handlerOf(ctx, d)
}

// DomainHandler is the API contract's DomainHandler: which implementation serves a
// replaceable domain. module_id is empty when the core serves it.
type DomainHandler struct {
	Domain   string `json:"domain"`
	ModuleID string `json:"module_id"`
	Handler  string `json:"handler"`
}

// replaceableDomains in contract order.
var replaceableDomains = []string{DomainTime, DomainTrust, DomainCalendar}

// handlerOf reports who serves d on the next request: the module the setting names when
// it is an enabled replacement for d, otherwise the core.
func (s *Service) handlerOf(ctx context.Context, d string) (DomainHandler, error) {
	id, err := s.Replacement(ctx, d)
	if err != nil {
		return DomainHandler{}, err
	}
	if id == "" {
		return DomainHandler{Domain: d, Handler: "core"}, nil
	}
	return DomainHandler{Domain: d, ModuleID: id, Handler: "module"}, nil
}

// DomainHandlers lists time, trust and calendar with who serves each (contract
// listDomainHandlers).
func (s *Service) DomainHandlers(ctx context.Context, p domain.Principal) ([]DomainHandler, error) {
	if err := requireAdmin(p); err != nil {
		return nil, err
	}
	out := make([]DomainHandler, zero, len(replaceableDomains))
	for _, d := range replaceableDomains {
		h, err := s.handlerOf(ctx, d)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, nil
}

// checkContract reads the module's /api/v1/openapi.json and requires every core path of
// the domain with every method the core serves.
func (s *Service) checkContract(ctx context.Context, module, d string) error {
	if s.d.Runtime == nil {
		return domain.Conflict("no module runtime is configured")
	}
	want, err := contractPaths(d)
	if err != nil {
		return err
	}
	var core struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(api.OpenAPI, &core); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(s.d.Runtime.BaseURL(module), "/")+"/api/v1/openapi.json", nil)
	if err != nil {
		return err
	}
	resp, err := s.d.HTTP.Do(req)
	if err != nil {
		return domain.Conflict("module " + module + " didn't answer its OpenAPI document: " + err.Error())
	}
	defer resp.Body.Close()
	var got struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, limits().MaxPackageBytes)).Decode(&got) != nil {
		return domain.Conflict("module " + module + " has no readable OpenAPI document")
	}
	var missing []string
	for _, p := range want {
		for method := range core.Paths[p] {
			if !httpMethod(method) {
				continue
			}
			if _, ok := got.Paths[p][method]; !ok {
				missing = append(missing, strings.ToUpper(method)+" "+p)
			}
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return &domain.APIError{Code: domain.CodeValidation, Field: "module", Message: fmt.Sprintf("module %s doesn't implement the core %s contract: missing %s", module, d, strings.Join(missing, ", "))}
	}
	return nil
}

func httpMethod(m string) bool {
	switch m {
	case "get", "post", "put", "patch", "delete":
		return true
	}
	return false
}

// Principal resolves the caller of a request for the router. Nil means unauthenticated.
type Principal func(*http.Request) (domain.Principal, error)

type expectedReplacementKey struct{}

// WithExpectedReplacement binds an internal request to its preflighted module.
func WithExpectedReplacement(ctx context.Context, module string) context.Context {
	return context.WithValue(ctx, expectedReplacementKey{}, module)
}

// ExpectedReplacement returns the module an internal request was bound to.
func ExpectedReplacement(ctx context.Context) string {
	module, _ := ctx.Value(expectedReplacementKey{}).(string)
	return module
}

// Router sends a replaced domain's API calls and screens to the module, and everything
// else to next (PRD 9.5). The module gets a context token for the viewer instead of the
// core session cookie or bearer token. The core's handlers never see the request, so
// the core's own data for the domain is read-only while the module serves it.
func (s *Service) Router(principal Principal, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d := DomainOf(r.URL.Path)
		expected := ExpectedReplacement(r.Context())
		if d == "" && expected == "" {
			next.ServeHTTP(w, r)
			return
		}
		module, err := s.replacement(r.Context(), d, expected != "")
		if expected != "" {
			if err != nil {
				writeErr(w, err)
				return
			}
			if module != expected {
				writeErr(w, domain.Conflict("The replacement module changed. Retry the request."))
				return
			}
		}
		if err != nil || module == "" {
			if err != nil {
				log.Printf("modules: replacement lookup for %s: %v", d, err)
			}
			next.ServeHTTP(w, r)
			return
		}
		token := ""
		if principal != nil {
			if p, err := principal(r); err == nil && !p.UserID.IsZero() && p.ModuleID == "" {
				ct, err := s.IssueContext(r.Context(), p, module, "")
				if err != nil {
					writeErr(w, err)
					return
				}
				token = ct.Token
			}
		}
		s.proxy(module, "", token).ServeHTTP(w, r)
	})
}

// proxy forwards to the module, stripping the core's credentials. strip removes a path
// prefix (the /m/{id} frame prefix); token, when set, is sent as the context header.
func (s *Service) proxy(module, strip, token string) http.Handler {
	// Only frames can expose responses to opaque origins. Domain replacements
	// can carry a viewer context token from the staff session.
	allowOpaqueCORS := strip != ""
	target, err := url.Parse(s.d.Runtime.BaseURL(module))
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if allowOpaqueCORS {
				applyOpaqueOriginCORS(w.Header(), r)
			}
			http.Error(w, "module address is invalid", http.StatusBadGateway)
		})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if allowOpaqueCORS && answerOpaqueOriginCORS(w, r) {
			return
		}
		rp := &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(target)
				if strip != "" {
					pr.Out.URL.Path = strings.TrimPrefix(pr.Out.URL.Path, strip)
					if pr.Out.URL.Path == "" {
						pr.Out.URL.Path = "/"
					}
					pr.Out.URL.RawPath = ""
				}
				// CORE-36: forward an inbound context token through /m/ (and replacements).
				inbound := pr.In.Header.Get(ContextHeader)
				pr.Out.Header.Del("Cookie")
				pr.Out.Header.Del("Authorization")
				pr.Out.Header.Del(ContextHeader)
				pr.Out.Header.Del("X-Csrf-Token")
				pr.Out.Header.Del(FrameSessionCSRFHeader)
				if strip != "" && pr.In.Method == http.MethodGet {
					pr.Out.Header.Set("Cache-Control", "no-store")
					pr.Out.Header.Del("If-None-Match")
					pr.Out.Header.Del("If-Modified-Since")
					if csrf, _ := pr.In.Context().Value(frameSessionCSRFKey{}).(string); csrf != "" {
						pr.Out.Header.Set(FrameSessionCSRFHeader, csrf)
					}
				}
				switch {
				case inbound != "":
					pr.Out.Header.Set(ContextHeader, inbound)
				case token != "":
					pr.Out.Header.Set(ContextHeader, token)
				}
				pr.Out.Header.Set("X-Togavsu-Module", module)
			},
			ModifyResponse: func(resp *http.Response) error {
				// A module can't set cookies on the core's domain, and a module page runs in an
				// opaque origin even when opened outside its sandboxed frame, so its script
				// can't use the viewer's core session.
				resp.Header.Del("Set-Cookie")
				if strip != "" {
					resp.Header.Set("Cache-Control", "no-store")
					resp.Header.Del("Expires")
					if !keepsValidators(r.Context()) {
						resp.Header.Del("ETag")
						resp.Header.Del("Last-Modified")
					}
				}
				if strip != "" || strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
					// CORE-09: the header lists every capability a staff or client frame may
					// need; the frame's own sandbox attribute is the tighter of the two.
					// Neither ever includes allow-same-origin.
					resp.Header.Add("Content-Security-Policy", "sandbox allow-scripts allow-forms allow-downloads allow-popups allow-popups-to-escape-sandbox allow-top-navigation-by-user-activation")
				}
				if allowOpaqueCORS {
					applyOpaqueOriginCORS(resp.Header, r)
				}
				return nil
			},
			ErrorHandler: func(w http.ResponseWriter, in *http.Request, err error) {
				if pe, ok := in.Context().Value(proxyErrorKey{}).(*ProxyError); ok {
					pe.Err = err
				}
				log.Printf("modules: proxy to %s: %v", module, err)
				if allowOpaqueCORS {
					applyOpaqueOriginCORS(w.Header(), r)
				}
				http.Error(w, "module "+module+" is not answering", http.StatusBadGateway)
			},
		}
		rp.ServeHTTP(w, r)
	})
}

type proxyErrorKey struct{}

// ProxyError is why the module proxy got no answer from the module, for a caller in
// the core that has to tell a module that never got the request from one that may
// have done the work before its connection dropped.
type ProxyError struct{ Err error }

// WithProxyError returns a context whose module proxy records its failure in pe.
func WithProxyError(ctx context.Context) (context.Context, *ProxyError) {
	pe := &ProxyError{}
	return context.WithValue(ctx, proxyErrorKey{}, pe), pe
}

type keepValidatorsKey struct{}

// WithValidators returns a context whose /m/ proxy keeps the module's ETag and
// Last-Modified answer headers, which it otherwise strips. Only the core sets it,
// for a bot's tool call that needs them to send If-Match or If-Unmodified-Since
// later; no header or cookie a browser or module sends can turn it on, so a screen
// answer is always stripped.
func WithValidators(ctx context.Context) context.Context {
	return context.WithValue(ctx, keepValidatorsKey{}, true)
}

func keepsValidators(ctx context.Context) bool {
	keep, _ := ctx.Value(keepValidatorsKey{}).(bool)
	return keep
}

// FrameSessionCSRFHeader supplies authenticated /m/ GETs with the current
// browser session's module-bound frame token. Core API and other frames refuse it.
// Render it in a hidden form field named csrf.
const FrameSessionCSRFHeader = "X-Togavsu-Session-CSRF"

type frameSessionCSRFKey struct{}

// WithFrameSessionCSRF is used by the core after authenticating a cookie session.
// Inbound headers and cookies are never used as the source of this value.
func WithFrameSessionCSRF(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, frameSessionCSRFKey{}, token)
}
