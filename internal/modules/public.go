package modules

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

const (
	publicPageRateKey     = "modules.public_page_rate_per_minute"
	publicPageMaxBytesKey = "modules.public_page_max_bytes"
)

// publicRate limits /p/{id}/ by IP for installed modules (CORE-32).
// ponytail: ceiling: counters live in this process. Upgrade path: shared Postgres hits.
// Trigger: more than one core process serves public pages.
type publicRate struct {
	mu   sync.Mutex
	hits map[string][]*publicHit
}

type publicHit struct {
	at     time.Time
	draft  publicDraft
	phases uint8
}

type publicDraft struct {
	endpoint string
	id       string
}

const (
	publicPrepare uint8 = 1 << iota
	publicSave
	publicCheck
)

var publicDraftID = regexp.MustCompile(`^[0-9A-Za-z._-]{1,128}$`)

func publicDraftPhase(r *http.Request, path string) (publicDraft, uint8) {
	if !strings.HasSuffix(path, "/autosave") {
		return publicDraft{}, 0
	}
	method := r.Method
	for _, phase := range []struct {
		name  string
		phase uint8
		valid bool
	}{
		{"X-Togavsu-Autosave-Prepare", publicPrepare, method == http.MethodGet},
		{"X-Togavsu-Autosave-Check", publicCheck, method == http.MethodGet},
		{"X-Togavsu-Autosave-Draft", publicSave, method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch},
	} {
		if !phase.valid {
			continue
		}
		id := r.Header.Get(phase.name)
		if publicDraftID.MatchString(id) {
			return publicDraft{endpoint: r.URL.RequestURI(), id: id}, phase.phase
		}
	}
	return publicDraft{}, 0
}

func (s *Service) publicHits() *publicRate {
	s.publicOnce.Do(func() {
		s.public = &publicRate{hits: map[string][]*publicHit{}}
	})
	return s.public
}

func (s *Service) admitPublic(ctx context.Context, key string, draft publicDraft, phase uint8) (time.Duration, *publicHit, error) {
	// The settings registry supplies the current limit. Keep the existing hits
	// when an admin changes it so the new limit applies to the same window.
	limit, err := s.intSetting(ctx, publicPageRateKey)
	if err != nil {
		return 0, nil, err
	}
	wait, hit := s.publicHits().allow(key, draft, phase, limit, s.now())
	return wait, hit, nil
}

func (r *publicRate) allow(key string, draft publicDraft, phase uint8, limit int, now time.Time) (time.Duration, *publicHit) {
	const window = time.Minute
	if limit <= 0 {
		limit = domain.PublicPageRatePerMin
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	hits := slices.DeleteFunc(r.hits[key], func(hit *publicHit) bool {
		return now.Sub(hit.at) >= window
	})
	r.hits[key] = hits
	if draft.id != "" {
		// Each stage can use the latest admission for this draft once. An
		// additional request for the same stage needs another slot.
		for _, hit := range slices.Backward(hits) {
			if hit.draft == draft {
				if hit.phases&phase == 0 {
					hit.phases |= phase
					return 0, nil
				}
				break
			}
		}
	}
	if len(hits) >= limit {
		return max(time.Second, window-now.Sub(hits[0].at)), nil
	}
	hit := &publicHit{at: now, draft: draft, phases: phase}
	r.hits[key] = append(hits, hit)
	r.evict(now, window)
	return 0, hit
}

func (r *publicRate) shareDraft(hit *publicHit, draft publicDraft, phase uint8) {
	r.mu.Lock()
	defer r.mu.Unlock()
	hit.draft, hit.phases = draft, phase
}

// evict drops keys whose hits all fall outside the rate window (caller holds mu).
func (r *publicRate) evict(now time.Time, window time.Duration) {
	if len(r.hits) < 64 {
		return
	}
	for k, hits := range r.hits {
		kept := slices.DeleteFunc(hits, func(hit *publicHit) bool { return now.Sub(hit.at) >= window })
		if len(kept) == 0 {
			delete(r.hits, k)
		} else {
			r.hits[k] = kept
		}
	}
}

// clientIP returns the client address for public-page rate limits (CORE-32).
// RemoteAddr is parsed with SplitHostPort (IPv6-safe). X-Forwarded-For is trusted
// only when the immediate peer looks like an on-host/docker reverse proxy; the
// right-most hop is the one the proxy appended.
func clientIP(r *http.Request) string {
	host := remoteHost(r.RemoteAddr)
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" && proxyPeer(host) {
		parts := strings.Split(xff, ",")
		if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
			return last
		}
	}
	if host != "" {
		return host
	}
	return r.RemoteAddr
}

// ClientIP is clientIP for the rest of the core, such as the address a payment
// plan's authorization records (PRD 5.5, PLN-03). It trusts the same proxies.
func ClientIP(r *http.Request) string { return clientIP(r) }

func remoteHost(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err == nil {
		return host
	}
	return strings.TrimSpace(addr)
}

func proxyPeer(host string) bool {
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

func publicCookieSecure(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// submittedPublicCSRF reads the CSRF token from the header or from a buffered form body
// (the body may already have been consumed for MaxBytesReader).
func submittedPublicCSRF(r *http.Request, body []byte) string {
	if v := r.Header.Get(PublicCSRFHeader); v != "" {
		return v
	}
	ct := r.Header.Get("Content-Type")
	media, params, _ := mime.ParseMediaType(ct)
	switch media {
	case "multipart/form-data":
		mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		for {
			part, err := mr.NextPart()
			if err != nil {
				break
			}
			name := part.FormName()
			raw, _ := io.ReadAll(io.LimitReader(part, 1<<20))
			_ = part.Close()
			if name == "csrf" {
				return string(raw)
			}
		}
	default:
		// application/x-www-form-urlencoded and unknown text forms.
		vals, err := url.ParseQuery(string(body))
		if err == nil {
			if v := vals.Get("csrf"); v != "" {
				return v
			}
		}
	}
	return ""
}

// publicPage proxies /p/{module_id}/... with no sign-in (CORE-32).
func (h *Handler) publicPage(w http.ResponseWriter, r *http.Request) {
	fail := func(err error) {
		applyOpaqueOriginCORS(w.Header(), r)
		writeErr(w, err)
	}
	moduleID := r.PathValue("module_id")
	// A header preflight neither identifies a draft nor reaches the module.
	// Charge the request it permits, including ordinary HTMX saves.
	if r.Header.Get("Access-Control-Request-Method") != "" && r.Header.Get("Access-Control-Request-Headers") != "" && answerOpaqueOriginCORS(w, r) {
		return
	}
	installed, err := h.Svc.hasInstalledID(r.Context(), moduleID)
	if err != nil {
		fail(proxyModuleLookupError(err))
		return
	}
	rel := strings.TrimPrefix(r.URL.Path, "/p/"+moduleID)
	if rel == "" {
		rel = "/"
	}
	// Unknown IDs share one bucket across all addresses, including draft requests.
	var key string
	var draft publicDraft
	var phase uint8
	var in *Installed
	validDraftRoute := func(in *Installed) bool {
		return in != nil && in.Enabled && in.Approved["public_pages:serve"] && in.Manifest.PublicPagePath(rel)
	}
	if installed {
		key = clientIP(r) + "/" + moduleID
		draft, phase = publicDraftPhase(r, rel)
		if phase != 0 {
			in = h.Svc.cachedInstalled(moduleID)
		}
	}
	var admittedDraft publicDraft
	var admittedPhase uint8
	if validDraftRoute(in) {
		admittedDraft, admittedPhase = draft, phase
	}
	wait, hit, err := h.Svc.admitPublic(r.Context(), key, admittedDraft, admittedPhase)
	if err != nil {
		fail(err)
		return
	}
	if wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())))
		fail(domain.RateLimited())
		return
	}
	if answerOpaqueOriginCORS(w, r) {
		return
	}
	if !installed {
		fail(domain.NotFound("module"))
		return
	}
	if in == nil {
		in, err = h.Svc.Installed(r.Context(), moduleID)
		if err != nil {
			fail(proxyModuleLookupError(err))
			return
		}
		// A cache miss uses a regular slot. Only a manifest that permits the
		// route can let the remaining stages share that slot.
		if phase != 0 && validDraftRoute(in) {
			h.Svc.publicHits().shareDraft(hit, draft, phase)
		}
	}
	if !in.Enabled || h.Svc.d.Runtime == nil {
		fail(domain.NotFound("module"))
		return
	}
	if !in.Approved["public_pages:serve"] {
		fail(&domain.APIError{Code: "scope_denied", Message: "module lacks the public_pages:serve scope"})
		return
	}
	if !in.Manifest.PublicPagePath(rel) {
		fail(domain.NotFound("page"))
		return
	}

	maxBytes, err := h.Svc.intSetting(r.Context(), publicPageMaxBytesKey)
	if err != nil {
		fail(err)
		return
	}
	if maxBytes <= 0 {
		maxBytes = domain.PublicPageMaxBytes
	}
	r.Body = http.MaxBytesReader(w, r.Body, int64(maxBytes))
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			applyOpaqueOriginCORS(w.Header(), r)
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			_, _ = w.Write([]byte(`{"code":"payload_too_large","message":"request body exceeds modules.public_page_max_bytes"}`))
			return
		}
		fail(domain.Invalid("body", "could not read the request body"))
		return
	}

	row, err := h.Svc.row(r.Context(), moduleID)
	if err != nil {
		fail(err)
		return
	}
	secret, err := h.Svc.open(row.WebhookSecret)
	if err != nil {
		fail(err)
		return
	}
	sec := []byte(secret)

	// CSRF: signed token (no allow-same-origin). Cookie is optional defense-in-depth;
	// opaque-origin HTMX may omit it, so MAC verification is authoritative.
	csrfCookie, _ := r.Cookie(PublicCSRFCookie)
	csrfTok := ""
	if csrfCookie != nil {
		csrfTok = csrfCookie.Value
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		if csrfTok == "" || CheckSignedPublicCSRF(sec, moduleID, csrfTok, csrfTok, h.Svc.now()) != nil {
			tok, err := IssueSignedPublicCSRF(sec, moduleID, 0, h.Svc.now())
			if err != nil {
				fail(err)
				return
			}
			csrfTok = tok
			http.SetCookie(w, &http.Cookie{
				Name: PublicCSRFCookie, Value: tok, Path: "/p/" + moduleID,
				HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: publicCookieSecure(r),
			})
		}
	default:
		submitted := submittedPublicCSRF(r, body)
		if err := CheckSignedPublicCSRF(sec, moduleID, csrfTok, submitted, h.Svc.now()); err != nil {
			fail(err)
			return
		}
	}

	// Refresh the page credential while keeping only the verified cookie's workflow.
	// Module-signed CSRF and caller-supplied ids cannot establish provenance.
	workflow := ""
	const workflowCookie = "togavsu_public_workflow"
	if cookie, err := r.Cookie(workflowCookie); err == nil {
		workflow, _ = h.Svc.PublicWorkflow(cookie.Value, moduleID)
	}
	var step string
	if workflow == "" {
		step, err = IssueStepToken(h.Svc.PublicStepKey(), moduleID, 30*time.Minute, h.Svc.now())
	} else {
		step, err = signStepToken(h.Svc.PublicStepKey(), StepToken{
			ModuleID: moduleID, Nonce: workflow,
			ExpiresAt: h.Svc.now().Add(30 * time.Minute).Unix(),
		})
	}
	if err != nil {
		fail(err)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: workflowCookie, Value: step, Path: "/p/" + moduleID,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: publicCookieSecure(r)})

	target, err := url.Parse(h.Svc.d.Runtime.BaseURL(moduleID))
	if err != nil {
		fail(domain.NotFound("module"))
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	r.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(body)), nil
	}
	passCSRF := csrfTok
	proxy := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = target.Scheme
			req.URL.Host = target.Host
			req.URL.Path = rel
			req.Host = target.Host
			req.Header.Del("Cookie")
			req.Header.Del("Authorization")
			req.Header.Set("X-Togavsu-Module", moduleID)
			req.Header.Set(PublicStepHeader, step)
			if passCSRF != "" {
				req.Header.Set(PublicCSRFPassHeader, passCSRF)
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del("Set-Cookie")
			// Always sandbox, including SVG/XML and empty Content-Type (sniffed as HTML).
			// Same rule as /hooks/ and /m/ when strip != "": never allow-same-origin.
			resp.Header.Set("Content-Security-Policy", "sandbox allow-scripts allow-forms allow-downloads allow-popups allow-popups-to-escape-sandbox")
			applyOpaqueOriginCORS(resp.Header, r)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Printf("modules: public proxy to %s: %v", moduleID, err)
			applyOpaqueOriginCORS(w.Header(), r)
			w.WriteHeader(http.StatusBadGateway)
		},
	}
	proxy.ServeHTTP(w, r)
}
