package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/api"
	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

var sessionCookie = identity.SessionCookie("").Name

func (a *App) routes() {
	m := http.NewServeMux()
	if demo.Enabled {
		m.HandleFunc("POST /demo/sign-in/{role}", a.demoSignIn)
	}
	m.HandleFunc("GET /healthz", a.health)
	m.HandleFunc("GET /api/v1/health", a.health)
	m.HandleFunc("GET /api/v1/openapi.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(api.OpenAPI)
	})
	m.HandleFunc("GET /api/v1/setup", a.setupStatus)
	m.HandleFunc("POST /api/v1/setup", a.setupJSON)
	m.HandleFunc("POST /api/v1/auth/login", a.loginJSON)
	m.HandleFunc("POST /api/v1/auth/totp", a.totpJSON)
	m.HandleFunc("POST /api/v1/auth/recovery", a.recoveryJSON)
	m.HandleFunc("POST /api/v1/auth/totp/enroll", a.enrollJSON)
	m.HandleFunc("POST /api/v1/auth/totp/confirm", a.confirmJSON)
	m.HandleFunc("POST /api/v1/auth/logout", a.logoutJSON)
	m.HandleFunc("GET /api/v1/me", a.meJSON)
	m.HandleFunc("GET /api/v1/settings", a.settingsJSON)
	m.HandleFunc("GET /api/v1/settings/{setting_key}", a.settingJSON)
	m.HandleFunc("PATCH /api/v1/settings/{setting_key}", a.setSettingJSON)
	m.HandleFunc("POST /api/v1/settings/{setting_key}/reset", a.resetSettingJSON)
	m.HandleFunc("GET /api/v1/audit-log", a.auditJSON)
	m.HandleFunc("GET /api/v1/api-tokens", a.tokensJSON)
	m.HandleFunc("POST /api/v1/api-tokens", a.issueTokenJSON)
	m.HandleFunc("DELETE /api/v1/api-tokens/{token_id}", a.revokeTokenJSON)
	a.identityRoutes(m)
	a.meContactRoutes(m)
	a.meAppointmentsRoutes(m)
	a.meTrustRoutes(m)
	a.directoryRoutes(m)
	m.HandleFunc("GET /api/v1/modules/contact-phone-items", a.contactPhoneItemsJSON)
	m.HandleFunc("GET /api/v1/contacts/lookup-phone", a.lookupPhoneJSON)
	a.booksRoutes(m)
	a.clientAccessRoutes(m)
	a.intakeAdoptionRoutes(m)
	a.portalRoutes(m)
	a.portalLinkRoutes(m)
	a.lawPayRoutes(m)
	a.planRoutes(m)
	a.systemRoutes(m)
	a.moduleMailRoutes(m)
	a.eventRoutes(m)
	a.pasuTaskRoutes(m)
	a.pasuMeetingRoutes(m)
	a.pasuAssistantRoutes(m)
	a.pasuChatRoutes(m)
	a.pasuConnectRoutes(m)
	a.pasuBotRoutes(m)
	a.pasuProjectRoutes(m)
	a.fileShareRoutes(m)
	a.aiProviderRoutes(m)
	a.pasuInferenceRoutes(m)
	a.emailChangeRoutes(m)
	m.HandleFunc("POST /api/v1/custom-field-values:bulk", a.bulkCustomFields)
	m.HandleFunc("POST /mcp", a.mcp)
	a.backups.mount(m)
	a.backups.mountUpdates(m)
	a.backups.mountCarryovers(m)

	m.HandleFunc("GET /{$}", a.home)
	m.HandleFunc("GET /setup", a.setupPage)
	m.HandleFunc("POST /setup", a.setupPost)
	m.HandleFunc("POST /setup/confirm", a.confirmPost)
	m.HandleFunc("GET /login", a.loginPage)
	m.HandleFunc("POST /login", a.loginPost)
	m.HandleFunc("POST /login/totp", a.totpPost)
	m.HandleFunc("GET /recover", a.recoverPage)
	m.HandleFunc("POST /recover", a.recoverPost)
	m.HandleFunc("GET /recover/confirm", a.recoverConfirmPage)
	m.HandleFunc("POST /recover/confirm", a.recoverConfirmPost)
	m.HandleFunc("GET "+firstPasswordPath, a.firstPasswordPage)
	m.HandleFunc("POST "+firstPasswordPath, a.firstPasswordPost)
	m.HandleFunc("GET "+changePasswordPath, a.changePasswordPage)
	m.HandleFunc("POST "+changePasswordPath, a.changePasswordPost)
	m.HandleFunc("GET /logout", a.logoutPage)
	m.HandleFunc("POST /logout", a.logoutPost)
	m.HandleFunc("GET /admin/settings", a.settingsPage)
	m.HandleFunc("POST /admin/settings/{setting_key}", a.settingsPost)
	m.HandleFunc("POST /admin/settings/{setting_key}/reset", a.settingsResetPost)
	m.Handle("/", a.screens(http.HandlerFunc(a.dispatch)))
	a.mux = m
}

// domain is the service mux that serves r: the first of trust, billing and practice with
// a route for it, including a mounted path requested with the wrong method. A path no
// service routes falls to practice for its 404 or 405.
func (a *App) domain(r *http.Request) *http.ServeMux {
	for _, mux := range a.domains {
		if muxServes(mux, r, false) {
			return mux
		}
	}
	return a.domains[len(a.domains)-1]
}

func (a *App) dispatch(w http.ResponseWriter, r *http.Request) {
	if a.unmatchedAPI(r) {
		writeErr(w, domain.NotFound("operation"))
		return
	}
	// Core routes sit on a.mux beside the "/" catch-all that called dispatch, so a
	// wrong method never reaches that mux's own 405. Answer 405 and Allow here.
	if muxServes(a.mux, r, true) {
		writeMuxMethodNotAllowed(w, a.mux, r, true)
		return
	}
	a.domain(r).ServeHTTP(w, r)
}

// writeMuxMethodNotAllowed answers 405 with the Allow methods mux has for r's path.
func writeMuxMethodNotAllowed(w http.ResponseWriter, mux *http.ServeMux, r *http.Request, ignoreCatchAll bool) {
	allow := allowedMethods(mux, r, ignoreCatchAll)
	if len(allow) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Allow", strings.Join(allow, ", "))
	http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
}

func allowedMethods(mux *http.ServeMux, r *http.Request, ignoreCatchAll bool) []string {
	var allow []string
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions} {
		probe := r.Clone(r.Context())
		probe.Method = method
		if muxPattern(mux, probe, ignoreCatchAll) {
			allow = append(allow, method)
		}
	}
	return allow
}

// unmatchedAPI reports an /api/ path that no core, domain or ui mux serves, so
// the caller gets problem+json instead of the mux's plain 404. A mounted path
// requested with the wrong method is not unmatched: the mux still answers 405
// and Allow.
func (a *App) unmatchedAPI(r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		return false
	}
	if muxServes(a.mux, r, true) {
		return false
	}
	for _, mux := range a.domains {
		if muxServes(mux, r, false) {
			return false
		}
	}
	for _, mux := range a.uiMuxes {
		if muxServes(mux, r, true) {
			return false
		}
	}
	return true
}

// muxServes reports whether mux has a route for r's path. Handler matches method
// and path, so a wrong method on a mounted path is checked by probing the other
// methods rather than treating the empty pattern as an unknown path.
func muxServes(mux *http.ServeMux, r *http.Request, ignoreCatchAll bool) bool {
	if mux == nil {
		return false
	}
	if muxPattern(mux, r, ignoreCatchAll) {
		return true
	}
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions} {
		if method == r.Method {
			continue
		}
		probe := r.Clone(r.Context())
		probe.Method = method
		if muxPattern(mux, probe, ignoreCatchAll) {
			return true
		}
	}
	return false
}

func muxPattern(mux *http.ServeMux, r *http.Request, ignoreCatchAll bool) bool {
	_, pattern := mux.Handler(r)
	if pattern == "" {
		return false
	}
	return !ignoreCatchAll || pattern != "/"
}

// screenPrefixes are the server-rendered areas; staticPrefixes are their public assets.
var screenPrefixes = []string{"/practice/", "/billing", "/trust", "/pasu/notices", "/calendar", "/files/", "/matters/", "/doc-tender", "/admin/doc-tender"}
var staticPrefixes = []string{"/practice/static/", "/calendar/static/", "/files/static/", "/editor/", "/editor-host/"}

func isScreen(path string) bool {
	for _, p := range staticPrefixes {
		if strings.HasPrefix(path, p) {
			return false
		}
	}
	for _, p := range screenPrefixes {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}

// screens sends a signed-out browser on a practice, billing or trust screen to sign-in.
// API callers keep their 401; static files and anything else pass through.
func (a *App) screens(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = memoCaller(r)
		if r.Method == http.MethodGet && isScreen(r.URL.Path) {
			if _, err := a.principal(r); status(err) == http.StatusUnauthorized {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// openBeforeSetup are the paths a fresh install serves before setup completes. Sign-in
// stays open so an admin whose first code was wrong can sign in again and re-enroll.
func openBeforeSetup(path string) bool {
	switch path {
	case "/hooks/lawpay", "/healthz", "/api/v1/health", "/api/v1/openapi.json", "/api/v1/setup", "/setup", "/setup/confirm",
		"/api/v1/auth/login", "/api/v1/auth/totp/enroll", "/api/v1/auth/totp/confirm", "/login", "/favicon.ico",
		fileBytesPath, ModuleQuiescePath:
		return true
	}
	for _, p := range staticPrefixes {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}

// setupGate sends every request to first-run setup until firm, admin and two-factor exist.
func (a *App) setupGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if openBeforeSetup(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		ok, err := a.Ready(r.Context())
		if err != nil {
			writeErr(w, err)
			return
		}
		if ok {
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/mcp" {
			writeErr(w, &domain.APIError{Code: "setup_required", Message: "first-run setup is not complete"})
			return
		}
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
	})
}

func (a *App) health(w http.ResponseWriter, r *http.Request) {
	if err := a.Pool.PingContext(r.Context()); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "unavailable", "version": Version, "demo": demo.Enabled})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": Version, "demo": demo.Enabled})
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// callerMemo holds one request's authentication result, so the sign-in redirect gate,
// the service handler and the trust per-entry scope check authenticate once: one session
// touch and one api_rate_per_minute hit per request.
type callerMemo struct {
	done bool
	c    identity.Caller
	err  error
}

type callerKey struct{}

// memoCaller gives r one callerMemo for the whole request. Nested gates (password
// change, screens, the outer hold gate) may call it again; a second call keeps the
// existing memo so api_rate_per_minute counts once. A presented task authorization
// is stashed for mail_filing / mail_matching checks.
func memoCaller(r *http.Request) *http.Request {
	ctx := r.Context()
	if _, ok := ctx.Value(callerKey{}).(*callerMemo); !ok {
		ctx = context.WithValue(ctx, callerKey{}, &callerMemo{})
	}
	if g := r.Header.Get(modules.TaskAuthorizationHeader); g != "" {
		if modules.TaskAuth(ctx) == "" {
			ctx = modules.WithTaskAuth(ctx, g)
		}
	}
	return r.WithContext(ctx)
}

// caller authenticates a cookie session or a bearer token, once per memoized request.
// Cookie writes need the CSRF token from sign-in, in X-CSRF-Token or a csrf form field.
// A bearer call needs every scope the contract lists for that route; a route the contract
// does not list is denied.
func (a *App) caller(r *http.Request) (identity.Caller, error) {
	m, ok := r.Context().Value(callerKey{}).(*callerMemo)
	if !ok {
		return a.authenticate(r)
	}
	if !m.done {
		m.c, m.err = a.authenticate(r)
		m.done = true
	}
	return m.c, m.err
}

func (a *App) authenticate(r *http.Request) (identity.Caller, error) {
	in := identity.Presented{Write: !safeMethod(r.Method), Passive: passiveRead(r)}
	if strings.HasPrefix(r.URL.Path, "/m/") {
		in.FrameModule, _, _ = strings.Cut(strings.TrimPrefix(r.URL.Path, "/m/"), "/")
	}
	if c, err := r.Cookie(sessionCookie); err == nil {
		in.SessionToken = c.Value
	}
	if h := r.Header.Get("Authorization"); h != "" {
		token, ok := strings.CutPrefix(h, "Bearer ")
		if !ok || strings.TrimSpace(token) == "" {
			return identity.Caller{}, domain.Unauthenticated("authorization must be a bearer token")
		}
		in.Bearer = strings.TrimSpace(token)
	}
	if in.Write && in.SessionToken != "" {
		in.CSRF = r.Header.Get("X-CSRF-Token")
		// Receipt forms reach the password-change gate before billing can parse them.
		// Probe only a small prefix; billing parses the complete body after auth.
		if in.CSRF == "" && (receiptFormPath(r.URL.Path) || bankImportFormPath(r.URL.Path) || captureFormPath(r.URL.Path) || courtImportFormPath(r.URL.Path)) && strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
			in.CSRF = receiptFormCSRF(r)
		}
		if in.CSRF == "" && strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
			// ParseForm keeps its existing size limit. Save exactly the bytes it
			// consumes so the frame proxy can forward the original encoded body.
			var body bytes.Buffer
			original := r.Body
			if original != nil {
				r.Body = io.NopCloser(io.TeeReader(original, &body))
			}
			err := r.ParseForm()
			if original != nil {
				r.Body = struct {
					io.Reader
					io.Closer
				}{bytes.NewReader(body.Bytes()), original}
			}
			if err != nil {
				return identity.Caller{}, domain.Invalid("body", "invalid or oversized form body")
			}
			in.CSRF = r.Form.Get("csrf")
		}
	}
	// CORE-32: core-signed public-page credential as Authorization bearer. Limited to
	// public_operations first (refusePublicStepOutsideOps in principal), then the
	// route's contract scopes against the module's approved install scopes
	// (requirePublicStepRouteScopes). Modules receive the credential on each /p/
	// proxy as X-Togavsu-Public-Step. Scope checks run after the public_operations
	// gate so a missing contracts:call (etc.) does not mask a public_operations denial.
	if in.Bearer != "" && in.SessionToken == "" && modules.LooksLikePublicStep(in.Bearer) && a.ext != nil && a.ext.Modules != nil {
		moduleID, scopes, err := a.ext.Modules.AuthenticatePublicStep(r.Context(), in.Bearer)
		if err != nil {
			return identity.Caller{}, shared(err)
		}
		if r.Header.Get(modules.PublicStepHeader) == "" {
			r.Header.Set(modules.PublicStepHeader, in.Bearer)
		}
		return identity.Caller{
			Principal: domain.Principal{Source: domain.SourceModule, ModuleID: moduleID},
			Scopes:    scopes,
		}, nil
	}
	c, err := a.Identity.Authenticate(r.Context(), in)
	if err != nil {
		return identity.Caller{}, shared(err)
	}
	if in.Bearer != "" {
		if err := a.bearerRoute(r, c); err != nil {
			return identity.Caller{}, err
		}
	}
	return c, nil
}

// bearerRoute checks a token caller against the scopes the contract lists for r's
// route. A route the contract does not list is denied.
func (a *App) bearerRoute(r *http.Request, c identity.Caller) error {
	if moduleRuntimeRoute(r, c.Principal) {
		return nil
	}
	// /mcp itself needs no scope: each tools/call is checked against its own
	// operation's scopes when it is dispatched (mcpCaller).
	if r.Method == http.MethodPost && r.URL.Path == "/mcp" {
		return nil
	}
	t, ok := a.toolFor(r.Method, r.URL.Path)
	if !ok {
		return domain.Forbidden("this route is not available to tokens")
	}
	if entryTypeScoped[t.Name] {
		return nil
	}
	if err := c.RequireScopes(t.requiredScopes(r)...); err != nil {
		return shared(err)
	}
	return nil
}

// verifiedCaller is r's sign-in when a gate has already checked it without error.
func verifiedCaller(r *http.Request) (identity.Caller, bool) {
	m, ok := r.Context().Value(callerKey{}).(*callerMemo)
	if !ok || !m.done || m.err != nil {
		return identity.Caller{}, false
	}
	return m.c, true
}

// receiptCSRFBytes bounds all pre-authentication reads, including multipart headers
// and buffered read-ahead. 64 KiB comfortably fits the browser's first hidden csrf
// field and framing, without depending on the much larger configurable upload cap.
const receiptCSRFBytes = 64 << 10

func receiptFormCSRF(r *http.Request) string {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" || r.Body == nil {
		return ""
	}
	var body bytes.Buffer
	original := r.Body
	defer func() {
		// Replay even the parser's read-ahead, preserving every byte and Close.
		r.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(body.Bytes()), original), original}
	}()
	reader := multipart.NewReader(io.TeeReader(io.LimitReader(original, receiptCSRFBytes), &body), params["boundary"])
	for {
		part, err := reader.NextPart()
		if err != nil || part.FileName() != "" {
			return ""
		}
		if part.FormName() == "csrf" {
			token, err := io.ReadAll(part)
			if err != nil {
				return ""
			}
			return string(token)
		}
	}
}

// bankImportFormPath is the trust Bank statements import form, which uploads the
// statement file as multipart (PRD batch 3 section 7.4).
func bankImportFormPath(path string) bool {
	rest, ok := strings.CutPrefix(path, "/trust/bank/")
	if !ok {
		return false
	}
	id, suffix, ok := strings.Cut(rest, "/")
	return ok && id != "" && suffix == "import"
}

// captureFormPath is the new-contact paste and drop form, and the same read on
// the versioned API. Both post multipart. The csrf field is read here so the
// session check runs before the handler parses the file.
func captureFormPath(path string) bool {
	return path == "/practice/contacts/capture" || path == "/api/v1/contacts/capture"
}

// courtImportFormPath is the court-date drop, on the calendar and on a matter.
func courtImportFormPath(path string) bool {
	if path == "/calendar/court-proposals/import" {
		return true
	}
	rest, ok := strings.CutPrefix(path, "/matters/")
	if !ok {
		return false
	}
	_, suffix, ok := strings.Cut(rest, "/")
	return ok && suffix == "court-proposals/import"
}

func receiptFormPath(path string) bool {
	rest, ok := strings.CutPrefix(path, "/billing/expenses/")
	if !ok {
		return false
	}
	id, suffix, ok := strings.Cut(rest, "/")
	return ok && id != "" && suffix == "receipt"
}

// moduleRuntimeRoute reports a module token calling the runtime's module-facing routes
// that either sit outside the published contract (verify, own settings, published view)
// or need a trailing path wildcard the contract's single-segment {name} cannot express
// (module secrets with / in the name, CORE-06), and the module's screen layout calls
// (modules.LayoutRoutes). The module handler still enforces own-id and scope rules.
// ponytail: ceiling: verify/settings/views, module layout calls, plus secrets wildcard. Upgrade path: contract
// path params that span segments. Trigger: OpenAPI gains a multi-segment secret name form.
func moduleRuntimeRoute(r *http.Request, p domain.Principal) bool {
	if p.ModuleID == "" || p.Source != domain.SourceModule {
		return false
	}
	_, pattern := moduleRuntimeRoutes.Handler(r)
	switch pattern {
	case "POST /api/v1/modules/{module_id}/context-tokens/verify", "GET /api/v1/modules/{module_id}/settings":
		return moduleIDOf(r.URL.Path) == p.ModuleID
	case "GET /api/v1/modules/{module_id}/views/{view}":
		return true
	case "PUT /api/v1/modules/{module_id}/secrets/{name...}",
		"GET /api/v1/modules/{module_id}/secrets/{name...}",
		"DELETE /api/v1/modules/{module_id}/secrets/{name...}":
		return moduleIDOf(r.URL.Path) == p.ModuleID
	}
	if slices.Contains(modules.LayoutRoutes, pattern) {
		return moduleIDOf(r.URL.Path) == p.ModuleID
	}
	return false
}

// moduleRuntimeRoutes matches moduleRuntimeRoute's patterns.
var moduleRuntimeRoutes = func() *http.ServeMux {
	m := http.NewServeMux()
	for _, p := range []string{
		"POST /api/v1/modules/{module_id}/context-tokens/verify",
		"GET /api/v1/modules/{module_id}/settings",
		"GET /api/v1/modules/{module_id}/views/{view}",
		"PUT /api/v1/modules/{module_id}/secrets/{name...}",
		"GET /api/v1/modules/{module_id}/secrets/{name...}",
		"DELETE /api/v1/modules/{module_id}/secrets/{name...}",
	} {
		m.Handle(p, http.NotFoundHandler())
	}
	for _, p := range modules.LayoutRoutes {
		m.Handle(p, http.NotFoundHandler())
	}
	return m
}()

// moduleIDOf is the {module_id} segment of a /api/v1/modules/ path.
func moduleIDOf(path string) string {
	rest, _ := strings.CutPrefix(path, "/api/v1/modules/")
	id, _, _ := strings.Cut(rest, "/")
	return id
}

// shared maps identity's specific codes onto the shared error table, so every handler,
// including practice's, answers 400, 403 or 429 rather than 500.
func shared(err error) error {
	var api *domain.APIError
	if !errors.As(err, &api) {
		return err
	}
	switch api.Code {
	case "csrf_required":
		return err
	// CORE-36: keep scope_denied in the JSON body (status stays 403 via APIError.HTTPStatus).
	case "scope_denied":
		return err
	case "ambiguous_auth":
		return domain.Invalid("authorization", api.Message)
	case "locked_out":
		return &domain.APIError{Code: domain.CodeRateLimited, Message: api.Message}
	}
	return err
}

// principal is the hook practice and every core route use. Services check roles,
// client scope and attorney-only redaction against it.
// A module's call carrying a context token runs as the viewer (delegate). A module
// token with no context token is the service principal (CORE-01), audited as source
// service, and only reaches operations marked for it.
func (a *App) principal(r *http.Request) (domain.Principal, error) {
	c, err := a.caller(r)
	if err != nil {
		return c.Principal, err
	}
	p, err := a.delegate(r, c.Principal)
	p.Scopes = c.Scopes
	if err != nil {
		return p, err
	}
	// CORE-32: a public-page step credential is limited to public_operations on every
	// route, including after viewer delegation and before service-call elevation.
	// Approved install scopes are still required for the route (CU2-01).
	if err := a.refusePublicStepOutsideOps(r, p); err != nil {
		return p, err
	}
	if err := a.requirePublicStepRouteScopes(r, c); err != nil {
		return p, err
	}
	if step := r.Header.Get(modules.PublicStepHeader); step != "" {
		p.PublicWorkflowID, err = a.ext.Modules.PublicWorkflow(step, p.ModuleID)
		if err != nil {
			return p, err
		}
	}
	if r.Method == http.MethodGet && r.URL.Path == "/api/v1/calendar-events" && r.URL.Query().Get("view") == "occupancy" {
		if err := c.RequireScopes("calendar:read"); err != nil {
			return p, shared(err)
		}
		if a.ext == nil || a.ext.Modules == nil {
			return p, domain.Forbidden("occupancy module unavailable")
		}
		installed, err := a.ext.Modules.Installed(r.Context(), p.ModuleID)
		if err != nil || !installed.Enabled || !installed.Approved["calendar:read"] {
			return p, domain.Forbidden("calendar:read approval required")
		}
	}
	if moduleOwn(p) {
		runtime := moduleRuntimeRoute(r, p)
		if err := a.allowServiceCall(r, p); err != nil {
			return p, err
		}
		p.Source = domain.SourceService
		if err := a.elevateBooksReader(r, &p, c); err != nil {
			return p, err
		}
		// CORE-30: non-books service calls need a staff role so Decide allows them; UserID
		// stays zero.
		a.elevateServiceStaff(&p, r)
		// CORE-01: every service call writes an audit row (module, operation, source service),
		// including reads that would otherwise leave no write-side audit.
		if !runtime {
			if err := a.auditServiceCall(r, p); err != nil {
				return p, err
			}
		}
	}
	if p.ModuleID != "" && !p.UserID.IsZero() {
		if err := a.auditServiceCall(r, p); err != nil {
			return p, err
		}
	}
	return p, nil
}

// elevateServiceStaff gives a CORE-30 service principal the staff role when books
// elevation did not already assign roles.
func (a *App) elevateServiceStaff(p *domain.Principal, r *http.Request) {
	if len(p.Roles) > 0 || p.ModuleID == "" || p.Source != domain.SourceService {
		return
	}
	t, ok := a.toolFor(r.Method, r.URL.Path)
	if !ok || !serviceDelegation[t.Delegation] {
		return
	}
	p.Roles = []domain.Role{domain.RoleStaff}
}

// auditServiceCall appends one CORE-01 audit row for a module service principal call.
func (a *App) auditServiceCall(r *http.Request, p domain.Principal) error {
	if a.Audit == nil {
		return nil
	}
	t, ok := a.toolFor(r.Method, r.URL.Path)
	if !ok {
		return nil
	}
	id, err := domain.NewID()
	if err != nil {
		return err
	}
	_, err = a.Audit.Record(r.Context(), p, audit.Change{
		Entity: "service_call", EntityID: id, Field: "operation", New: t.Name, Reason: "service.call record=" + r.URL.Path,
		Read: r.Method == http.MethodGet,
	})
	return err
}

// serviceDelegation marks an operation a module's own token may call without a viewer.
// service_principal and delegated_viewer_or_service_principal are CORE-01 service calls.
// delegated_viewer_or_noninteractive is the grant path (publication, payment, refund,
// mail filing): the handler checks the grant or task-authorization header.
var serviceDelegation = map[string]bool{
	"service_principal":                     true,
	"delegated_viewer_or_service_principal": true,
	"delegated_viewer_or_noninteractive":    true,
}

// allowServiceCall refuses a module's own token on every operation that is not marked
// for a service principal or a noninteractive grant workflow (CORE-01). A task-authorization
// header only skips this gate for delegated_viewer_or_noninteractive (the grant path);
// a junk header on an unmarked write still answers scope_denied.
// Public-step limits are enforced in refusePublicStepOutsideOps (also for runtime routes).
func (a *App) allowServiceCall(r *http.Request, p domain.Principal) error {
	if moduleRuntimeRoute(r, p) {
		return nil
	}
	t, ok := a.toolFor(r.Method, r.URL.Path)
	if !ok {
		return domain.Forbidden("this route is not available to tokens")
	}
	if r.Header.Get(modules.TaskAuthorizationHeader) != "" && t.Delegation == "delegated_viewer_or_noninteractive" {
		return nil
	}
	if !serviceDelegation[t.Delegation] {
		return &domain.APIError{Code: "scope_denied", Message: "operation does not allow a module service call"}
	}
	return a.enforceServiceCallLimit(r.Context(), p, t.Name)
}

// refusePublicStepOutsideOps refuses a public-page step credential on any operation
// not listed under public_operations (CORE-32), including module runtime routes
// (secrets/settings), module-handler routes, and viewer-delegated calls.
func (a *App) refusePublicStepOutsideOps(r *http.Request, p domain.Principal) error {
	step := r.Header.Get(modules.PublicStepHeader)
	if step == "" || a.ext == nil || a.ext.Modules == nil {
		return nil
	}
	moduleID := p.ModuleID
	op := ""
	if t, ok := a.toolFor(r.Method, r.URL.Path); ok {
		op = t.Name
	}
	// Runtime secrets/settings/views have no public_operations name → always refuse.
	if moduleID != "" && moduleRuntimeRoute(r, domain.Principal{Source: domain.SourceModule, ModuleID: moduleID}) {
		op = ""
	}
	if op == "" || moduleID == "" {
		return &domain.APIError{Code: "scope_denied", Message: "operation is not in public_operations"}
	}
	return a.ext.Modules.CheckPublicStep(r.Context(), moduleID, step, op)
}

// requirePublicStepRouteScopes requires the route's contract scopes against the
// module's approved install scopes when a public-page step credential is present
// (CORE-32 / CU2-01). Runs after refusePublicStepOutsideOps so public_operations
// denials stay distinct from missing approved scopes.
func (a *App) requirePublicStepRouteScopes(r *http.Request, c identity.Caller) error {
	if r.Header.Get(modules.PublicStepHeader) == "" {
		return nil
	}
	if moduleRuntimeRoute(r, c.Principal) {
		return nil
	}
	t, ok := a.toolFor(r.Method, r.URL.Path)
	if !ok || entryTypeScoped[t.Name] {
		return nil
	}
	if err := c.RequireScopes(t.requiredScopes(r)...); err != nil {
		return shared(err)
	}
	return nil
}

// enforceServiceCallLimit applies modules.service_call_limit.<operation> when that
// setting exists (CORE-30). Operations without a dedicated setting are unlimited
// here; the firm-wide security.api_rate_per_minute still applies. A defined limit
// that cannot be read or parsed refuses the call (fail closed).
//
// ponytail: ceiling: counters live in this process and stale module/op keys are not
// pruned from the map after the window. Upgrade path: store hits in Postgres (or
// prune empty keys after each check) so a second core process shares the budget.
// trigger: more than one core process serves module API traffic, or the map grows
// past a few thousand keys under churn.
func (a *App) enforceServiceCallLimit(ctx context.Context, p domain.Principal, op string) error {
	if a.Settings == nil {
		return nil
	}
	key := "modules.service_call_limit." + op
	raw, err := a.Settings.Get(ctx, key)
	if err != nil {
		if errors.Is(err, settings.ErrUnknown) {
			// Not a CORE-30 limited operation.
			return nil
		}
		return &domain.APIError{Code: "scope_denied", Message: "service call limit unavailable for " + op}
	}
	limit, err := strconv.Atoi(raw)
	if err != nil || !serviceCallLimitOK(limit) {
		return &domain.APIError{Code: "scope_denied", Message: "service call limit unavailable for " + op}
	}
	id := p.ModuleID + "\x00" + op
	now := time.Now().UTC()
	window := serviceCallWindow()
	a.svcHitMu.Lock()
	defer a.svcHitMu.Unlock()
	if a.svcHits == nil {
		a.svcHits = map[string][]time.Time{}
	}
	var kept []time.Time
	for _, at := range a.svcHits[id] {
		if now.Sub(at) < window {
			kept = append(kept, at)
		}
	}
	if len(kept) >= limit {
		a.svcHits[id] = kept
		return domain.RateLimited()
	}
	a.svcHits[id] = append(kept, now)
	return nil
}

// serviceCallWindow is the minute named by modules.service_call_limit.* (CORE-30).
func serviceCallWindow() time.Duration { return time.Minute }

// serviceCallLimitOK rejects non-positive limits from a corrupt setting value.
func serviceCallLimitOK(n int) bool { return n >= 1 }

// status is the HTTP status for err: identity's own codes go through shared, and the
// two setup codes are conflicts.
func status(err error) int {
	var api *domain.APIError
	if !errors.As(shared(err), &api) {
		return http.StatusInternalServerError
	}
	if api.Code == "setup_code_invalid" {
		return http.StatusForbidden
	}
	if api.Code == "already_set_up" || api.Code == "setup_required" {
		return http.StatusConflict
	}
	return api.HTTPStatus()
}

func writeErr(w http.ResponseWriter, err error) {
	var api *domain.APIError
	if errors.As(err, &api) {
		writeProblem(w, status(err), api)
		return
	}
	if errors.Is(err, context.Canceled) {
		return
	}
	writeProblem(w, http.StatusInternalServerError, &domain.APIError{Code: "internal", Message: "Togavsu couldn't finish that request. Try again. If it keeps failing, use Report a problem at the bottom of the sidebar."})
}

// writeProblem keeps the HTTP status in the problem body too: MCP forwards this
// body inside an HTTP 200 tool result, where the route's status is otherwise lost.
func writeProblem(w http.ResponseWriter, code int, api *domain.APIError) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(struct {
		*domain.APIError
		Status int `json:"status"`
	}{api, code})
}

func writeResult(w http.ResponseWriter, result any, err error) {
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func writeJSON(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

func decode(r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	if err := dec.Decode(dst); err != nil {
		return domain.Invalid("body", "request body must be a JSON object")
	}
	return nil
}

func secure(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// signIn sets the identity session cookie and the CSRF cookie practice forms read.
// Both hold identity's values, so practice's double-submit check and identity's
// session-bound CSRF check accept the same token.
func signIn(w http.ResponseWriter, r *http.Request, res identity.LoginResult) {
	c := identity.SessionCookie(res.SessionToken)
	http.SetCookie(w, &http.Cookie{Name: c.Name, Value: c.Value, Path: c.Path, HttpOnly: c.HTTPOnly, Secure: secure(r), SameSite: http.SameSiteLaxMode})
	http.SetCookie(w, &http.Cookie{Name: practice.CSRFCookie, Value: res.CSRFToken, Path: "/", HttpOnly: true, Secure: secure(r), SameSite: http.SameSiteLaxMode})
}

func signOut(w http.ResponseWriter) {
	for _, name := range []string{sessionCookie, practice.CSRFCookie} {
		http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	}
}

func userJSON(u domain.User) map[string]any {
	roles, _ := domain.ParseRoles(u.Roles)
	if roles == nil {
		roles = []domain.Role{}
	}
	return map[string]any{
		"id": u.ID, "created_at": u.CreatedAt.UTC().Format(time.RFC3339), "created_by": u.CreatedBy,
		"updated_at": u.UpdatedAt.UTC().Format(time.RFC3339), "name": u.Name, "email": u.Email,
		"roles": roles, "active": u.Active,
	}
}

func loginJSON(res identity.LoginResult) map[string]any {
	out := map[string]any{"status": res.Status}
	if res.TOTPToken != "" {
		out["totp_token"] = res.TOTPToken
		out["next"] = "totp"
	}
	if res.EnrollmentToken != "" {
		out["enrollment_token"] = res.EnrollmentToken
		out["next"] = "enroll"
	}
	if res.SessionToken != "" {
		out["user"] = userJSON(res.User)
		out["csrf_token"] = res.CSRFToken
		out["must_change_password"] = res.User.MustChangePassword
		if res.User.MustChangePassword {
			out["next"] = "change_password"
		} else {
			out["next"] = "ready"
		}
	}
	if res.RecoveryCodes != nil {
		out["recovery_codes"] = res.RecoveryCodes
	}
	return out
}

func (a *App) setupStatus(w http.ResponseWriter, r *http.Request) {
	ok, err := a.Ready(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	out := map[string]bool{"ready": ok}
	if !ok {
		out["setup_code_required"] = true
	}
	writeJSON(w, http.StatusOK, out)
}

type setupBody struct {
	SetupCode        string `json:"setup_code"`
	FirmName         string `json:"firm_name"`
	TimeZone         string `json:"time_zone"`
	AdminName        string `json:"admin_name"`
	AdminEmail       string `json:"admin_email"`
	Password         string `json:"password"`
	BackupPassphrase string `json:"backup_passphrase"`
}

func (b setupBody) input() identity.SetupInput {
	return identity.SetupInput{FirmName: b.FirmName, TimeZone: b.TimeZone, AdminName: b.AdminName,
		AdminEmail: b.AdminEmail, Password: b.Password, BackupPassphrase: b.BackupPassphrase}
}

func enrollJSON(e identity.Enrollment) map[string]any {
	return map[string]any{"status": "totp_enrollment_required", "enrollment_token": e.EnrollmentToken, "otpauth_uri": e.OTPAuthURI, "secret": e.Secret}
}

func (a *App) setupJSON(w http.ResponseWriter, r *http.Request) {
	var body setupBody
	if err := decode(r, &body); err != nil {
		writeErr(w, err)
		return
	}
	e, err := a.setupWithCode(r, body)
	if err != nil {
		writeErr(w, err)
		return
	}
	a.beginFirstSetup(r.Context(), true)
	writeJSON(w, http.StatusCreated, enrollJSON(e))
}

func (a *App) loginJSON(w http.ResponseWriter, r *http.Request) {
	var body struct{ Email, Password string }
	if err := decode(r, &body); err != nil {
		writeErr(w, err)
		return
	}
	a.finish(w, r)(a.Identity.Login(r.Context(), body.Email, body.Password))
}

func (a *App) totpJSON(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TOTPToken string `json:"totp_token"`
		Code      string `json:"code"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, err)
		return
	}
	a.finish(w, r)(a.Identity.VerifyTOTP(r.Context(), body.TOTPToken, body.Code))
}

func (a *App) recoveryJSON(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TOTPToken    string `json:"totp_token"`
		RecoveryCode string `json:"recovery_code"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, err)
		return
	}
	a.finish(w, r)(a.Identity.VerifyRecovery(r.Context(), body.TOTPToken, body.RecoveryCode))
}

func (a *App) enrollJSON(w http.ResponseWriter, r *http.Request) {
	var body struct {
		EnrollmentToken string `json:"enrollment_token"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, err)
		return
	}
	e, err := a.Identity.StartEnrollment(r.Context(), body.EnrollmentToken)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, enrollJSON(e))
}

func (a *App) confirmJSON(w http.ResponseWriter, r *http.Request) {
	var body struct {
		EnrollmentToken string `json:"enrollment_token"`
		Code            string `json:"code"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, err)
		return
	}
	a.finish(w, r)(a.Identity.ConfirmEnrollment(r.Context(), body.EnrollmentToken, body.Code))
}

// finish writes a login step and signs the browser in when it authenticated.
func (a *App) finish(w http.ResponseWriter, r *http.Request) func(identity.LoginResult, error) {
	return func(res identity.LoginResult, err error) {
		if err != nil {
			writeErr(w, err)
			return
		}
		if res.SessionToken != "" {
			signIn(w, r, res)
		}
		writeJSON(w, http.StatusOK, loginJSON(res))
	}
}

func (a *App) logoutJSON(w http.ResponseWriter, r *http.Request) {
	c, err := a.caller(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.Identity.Logout(r.Context(), c); err != nil {
		writeErr(w, err)
		return
	}
	signOut(w)
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) meJSON(w http.ResponseWriter, r *http.Request) {
	// CORE-36: a module bearer with X-Togavsu-Context-Token answers as the viewer.
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	// Only the signed-in profile editor gets these fields. Preserve the
	// existing identity view for module contexts, tokens and clients.
	if p.Source == domain.SourceUI && p.ModuleID == "" && (domain.FirmPerson(p) || p.HasRole(domain.RoleAccountant)) && a.UI != nil && a.UI.Accounts != nil {
		me, err := a.UI.Accounts.Me(r.Context(), p)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, profileJSON(me))
		return
	}
	u, err := a.Users.Get(r.Context(), p.UserID)
	if err != nil {
		writeErr(w, domain.Unauthenticated("sign in is required"))
		return
	}
	out := userJSON(u)
	if !u.ContactID.IsZero() {
		out["linked_contact_id"] = u.ContactID
	} else {
		out["linked_contact_id"] = nil
	}
	if practice.ClientOnly(p) && a.Practice != nil {
		n, err := a.Practice.CountAccessEndedMatters(r.Context(), p)
		if err != nil {
			writeErr(w, err)
			return
		}
		out["access_ended_matters"] = n
	}
	writeJSON(w, http.StatusOK, out)
}

// admin authorizes settings and the audit log in the service layer of this package:
// only an admin principal, by session or by a token that carries the route's scope.
func (a *App) admin(r *http.Request) (domain.Principal, error) {
	c, err := a.adminCaller(r)
	return c.Principal, err
}

func (a *App) adminCaller(r *http.Request) (identity.Caller, error) {
	c, err := a.caller(r)
	if err != nil {
		return identity.Caller{}, err
	}
	if !c.Principal.HasRole(domain.RoleAdmin) {
		return identity.Caller{}, domain.Forbidden("admin role is required")
	}
	return c, nil
}

func settingJSON(e settings.Entry) map[string]any {
	out := map[string]any{
		"key": e.Key, "label": e.Label, "type": e.Kind, "tab": e.Tab, "default": e.Default, "configured": e.Overridden,
		"locked": e.Locked, "help": settingHelp(e),
	}
	if e.Secret {
		out["value"] = nil
		out["configured"] = e.SecretSet
	} else {
		out["value"] = e.Value
	}
	if len(e.Allowed) > 0 {
		out["allowed"] = e.Allowed
	}
	return out
}

// settingHelp is the full help an API or agent client reads: the short
// line, the longer note the settings page shows beside it, and the unit for
// money settings. Most money settings are stored and patched as dollars and
// cents ("250.00"); the few marked CentsWhole are whole cents ("17500").
func settingHelp(e settings.Entry) string {
	parts := []string{e.Help}
	if e.More != "" {
		parts = append(parts, e.More)
	}
	switch {
	case e.Kind == settings.KindCents && e.CentsWhole:
		parts = append(parts, "The value is in whole cents, so 17500 means $175.00.")
	case e.Kind == settings.KindCents:
		parts = append(parts, "The value is in dollars and cents, so 250.00 means $250.00.")
	}
	return strings.Join(parts, " ")
}

func (a *App) entry(ctx context.Context, key string) (settings.Entry, error) {
	list, err := a.Settings.List(ctx)
	if err != nil {
		return settings.Entry{}, err
	}
	for _, e := range list {
		if e.Key == key {
			return e, nil
		}
	}
	return settings.Entry{}, domain.NotFound("setting")
}

func (a *App) settingsJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if p.ModuleID != "" {
		e, err := a.moduleContractSetting(r, p, "modules.contract_call_max_bytes")
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": []map[string]any{settingJSON(e)}, "page": page(domain.APIPageSizeMin)})
		return
	}
	if !p.HasRole(domain.RoleAdmin) {
		writeErr(w, domain.Forbidden("admin role is required"))
		return
	}
	list, err := a.Settings.List(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	data := make([]map[string]any, 0, len(list))
	for _, e := range list {
		if tab := r.URL.Query().Get("tab"); tab != "" && tab != e.Tab {
			continue
		}
		data = append(data, settingJSON(e))
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data, "page": page(len(data))})
}

func (a *App) settingJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if p.ModuleID != "" {
		e, err := a.moduleContractSetting(r, p, r.PathValue("setting_key"))
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, settingJSON(e))
		return
	}
	if !p.HasRole(domain.RoleAdmin) {
		writeErr(w, domain.Forbidden("admin role is required"))
		return
	}
	e, err := a.entry(r.Context(), r.PathValue("setting_key"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, settingJSON(e))
}

// settingValue accepts a JSON string as is and any other JSON value as its text.
func settingValue(raw json.RawMessage) (string, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil || v == nil {
		return "", domain.Invalid("value", "value is required")
	}
	return string(raw), nil
}

func (a *App) setSettingJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.admin(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var body struct {
		Value json.RawMessage `json:"value"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, err)
		return
	}
	value, err := settingValue(body.Value)
	if err != nil {
		writeErr(w, err)
		return
	}
	key := r.PathValue("setting_key")
	if _, err := a.Settings.Set(r.Context(), key, value, p); err != nil {
		writeErr(w, settingErr(err))
		return
	}
	a.onSettingChanged(r.Context(), key)
	a.settingJSON(w, r)
}

func (a *App) resetSettingJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.admin(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	key := r.PathValue("setting_key")
	if _, err := a.Settings.Reset(r.Context(), key, p); err != nil {
		writeErr(w, settingErr(err))
		return
	}
	a.onSettingChanged(r.Context(), key)
	a.settingJSON(w, r)
}

// settingErr turns registry validation into a 400 and an unknown key into a 404.
func settingErr(err error) error {
	var api *domain.APIError
	if errors.As(err, &api) {
		return err
	}
	if strings.Contains(err.Error(), "unknown") {
		return domain.NotFound("setting")
	}
	return domain.Invalid("value", err.Error())
}

func tokenJSON(t identity.TokenView) map[string]any {
	return map[string]any{
		"id": t.ID, "created_at": t.CreatedAt.UTC().Format(time.RFC3339), "created_by": t.UserID,
		"updated_at": t.CreatedAt.UTC().Format(time.RFC3339), "name": t.Name, "owner_user_id": t.UserID,
		"module_id": t.ModuleID, "scopes": t.Scopes, "revoked": t.Revoked,
	}
}

func (a *App) tokensJSON(w http.ResponseWriter, r *http.Request) {
	c, err := a.caller(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	list, err := a.Identity.ListTokens(r.Context(), c)
	if err != nil {
		writeErr(w, err)
		return
	}
	data := make([]map[string]any, 0, len(list))
	for _, t := range list {
		data = append(data, tokenJSON(t))
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data, "page": page(len(data))})
}

func (a *App) issueTokenJSON(w http.ResponseWriter, r *http.Request) {
	c, err := a.caller(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var body struct {
		Name     string    `json:"name"`
		UserID   domain.ID `json:"owner_user_id"`
		ModuleID string    `json:"module_id"`
		Scopes   []string  `json:"scopes"`
		Approved []string  `json:"approved_scopes"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, err)
		return
	}
	// A token is bound to a user or to a module, never both: only a user token
	// defaults to the caller.
	if body.UserID.IsZero() && body.ModuleID == "" {
		body.UserID = c.Principal.UserID
	}
	out, err := a.Identity.IssueToken(r.Context(), c, identity.Issue{Name: body.Name, UserID: body.UserID, ModuleID: body.ModuleID, Scopes: body.Scopes, Approved: body.Approved})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"token": tokenJSON(out.Token), "secret": out.Secret})
}

func (a *App) revokeTokenJSON(w http.ResponseWriter, r *http.Request) {
	c, err := a.caller(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.Identity.RevokeToken(r.Context(), c, domain.ID(r.PathValue("token_id"))); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
