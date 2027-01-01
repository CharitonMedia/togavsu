package modules_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

func TestPGUnknownPublicModuleIDsShareLimiter(t *testing.T) {
	e := newEnv(t)
	routes := e.h.Routes()
	for i := 0; i <= 60; i++ {
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/p/missing-%d/save", i), nil)
		req.Header.Set("Origin", "null")
		res := httptest.NewRecorder()
		routes.ServeHTTP(res, req)
		want := http.StatusNotFound
		if i == 60 {
			want = http.StatusTooManyRequests
		}
		if res.Code != want || res.Header().Get("Access-Control-Allow-Origin") != "null" {
			t.Fatalf("unknown module %d: status %d, want %d, headers %v", i, res.Code, want, res.Header())
		}
	}
}

func TestPGPublicProxyExpiredCSRFHasOpaqueCORS(t *testing.T) {
	e := newEnv(t)
	e.rt.Handle("matter-clock", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/save" {
			if r.Method != http.MethodGet || r.Header.Get("X-Togavsu-Autosave-Prepare") != "example" {
				t.Error("expired CSRF reached the module")
			}
			w.Header().Set("X-Togavsu-Autosave", "not-saved")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	res := e.do("POST", "/api/v1/modules", e.build(func(f map[string][]byte) {
		replace(f, modules.ManifestFile, "permissions:\n", "permissions:\n  - scope: public_pages:serve\n    reason: Public forms.\n")
		replace(f, modules.ManifestFile, "tabs:\n", "public_pages:\n  - path: /save\ntabs:\n")
	}), e.as("admin")...)
	if res.code != http.StatusAccepted {
		t.Fatalf("install: %d %s", res.code, res.body)
	}
	e.approveAll("matter-clock")

	prepare, err := http.NewRequest(http.MethodGet, e.srv.URL+"/p/matter-clock/save", nil)
	if err != nil {
		t.Fatal(err)
	}
	prepare.Header.Set("Origin", "null")
	prepare.Header.Set("X-Togavsu-Autosave-Prepare", "example")
	prepared, err := http.DefaultClient.Do(prepare)
	if err != nil {
		t.Fatal(err)
	}
	prepared.Body.Close()
	if prepared.StatusCode != http.StatusNoContent || prepared.Header.Get("Access-Control-Allow-Origin") != "null" ||
		prepared.Header.Get("X-Togavsu-Autosave") != "not-saved" {
		t.Fatalf("preparation status %d, headers %v", prepared.StatusCode, prepared.Header)
	}

	secret := e.rt.Last("matter-clock").Secrets["togavsu_webhook_secret"]
	token, err := modules.IssueSignedPublicCSRF([]byte(secret), "matter-clock", time.Minute, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, e.srv.URL+"/p/matter-clock/save", strings.NewReader("name=Old"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", "null")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set(modules.PublicCSRFHeader, token)
	rejected, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer rejected.Body.Close()
	if rejected.StatusCode != http.StatusForbidden || rejected.Header.Get("Access-Control-Allow-Origin") != "null" ||
		rejected.Header.Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatalf("expired CSRF status %d, headers %v", rejected.StatusCode, rejected.Header)
	}
}

func TestPGModuleProxyBadGatewayHasOpaqueCORS(t *testing.T) {
	e := newEnv(t)
	const module = "matter-clock"
	res := e.do("POST", "/api/v1/modules", e.build(func(f map[string][]byte) {
		replace(f, modules.ManifestFile, "permissions:\n", "permissions:\n  - scope: public_pages:serve\n    reason: Public forms.\n")
		replace(f, modules.ManifestFile, "tabs:\n", "public_pages:\n  - path: /autosave\ntabs:\n")
	}), e.as("admin")...)
	if res.code != http.StatusAccepted {
		t.Fatalf("install: %d %s", res.code, res.body)
	}
	e.approveAll(module)
	secret := e.rt.Last(module).Secrets["togavsu_webhook_secret"]
	csrf, err := modules.IssueSignedPublicCSRF([]byte(secret), module, 0, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.rt.Stop(e.ctx, module); err != nil {
		t.Fatal(err)
	}
	routes := e.h.Routes()
	for _, path := range []string{"/p/" + module + "/autosave", "/m/" + module + "/autosave"} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("name=Avery"))
			req.Header.Set("Origin", "null")
			req.Header.Set(modules.PublicCSRFHeader, csrf)
			w := httptest.NewRecorder()
			routes.ServeHTTP(w, req)
			if w.Code != http.StatusBadGateway || w.Header().Get("Access-Control-Allow-Origin") != "null" ||
				w.Header().Get("Access-Control-Allow-Credentials") != "true" ||
				!strings.Contains(w.Header().Get("Access-Control-Expose-Headers"), "X-Togavsu-Autosave") ||
				w.Header().Get("Vary") != "Origin" {
				t.Fatalf("status %d, headers %v, body %s", w.Code, w.Header(), w.Body.String())
			}
		})
	}
}

// A module that limits or records visitors by address has to see the visitor, not the
// proxy in front of the core: with the proxy's address, all visitors share one limit.
func TestPGPublicProxyPassesOnlyTheVisitorAddress(t *testing.T) {
	e := newEnv(t)
	const module = "matter-clock"
	var hops []string
	e.rt.Handle(module, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hops = r.Header.Values("X-Forwarded-For")
		w.WriteHeader(http.StatusNoContent)
	}))
	res := e.do("POST", "/api/v1/modules", e.build(func(f map[string][]byte) {
		replace(f, modules.ManifestFile, "permissions:\n", "permissions:\n  - scope: public_pages:serve\n    reason: Public forms.\n")
		replace(f, modules.ManifestFile, "tabs:\n", "public_pages:\n  - path: /save\ntabs:\n")
	}), e.as("admin")...)
	if res.code != http.StatusAccepted {
		t.Fatalf("install: %d %s", res.code, res.body)
	}
	e.approveAll(module)
	routes := e.h.Routes()
	for _, tc := range []struct{ name, peer, header, want string }{
		{"behind a proxy", "192.168.240.4:41000", "203.0.113.7", "203.0.113.7"},
		{"another visitor behind it", "192.168.240.4:41001", "203.0.113.8", "203.0.113.8"},
		{"made-up hop before the proxy's", "192.168.240.4:41002", "198.51.100.1, 203.0.113.7", "203.0.113.7"},
		{"IPv6 visitor", "192.168.240.4:41003", "2001:db8::7", "2001:db8::7"},
		{"no proxy, made-up header", "203.0.113.9:41004", "198.51.100.1", "203.0.113.9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hops = nil
			req := httptest.NewRequest(http.MethodGet, "/p/"+module+"/save", nil)
			req.RemoteAddr = tc.peer
			req.Header.Set("X-Forwarded-For", tc.header)
			res := httptest.NewRecorder()
			routes.ServeHTTP(res, req)
			if res.Code != http.StatusNoContent {
				t.Fatalf("status %d: %s", res.Code, res.Body)
			}
			if !slices.Equal(hops, []string{tc.want}) {
				t.Fatalf("the module was told %q, want only %q", hops, tc.want)
			}
		})
	}
}

func TestPGPublicSaveChargesEveryRequest(t *testing.T) {
	e := newEnv(t)
	routes := e.h.Routes()
	const rate = "modules.public_page_rate_per_minute"
	const revisionHeader = "X-Togavsu-Autosave-Revision"
	var revision string
	clientAddr := "192.0.2.1:1234"
	setRate := func(value string) {
		t.Helper()
		if _, err := e.app.Settings.Set(e.ctx, rate, value, e.admin); err != nil {
			t.Fatal(err)
		}
	}
	request := func(method, path, header, value, token string, want int) http.Header {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader("name=Avery"))
		req.RemoteAddr = clientAddr
		req.Header.Set("Origin", "null")
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if header != "" {
			req.Header.Set(header, value)
		}
		if method == http.MethodOptions {
			req.Header.Set("Access-Control-Request-Method", token)
		} else if token != "" {
			req.Header.Set(modules.PublicCSRFHeader, token)
			if value == "first" && revision != "" {
				req.Header.Set(revisionHeader, revision)
			}
		}
		res := httptest.NewRecorder()
		routes.ServeHTTP(res, req)
		if res.Code != want || res.Header().Get("Access-Control-Allow-Origin") != "null" {
			t.Fatalf("%s %s %s: status %d, want %d, headers %v, body %s", method, path, header, res.Code, want, res.Header(), res.Body.String())
		}
		return res.Header()
	}
	const installed = "/p/matter-clock/api/responses/example/autosave"
	const frame = "/m/matter-clock/api/responses/example/autosave"
	const unknown = "/p/missing/save"
	const prepare = "X-Togavsu-Autosave-Prepare"
	const draft = "X-Togavsu-Autosave-Draft"
	const check = "X-Togavsu-Autosave-Check"
	const preflight = "Access-Control-Request-Headers"
	setRate("2")
	request(http.MethodGet, unknown, "", "", "", http.StatusNotFound)
	setRate("1")
	request(http.MethodGet, "/p/another-missing/save", "", "", "", http.StatusTooManyRequests)

	var writes atomic.Int32
	handler := forms.AutosaveHandlerWithAuthorization(func(*http.Request, forms.AutosavePatch) (forms.Answers, error) {
		writes.Add(1)
		return nil, nil
	}, func(r *http.Request) (string, error) { return r.URL.RequestURI(), nil })
	e.rt.Handle("matter-clock", handler)
	res := e.do("POST", "/api/v1/modules", e.build(func(f map[string][]byte) {
		replace(f, modules.ManifestFile, "permissions:\n", "permissions:\n  - scope: public_pages:serve\n    reason: Public forms.\n")
		replace(f, modules.ManifestFile, "tabs:\n", "public_pages:\n  - path: /api/responses\n  - path: /other\ntabs:\n")
	}), e.as("admin")...)
	if res.code != http.StatusAccepted {
		t.Fatalf("install: %d %s", res.code, res.body)
	}
	e.approveAll("matter-clock")
	secret := e.rt.Last("matter-clock").Secrets["togavsu_webhook_secret"]
	token, err := modules.IssueSignedPublicCSRF([]byte(secret), "matter-clock", time.Minute, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// One slot permits preparation only, not a caller-declared sequence of stages.
	request(http.MethodOptions, installed, preflight, strings.ToLower(prepare), http.MethodGet, http.StatusNoContent)
	h := request(http.MethodGet, installed, prepare, "first", token, http.StatusNoContent)
	revision = h.Get(revisionHeader)
	if revision == "" {
		t.Fatal("missing revision")
	}
	request(http.MethodPost, installed, draft, "first", token, http.StatusTooManyRequests)
	request(http.MethodGet, installed, check, "first", token, http.StatusTooManyRequests)
	setRate("2")
	h = request(http.MethodPost, installed, draft, "first", token, http.StatusNoContent)
	if h.Get("X-Togavsu-Autosave") != "saved" {
		t.Fatal("save not acknowledged")
	}
	request(http.MethodGet, installed, check, "first", token, http.StatusTooManyRequests)
	setRate("3")
	h = request(http.MethodGet, installed, check, "first", token, http.StatusNoContent)
	if h.Get("X-Togavsu-Autosave") != "saved" {
		t.Fatal("receipt not acknowledged")
	}
	request(http.MethodGet, installed, prepare, "second", token, http.StatusTooManyRequests)
	setRate("1")
	clientAddr = "192.0.2.10:1234"
	const ordinaryPath = "/p/matter-clock/api/responses/example/save"
	h = request(http.MethodGet, ordinaryPath, prepare, "first", token, http.StatusNoContent)
	revision = h.Get(revisionHeader)
	request(http.MethodPost, ordinaryPath, draft, "first", token, http.StatusTooManyRequests)
	for i, tc := range []struct {
		preparePath, checkPath string
		prepareStatus          int
	}{
		{installed, "/p/matter-clock/api/responses/second/autosave", http.StatusNoContent},
		{installed, installed + "?response=second", http.StatusNoContent},
		{"/p/matter-clock/other", "/p/matter-clock/other", http.StatusNoContent},
		{"/p/matter-clock/hidden/autosave", "/p/matter-clock/hidden/autosave", http.StatusNotFound},
	} {
		clientAddr = fmt.Sprintf("192.0.2.%d:1234", i+2)
		request(http.MethodGet, tc.preparePath, prepare, "first", token, tc.prepareStatus)
		h := request(http.MethodGet, tc.checkPath, check, "first", token, http.StatusTooManyRequests)
		if h.Get("Retry-After") == "" {
			t.Fatal("a request that needs another slot must get a retry time")
		}
	}
	clientAddr = "192.0.2.1:1234"
	setRate("4")
	request(http.MethodGet, installed, prepare, "second", token, http.StatusNoContent)
	if got := writes.Load(); got != 1 {
		t.Fatalf("save callback ran %d times", got)
	}
	if _, err := e.svc.Disable(e.ctx, e.admin, "matter-clock"); err != nil {
		t.Fatal(err)
	}
	request(http.MethodOptions, frame, preflight, draft, http.MethodPost, http.StatusNoContent)
	request(http.MethodPost, frame, draft, "disabled", token, http.StatusNotFound)
}

func TestPGModuleProxyLookupFailuresAreRetryable(t *testing.T) {
	e := newEnv(t)
	e.rt.Handle("matter-clock", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/autosave" {
			t.Errorf("module received %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	res := e.do("POST", "/api/v1/modules", e.build(nil), e.as("admin")...)
	if res.code != http.StatusAccepted {
		t.Fatalf("install: %d %s", res.code, res.body)
	}
	e.approveAll("matter-clock")
	exec := func(query string) {
		t.Helper()
		if _, err := e.app.Pool.ExecContext(e.ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	check := func(routes http.Handler, path string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.Header.Set("Origin", "null")
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, req)
		if w.Code != want || w.Header().Get("Access-Control-Allow-Origin") != "null" ||
			w.Header().Get("Access-Control-Allow-Credentials") != "true" {
			t.Fatalf("%s: status %d, want %d, headers %v", path, w.Code, want, w.Header())
		}
	}
	const frame = "/m/matter-clock/autosave"
	const public = "/p/matter-clock/autosave"
	cold := modules.NewHandler(e.service(t, nil), nil).Routes()
	exec("ALTER TABLE core.modules RENAME TO unavailable_modules")
	check(cold, frame, http.StatusServiceUnavailable)
	check(cold, public, http.StatusServiceUnavailable)
	exec("ALTER TABLE core.unavailable_modules RENAME TO modules")
	check(cold, "/m/missing/autosave", http.StatusNotFound)
	exec("ALTER TABLE core.module_packages RENAME TO unavailable_packages")
	check(cold, frame, http.StatusServiceUnavailable)
	check(cold, public, http.StatusServiceUnavailable)
	exec("ALTER TABLE core.unavailable_packages RENAME TO module_packages")
	exec("UPDATE core.modules SET pending_package_id = package_id, package_id = 'missing' WHERE id = 'matter-clock'")
	check(cold, frame, http.StatusServiceUnavailable)
	check(cold, public, http.StatusServiceUnavailable)
	exec("UPDATE core.modules SET package_id = pending_package_id, pending_package_id = '' WHERE id = 'matter-clock'")
	check(cold, frame, http.StatusNoContent)
	if _, err := e.svc.Disable(e.ctx, e.admin, "matter-clock"); err != nil {
		t.Fatal(err)
	}
	check(e.h.Routes(), frame, http.StatusNotFound)
}

func TestPGPublicManifestFailureConsumesRateSlot(t *testing.T) {
	e := newEnv(t)
	res := e.do("POST", "/api/v1/modules", e.build(nil), e.as("admin")...)
	if res.code != http.StatusAccepted {
		t.Fatalf("install: %d %s", res.code, res.body)
	}
	e.approveAll("matter-clock")
	if _, err := e.app.Settings.Set(e.ctx, "modules.public_page_rate_per_minute", "1", e.admin); err != nil {
		t.Fatal(err)
	}
	if _, err := e.app.Pool.ExecContext(e.ctx, `UPDATE core.modules SET package_id = 'missing' WHERE id = 'matter-clock'`); err != nil {
		t.Fatal(err)
	}
	routes := modules.NewHandler(e.service(t, nil), nil).Routes()
	request := func(addr, method, stage string, want int) {
		t.Helper()
		r := httptest.NewRequest(method, "/p/matter-clock/autosave", nil)
		r.RemoteAddr = addr
		r.Header.Set("Origin", "null")
		r.Header.Set("X-Togavsu-Autosave-"+stage, "draft")
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Access-Control-Allow-Origin") != "null" ||
			(want == http.StatusTooManyRequests && w.Header().Get("Retry-After") == "") {
			t.Fatalf("%s from %s: got %d, want %d, headers %v", stage, addr, w.Code, want, w.Header())
		}
	}
	request("192.0.2.1:1234", http.MethodGet, "Prepare", http.StatusServiceUnavailable)
	request("192.0.2.1:5678", http.MethodPost, "Draft", http.StatusTooManyRequests)
	request("192.0.2.1:1234", http.MethodGet, "Prepare", http.StatusTooManyRequests)
	request("192.0.2.2:1234", http.MethodGet, "Check", http.StatusServiceUnavailable)
}
