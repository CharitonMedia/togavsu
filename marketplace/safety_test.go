package marketplace

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	shared "github.com/CharitonMedia/togavsu/internal/marketplace"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

func snapshot(e *env) State {
	var raw []byte
	e.m.read(func(st *State) { raw, _ = json.Marshal(st) })
	var out State
	if err := json.Unmarshal(raw, &out); err != nil {
		e.t.Fatal(err)
	}
	return out
}
func configure(t *testing.T, e *env, edit func(*Config)) {
	t.Helper()
	cfg := e.m.config()
	edit(&cfg)
	if err := e.m.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}
}
func clearMail(t *testing.T, e *env) {
	t.Helper()
	if err := e.m.commit(func(st *State) error { st.Outbox = nil; return nil }); err != nil {
		t.Fatal(err)
	}
}
func emailToken(t *testing.T, e *env, email string) string {
	t.Helper()
	messages := snapshot(e).Outbox
	for i := len(messages) - 1; i >= 0; i-- {
		msg := messages[i]
		if msg.To == email && strings.Contains(msg.Body, "token=") {
			parts := strings.Split(msg.Body, "token=")
			return strings.TrimSpace(parts[len(parts)-1])
		}
	}
	t.Fatal("verification email missing")
	return ""
}
func expectCode(t *testing.T, r resp, status int, code string) {
	t.Helper()
	if r.code != status || code != "" && !strings.Contains(string(r.body), `"code":"`+code+`"`) {
		t.Fatalf("response %d %s; want %d %s", r.code, r.body, status, code)
	}
}
func scannerFake(t *testing.T, e *env, reply string) {
	t.Helper()
	var result map[string]any
	if err := json.Unmarshal([]byte(reply), &result); err != nil {
		t.Fatal(err)
	}
	if result["engine"] == nil {
		result["engine"] = map[string]any{"clamav_db": "27800/Dec 6 2026"}
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	reply = string(raw)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/v1/database" {
			if r.Header.Get("Authorization") != "Bearer synthetic-scanner-token-0123456789abcdef" {
				t.Error("database auth")
			}
			writeJSON(w, 200, result["engine"])
			return
		}
		if r.Method != "POST" || r.URL.Path != "/v1/scan" || r.Header.Get("Authorization") != "Bearer synthetic-scanner-token-0123456789abcdef" {
			t.Error("scanner contract headers")
		}
		var in struct {
			PackageBase64 string `json:"package_base64"`
			Image         string `json:"image"`
			Digest        string `json:"digest"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		body, err := base64.StdEncoding.DecodeString(in.PackageBase64)
		if err != nil || len(body) == 0 || in.Image != "example.test/module" || in.Digest != "sha256:"+strings.Repeat("a", 64) {
			t.Error("scanner contract body")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	configure(t, e, func(c *Config) { c.ScannerURL = srv.URL; c.OperatorEmail = "operator@example.test" })
}

const cleanScan = `{"verdict":"clean","image":{"available":true,"digest_matches":true,"exposed_ports":["8080/tcp"]}}`

func scanOne(t *testing.T, e *env) {
	t.Helper()
	if err := e.m.ScanTick(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestEmailVerificationExpiryResendAndProfile(t *testing.T) {
	e := newEnv(t)
	configure(t, e, func(c *Config) { c.PublicURL = "https://market.example.test"; c.EmailTokenHours = 1 })
	expectCode(t, e.do("POST", "/v1/authors", "", map[string]string{"name": "Verify", "email": "verify@example.test", "password": "synthetic author password"}), 201, "")
	token := emailToken(t, e, "verify@example.test")
	a := snapshot(e).Authors[0]
	if a.EmailTokenHash != hashToken(token) || a.EmailVerified || a.EmailTokenHash == token {
		t.Fatal("verification token storage")
	}
	if !strings.Contains(snapshot(e).Outbox[0].Body, "https://market.example.test/verify-email?token=") {
		t.Fatal("public link")
	}
	var login struct{ Token string }
	e.do("POST", "/v1/sessions", "", map[string]string{"email": a.Email, "password": "synthetic author password"}).json(t, &login)
	e.now = e.now.Add(time.Hour)
	expectCode(t, e.do("GET", "/verify-email?token="+token, "", nil), 400, "validation")
	expectCode(t, e.do("POST", "/v1/authors/me/verify-email", login.Token, nil), 202, "")
	fresh := emailToken(t, e, a.Email)
	if fresh == token {
		t.Fatal("resend reused token")
	}
	expectCode(t, e.do("GET", "/verify-email?token="+token, "", nil), 400, "validation")
	expectCode(t, e.do("GET", "/verify-email?token="+fresh, "", nil), 200, "")
	expectCode(t, e.do("GET", "/verify-email?token="+fresh, "", nil), 400, "validation")
	var profile AuthorView
	e.do("GET", "/v1/authors/me", login.Token, nil).json(t, &profile)
	if !profile.EmailVerified || profile.Email != a.Email || profile.FeePaid || profile.Banned {
		t.Fatalf("profile %+v", profile)
	}
	before := len(snapshot(e).Outbox)
	expectCode(t, e.do("POST", "/v1/authors/me/verify-email", login.Token, nil), 202, "")
	if len(snapshot(e).Outbox) != before {
		t.Fatal("verified account got another token")
	}
}

func TestPublishAuthorGatesAndPendingVisibility(t *testing.T) {
	e := newEnv(t)
	a := e.author("Gates", "gates@example.test")
	configure(t, e, func(c *Config) {
		c.SMTPHost = "smtp.example.test"
		c.MailFrom = "market@example.test"
		c.OperatorEmail = "operator@example.test"
	})
	e.autoScan = false
	current, _ := e.m.Author(a.token)
	if err := e.m.commit(func(st *State) error { findAuthor(st, current.ID).EmailVerified = false; return nil }); err != nil {
		t.Fatal(err)
	}
	expectCode(t, e.publish(a, pkg(t, "gated", "1.0.0"), nil), 403, "email_unverified")
	if err := e.m.ResendVerification(current); err != nil {
		t.Fatal(err)
	}
	if err := e.m.VerifyEmail(emailToken(t, e, current.Email)); err != nil {
		t.Fatal(err)
	}
	configure(t, e, func(c *Config) { c.FeeMode = "dummy" })
	expectCode(t, e.publish(a, pkg(t, "gated", "1.0.0"), nil), 403, "fee_unpaid")
	address, err := e.m.Fee(context.Background(), current)
	if err != nil {
		t.Fatal(err)
	}
	id := strings.TrimPrefix(address, "/fee/")
	if err = e.m.PayDummy(id, "4242424242424242"); err != nil {
		t.Fatal(err)
	}
	r := e.publish(a, pkg(t, "gated", "1.0.0"), nil)
	expectCode(t, r, 202, "")
	if !strings.Contains(string(r.body), `"version":"1.0.0"`) || !strings.Contains(string(r.body), `"scan_status":"pending"`) {
		t.Fatal(string(r.body))
	}
	expectCode(t, e.do("GET", "/v1/listings/gated", "", nil), 404, "not_found")
	expectCode(t, e.do("GET", "/listings/gated", "", nil), 404, "")
	expectCode(t, e.do("GET", "/v1/listings/gated/versions/1.0.0/package", "", nil), 404, "not_found")
	if len(e.m.Search("")) != 0 {
		t.Fatal("pending version appeared in search")
	}
	status := e.do("GET", "/v1/authors/me/listings/gated/versions/1.0.0", a.token, nil)
	expectCode(t, status, 200, "")
	if !strings.Contains(string(status.body), "pending") {
		t.Fatal(string(status.body))
	}
	scanOne(t, e)
	if len(e.m.Search("")) != 1 {
		t.Fatal("passed version missing")
	}
	expectCode(t, e.publish(a, pkg(t, "gated", "2.0.0"), nil), 202, "")
	l, err := e.m.Listing("gated")
	if err != nil || l.Version != "1.0.0" || len(l.VersionHistory) != 1 {
		t.Fatalf("pending upgrade leaks %+v %v", l, err)
	}
	if err = e.m.commit(func(st *State) error { findAuthor(st, current.ID).Banned = true; return nil }); err != nil {
		t.Fatal(err)
	}
	expectCode(t, e.publish(a, pkg(t, "banned", "1.0.0"), nil), 403, "author_banned")
}

func TestDummyFeeCheckout(t *testing.T) {
	e := newEnv(t)
	a := e.author("Fee", "fee@example.test")
	configure(t, e, func(c *Config) { c.FeeMode = "dummy" })
	var response struct {
		CheckoutURL string `json:"checkout_url"`
	}
	r := e.do("POST", "/v1/authors/me/fee", a.token, nil)
	expectCode(t, r, 200, "")
	r.json(t, &response)
	page := e.do("GET", response.CheckoutURL, "", nil)
	expectCode(t, page, 200, "")
	if !strings.Contains(string(page.body), "test card") {
		t.Fatal(string(page.body))
	}
	id := strings.TrimPrefix(response.CheckoutURL, "/fee/")
	post := func(card, csrf string) resp {
		form := url.Values{"card": {card}, "csrf": {csrf}}
		req := httptest.NewRequest("POST", response.CheckoutURL, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		server, _ := NewServer(e.m, e.m.config(), opToken, e.clock)
		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, req)
		return resp{code: w.Code, body: w.Body.Bytes()}
	}
	expectCode(t, post("4242424242424242", "forged"), 403, "forbidden")
	expectCode(t, post("4000000000000002", id), 400, "validation")
	if snapshot(e).Authors[0].FeePaid {
		t.Fatal("declined card marked paid")
	}
	expectCode(t, post("4242424242424242", id), 303, "")
	expectCode(t, post("4242424242424242", id), 303, "")
	if !snapshot(e).Authors[0].FeePaid {
		t.Fatal("dummy payment not recorded")
	}
	expectCode(t, e.do("POST", "/v1/authors/me/fee", a.token, nil), 409, "conflict")
}

func stripeSignature(secret string, body []byte, now time.Time) string {
	stamp := fmt.Sprint(now.Unix())
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(stamp + "."))
	mac.Write(body)
	return "t=" + stamp + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}
func TestStripeFeeAndSignedWebhook(t *testing.T) {
	e := newEnv(t)
	a := e.author("Stripe", "stripe-author@example.test")
	var checkoutID string
	stripe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/checkout/sessions" || r.Header.Get("Authorization") != "Bearer synthetic-stripe-secret" {
			t.Error("Stripe request")
		}
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		checkoutID = r.Form.Get("metadata[checkout_id]")
		expected := map[string]string{"mode": "payment", "client_reference_id": snapshot(e).Authors[0].ID, "line_items[0][price_data][currency]": "usd", "line_items[0][price_data][unit_amount]": "2000", "line_items[0][price_data][product_data][name]": "Togavsu marketplace author registration", "line_items[0][quantity]": "1", "success_url": "https://market.example.test/fee/" + checkoutID, "cancel_url": "https://market.example.test/fee/" + checkoutID}
		for k, v := range expected {
			if r.Form.Get(k) != v {
				t.Errorf("Stripe form %s=%q want %q", k, r.Form.Get(k), v)
			}
		}
		if r.Header.Get("Idempotency-Key") != checkoutID || r.Form.Get("line_items[0][price_data][recurring][interval]") != "" {
			t.Error("checkout must be one-time and idempotent")
		}
		writeJSON(w, 200, map[string]string{"id": "cs_synthetic", "url": "https://checkout.example.test/synthetic"})
	}))
	t.Cleanup(stripe.Close)
	secretFile := filepath.Join(e.dir, "stripe-secret")
	webhookFile := filepath.Join(e.dir, "webhook-secret")
	if err := os.WriteFile(secretFile, []byte("synthetic-stripe-secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(webhookFile, []byte("synthetic-webhook-secret"), 0600); err != nil {
		t.Fatal(err)
	}
	configure(t, e, func(c *Config) {
		c.FeeMode = "stripe"
		c.StripeURL = stripe.URL
		c.StripeSecretFile = secretFile
		c.StripeWebhookSecretFile = webhookFile
		c.PublicURL = "https://market.example.test"
	})
	r := e.do("POST", "/v1/authors/me/fee", a.token, nil)
	expectCode(t, r, 200, "")
	if !strings.Contains(string(r.body), "https://checkout.example.test/synthetic") {
		t.Fatal(string(r.body))
	}
	event := func(session, author, checkout, payment string) []byte {
		b, _ := json.Marshal(map[string]any{"id": "evt_synthetic", "type": "checkout.session.completed", "data": map[string]any{"object": map[string]any{"id": session, "client_reference_id": author, "metadata": map[string]string{"checkout_id": checkout}, "payment_status": payment, "amount_total": 2000, "currency": "usd"}}})
		return b
	}
	authorID := snapshot(e).Authors[0].ID
	valid := event("cs_synthetic", authorID, checkoutID, "paid")
	post := func(body []byte, signature string) resp {
		req := httptest.NewRequest("POST", "/v1/stripe/webhook", strings.NewReader(string(body)))
		req.Header.Set("Stripe-Signature", signature)
		s, _ := NewServer(e.m, e.m.config(), opToken, e.clock)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		return resp{code: w.Code, body: w.Body.Bytes()}
	}
	expectCode(t, post(valid, "t=1,v1=bad"), 401, "unauthenticated")
	expectCode(t, post(valid, stripeSignature("synthetic-webhook-secret", valid, e.now.Add(-time.Hour))), 401, "unauthenticated")
	for i, body := range [][]byte{event("wrong", authorID, checkoutID, "paid"), event("cs_synthetic", "wrong", checkoutID, "paid"), event("cs_synthetic", authorID, "wrong", "paid")} {
		body = []byte(strings.Replace(string(body), "evt_synthetic", fmt.Sprintf("evt_ignored_%d", i), 1))
		expectCode(t, post(body, stripeSignature("synthetic-webhook-secret", body, e.now)), 200, "")
		if snapshot(e).Authors[0].FeePaid {
			t.Fatal("mismatched event paid author")
		}
	}
	unpaid := event("cs_synthetic", authorID, checkoutID, "unpaid")
	unpaid = []byte(strings.Replace(string(unpaid), "evt_synthetic", "evt_pending", 1))
	expectCode(t, post(unpaid, stripeSignature("synthetic-webhook-secret", unpaid, e.now)), 200, "")
	if snapshot(e).Authors[0].FeePaid {
		t.Fatal("unpaid event paid author")
	}
	expectCode(t, post(valid, stripeSignature("synthetic-webhook-secret", valid, e.now)), 200, "")
	expectCode(t, post(valid, stripeSignature("synthetic-webhook-secret", valid, e.now)), 200, "")
	st := snapshot(e)
	if !st.Authors[0].FeePaid || len(st.StripeEvents) != 2 || !st.Checkouts[0].Completed {
		t.Fatal("payment and event persistence")
	}
	expectCode(t, e.do("POST", "/v1/authors/me/fee", a.token, nil), 409, "conflict")
	raw, err := os.ReadFile(filepath.Join(e.dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"synthetic-stripe-secret", "synthetic-webhook-secret"} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("operator Stripe secret persisted in successful checkout state")
		}
		if strings.Contains(string(e.do("GET", "/v1/authors/me", a.token, nil).body), secret) {
			t.Fatal("operator Stripe secret exposed in author response")
		}
	}
}

func TestDomainVerificationUsesInjectedResolver(t *testing.T) {
	e := newEnv(t)
	a := e.author("Domain", "domain@example.test")
	r := e.do("POST", "/v1/authors/me/domain", a.token, map[string]string{"domain": "example.test"})
	expectCode(t, r, 200, "")
	var challenge DomainChallenge
	r.json(t, &challenge)
	calls := 0
	e.m.SetTXTResolver(func(_ context.Context, name string) ([]string, error) {
		calls++
		if name != "_togavsu-verify.example.test" {
			t.Error(name)
		}
		return []string{"wrong"}, nil
	})
	expectCode(t, e.do("POST", "/v1/authors/me/domain/verify", a.token, nil), 400, "validation")
	e.m.SetTXTResolver(func(_ context.Context, name string) ([]string, error) {
		calls++
		return []string{challenge.TXTValue}, nil
	})
	expectCode(t, e.do("POST", "/v1/authors/me/domain/verify", a.token, nil), 200, "")
	if calls != 2 {
		t.Fatal(calls)
	}
	e.publish(a, pkg(t, "domain-mod", "1.0.0"), nil)
	page := e.do("GET", "/listings/domain-mod", "", nil)
	if !strings.Contains(string(page.body), "Domain verified: example.test") {
		t.Fatal(string(page.body))
	}
	expectCode(t, e.do("POST", "/v1/authors/me/domain", a.token, map[string]string{"domain": "127.0.0.1"}), 400, "validation")
	expectCode(t, e.do("POST", "/v1/authors/me/domain", a.token, map[string]string{"domain": "new.example.test"}), 200, "")
	if snapshot(e).Authors[0].DomainVerified {
		t.Fatal("changed domain kept verified status")
	}
}

func TestLoginLockoutAndReset(t *testing.T) {
	e := newEnv(t)
	a := e.author("Lock", "lock@example.test")
	_ = a
	configure(t, e, func(c *Config) { c.LoginMaxFailures = 2; c.LoginLockoutMinutes = 1 })
	login := func(email, password string) resp {
		return e.do("POST", "/v1/sessions", "", map[string]string{"email": email, "password": password})
	}
	expectCode(t, login("lock@example.test", "wrong"), 401, "unauthenticated")
	expectCode(t, login("lock@example.test", "synthetic author password"), 201, "")
	if snapshot(e).Authors[0].LoginFailures != 0 {
		t.Fatal("success did not reset failures")
	}
	expectCode(t, login("lock@example.test", "wrong"), 401, "unauthenticated")
	expectCode(t, login("lock@example.test", "wrong"), 401, "unauthenticated")
	locked := login("lock@example.test", "synthetic author password")
	unknown := login("absent@example.test", "wrong")
	if locked.code != 401 || !reflect.DeepEqual(locked.body, unknown.body) {
		t.Fatal("lockout enumerates accounts")
	}
	e.now = e.now.Add(time.Minute)
	expectCode(t, login("lock@example.test", "synthetic author password"), 201, "")
	st := snapshot(e)
	if st.Authors[0].LoginFailures != 0 || !st.Authors[0].LockedUntil.IsZero() {
		t.Fatal("lockout did not reset")
	}
}

func TestIPRateLimitAndTrustedProxyLastEntry(t *testing.T) {
	e := newEnv(t)
	cfg := e.m.config()
	cfg.IPRequestsPerMinute = 1
	cfg.ReportRequestsPerMinute = 1
	cfg.TrustedProxies = []string{"10.0.0.0/8"}
	s, err := NewServer(e.m, cfg, opToken, func() time.Time { return e.now })
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	request := func(remote, xff, path string) resp {
		r := httptest.NewRequest("POST", path, strings.NewReader(`{}`))
		r.RemoteAddr = remote
		r.Header.Set("X-Forwarded-For", xff)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return resp{code: w.Code, body: w.Body.Bytes()}
	}
	if r := request("192.0.2.1:1234", "198.51.100.1", "/v1/sessions"); r.code == 429 {
		t.Fatal("first request limited")
	}
	expectCode(t, request("192.0.2.1:1234", "198.51.100.2", "/v1/authors"), 429, "rate_limited")
	if r := request("10.0.0.1:1234", "forged, 203.0.113.1", "/v1/sessions"); r.code == 429 {
		t.Fatal("trusted proxy ignored")
	}
	expectCode(t, request("10.0.0.2:1234", "different, 203.0.113.1", "/operator/login"), 429, "rate_limited")
	if r := request("10.0.0.1:1234", "forged, 203.0.113.2", "/v1/reports"); r.code == 429 {
		t.Fatal("last XFF entry not used")
	}
	expectCode(t, request("10.0.0.2:1234", "anything, 203.0.113.2", "/listings/a/report"), 429, "rate_limited")
	e.now = e.now.Add(time.Minute)
	if r := request("192.0.2.1:1234", "", "/v1/sessions"); r.code == 429 {
		t.Fatal("rate window not reset")
	}
}

func TestUploadInstallChecksAndNetworkRequired(t *testing.T) {
	e := newEnv(t)
	a := e.author("Checks", "checks@example.test")
	e.autoScan = false
	source := pkg(t, "checks", "1.0.0")
	manifest, err := shared.ReadManifest(source)
	if err != nil {
		t.Fatal(err)
	}
	var man map[string]any
	json.Unmarshal(manifest.Raw, &man)
	delete(man, "network")
	raw := fixtureManifest(man)
	noNetwork, err := modulekit.Archive(map[string][]byte{shared.ManifestName: raw})
	if err != nil {
		t.Fatal(err)
	}
	r := e.publish(a, noNetwork, nil)
	expectCode(t, r, 400, "validation")
	if !strings.Contains(string(r.body), `"field":"network"`) || !strings.Contains(string(r.body), "list the internet addresses the module connects to in network:") {
		t.Fatal(string(r.body))
	}
	bad, err := modulekit.Archive(map[string][]byte{shared.ManifestName: raw, "files.go": []byte("package unexpected")})
	if err != nil {
		t.Fatal(err)
	}
	r = e.publish(a, bad, nil)
	expectCode(t, r, 400, "validation")
	if !strings.Contains(string(r.body), "files.go") {
		t.Fatal(string(r.body))
	}
	if len(snapshot(e).ScanQueue) != 0 || len(snapshot(e).Listings) != 0 {
		t.Fatal("refused upload queued")
	}
	// The upload gate must use the same network validator as core installs.
	for _, tc := range []struct {
		name    string
		network []any
		status  int
	}{
		{"valid list", []any{map[string]any{"host": "api.example.test", "reason": "Sync invoices.", "port": 443}}, 202},
		{"invalid host", []any{map[string]any{"host": "127.0.0.1", "reason": "Reach a server."}}, 400},
		{"missing reason", []any{map[string]any{"host": "api.example.test"}}, 400},
		{"duplicate", []any{map[string]any{"host": "api.example.test", "reason": "Sync."}, map[string]any{"host": "api.example.test", "port": 443, "reason": "Sync again."}}, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			man["network"] = tc.network
			body, err := modulekit.Archive(map[string][]byte{shared.ManifestName: fixtureManifest(man)})
			if err != nil {
				t.Fatal(err)
			}
			result := e.publish(a, body, nil)
			expectCode(t, result, tc.status, "")
			if tc.status == 400 && (!strings.Contains(string(result.body), `"field":"network"`) || !strings.Contains(string(result.body), `"code":"validation"`)) {
				t.Fatalf("network validation: %s", result.body)
			}
			if tc.status == 202 {
				p, _, err := modulekit.CheckPackage(body)
				if err != nil || len(modulekit.Network(p.Manifest)) != 1 {
					t.Fatalf("core network check: %+v %v", p, err)
				}
			}
		})
	}

}

func TestEachScanVerdict(t *testing.T) {
	cases := []struct {
		name, reply, status string
		operator, author    int
		ban                 bool
		flag                bool
	}{
		{"clean", cleanScan, "passed", 0, 0, false, false},
		{"malware", `{"verdict":"malware","malware":[{"where":"package","path":"bad","signature":"test"}]}`, "rejected", 1, 1, false, false},
		{"partial malware", `{"verdict":"error","malware":[{"where":"image","path":"payload","signature":"test"}]}`, "rejected", 1, 1, false, false},
		{"critical", `{"verdict":"clean","vulnerabilities":[{"id":"CVE-test","severity":"CRITICAL","package":"x"}],"image":{"available":true,"digest_matches":true}}`, "rejected", 0, 1, false, false},
		{"high", `{"verdict":"clean","vulnerabilities":[{"id":"CVE-high","severity":"HIGH","package":"x"}],"image":{"available":true,"digest_matches":true}}`, "flagged", 1, 1, false, true},
		{"port", `{"verdict":"clean","image":{"available":true,"digest_matches":true,"exposed_ports":["9090/tcp"]}}`, "rejected", 0, 1, false, false},
		{"unavailable", `{"verdict":"clean","image":{"available":false,"digest_matches":true}}`, "rejected", 0, 1, false, false},
		{"digest", `{"verdict":"clean","image":{"available":true,"digest_matches":false}}`, "rejected", 0, 1, false, false},
		{"secret", `{"verdict":"clean","secrets":[{"where":"image","path":"config","rule":"test"}],"image":{"available":true,"digest_matches":true}}`, "rejected", 0, 1, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			a := e.author("Scan", "scan@example.test")
			e.autoScan = false
			clearMail(t, e)
			scannerFake(t, e, tc.reply)
			expectCode(t, e.publish(a, pkg(t, "scan-mod", "1.0.0"), nil), 202, "")
			scanOne(t, e)
			st := snapshot(e)
			v := st.Listings[0].Versions[0]
			if v.ScanStatus != tc.status || st.Authors[0].Banned != tc.ban || v.Flagged != tc.flag || len(st.ScanQueue) != expectedScanJobs(st.Listings[0]) {
				t.Fatalf("verdict state %+v %+v", v, st.Authors[0])
			}
			operator, author := 0, 0
			for _, msg := range st.Outbox {
				switch msg.To {
				case "operator@example.test":
					operator++
				case "scan@example.test":
					author++
				}
			}
			if operator != tc.operator || author != tc.author {
				t.Fatalf("mail operator=%d author=%d", operator, author)
			}
			if tc.flag {
				if len(st.Alerts) != 1 || st.Alerts[0].Kind != shared.KindFlag || len(e.m.Search("")) != 1 {
					t.Fatal("flag did not list and alert")
				}
			}
			if tc.status == "rejected" {
				if _, err := e.m.Package("scan-mod", "1.0.0"); err == nil {
					t.Fatal("rejected package served")
				}
				if len(e.m.Search("")) != 0 {
					t.Fatal("rejected version listed in search")
				}
				expectCode(t, e.do("GET", "/v1/listings/scan-mod", "", nil), 404, "not_found")
				expectCode(t, e.do("GET", "/listings/scan-mod", "", nil), 404, "")
			}
		})
	}
}

func TestScannerErrorRetriesDurablyAndEmailsOnce(t *testing.T) {
	e := newEnv(t)
	a := e.author("Retry", "retry@example.test")
	e.autoScan = false
	clearMail(t, e)
	scannerFake(t, e, `{"verdict":"error","error":"synthetic failure"}`)
	expectCode(t, e.publish(a, pkg(t, "retry-mod", "1.0.0"), nil), 202, "")
	for i := 0; i < 4; i++ {
		if next := snapshot(e).ScanQueue[0].NextAttempt; next.After(e.now) {
			e.now = next
		}
		if err := e.m.ScanTick(context.Background()); err == nil {
			t.Fatal("scanner error not returned")
		}
	}
	st := snapshot(e)
	if len(st.Outbox) != 1 || st.Outbox[0].To != "operator@example.test" || st.Listings[0].Versions[0].ScanErrors != 4 || st.Listings[0].Versions[0].ScanStatus != "pending" || len(st.ScanQueue) != 1 {
		t.Fatal("retry state", st)
	}
	e.open()
	e.autoScan = false
	scannerFake(t, e, cleanScan)
	e.now = snapshot(e).ScanQueue[0].NextAttempt
	scanOne(t, e)
	st = snapshot(e)
	if st.Listings[0].Versions[0].ScanStatus != "passed" || st.Listings[0].Versions[0].ScanErrors != 0 || len(st.Outbox) != 1 {
		t.Fatal("restart lost retry work")
	}
}

func TestRescanMalwareBansRevokesAndPullsAll(t *testing.T) {
	e := newEnv(t)
	a := e.author("Banned", "banned@example.test")
	expectCode(t, e.publish(a, pkg(t, "infected", "1.0.0"), nil), 202, "")
	expectCode(t, e.publish(a, pkg(t, "other", "1.0.0"), nil), 202, "")
	clearMail(t, e)
	scannerFake(t, e, `{"verdict":"malware","malware":[{"where":"image","path":"payload","signature":"test"}]}`)
	e.now = e.now.Add(25 * time.Hour)
	if err := e.m.RescanTick(); err != nil {
		t.Fatal(err)
	}
	scanOne(t, e)
	pending := snapshot(e)
	if !pending.Listings[0].Pulled || pending.Listings[1].Pulled || pending.Authors[0].Banned || pending.Keys[0].Revoked || len(pending.Tokens) == 0 || len(pending.Alerts) != 1 || len(pending.Outbox) != 2 {
		t.Fatal("hit must quarantine only the infected listing", pending)
	}
	if len(e.m.Search("")) != 1 {
		t.Fatal("quarantine search")
	}
	// The other queued periodic scan cannot settle the infected version's verification.
	scannerFake(t, e, cleanScan)
	scanOne(t, e)
	if !snapshot(e).Listings[0].MalwarePending {
		t.Fatal("other scan skipped verification")
	}
	scannerFake(t, e, withDatabase(t, strings.ReplaceAll(malwareScan, "Test.Malware", "test"), "27801/Dec 7 2026"))
	scanOne(t, e)
	st := snapshot(e)
	if !st.Authors[0].Banned || st.Authors[0].BanReason == "" || st.Authors[0].BannedAt.IsZero() || len(st.Tokens) != 0 {
		t.Fatal("ban incomplete")
	}
	if len(e.m.SigningKeys()) != 0 {
		t.Fatal("revoked keys published")
	}
	for _, l := range st.Listings {
		if !l.Pulled {
			t.Fatal("author listing not pulled")
		}
	}
	kinds := map[string]string{}
	for _, alert := range st.Alerts {
		kinds[alert.ModuleID] = alert.Kind
	}
	if kinds["infected"] != shared.KindMalware || kinds["other"] != shared.KindPull {
		t.Fatal(kinds)
	}
	expectCode(t, e.do("POST", "/v1/sessions", "", map[string]string{"email": "banned@example.test", "password": "synthetic author password"}), 403, "author_banned")
	expectCode(t, e.do("POST", "/v1/authors", "", map[string]string{"name": "Banned again", "email": "banned@example.test", "password": "synthetic author password"}), 403, "author_banned")
	expectCode(t, e.do("POST", "/v1/operator/authors/"+st.Authors[0].ID+"/unban", opToken, nil), 200, "")
	if len(e.m.SigningKeys()) != 0 || !snapshot(e).Keys[0].Revoked {
		t.Fatal("unban restored revoked keys")
	}
	for _, l := range snapshot(e).Listings {
		if !l.Pulled {
			t.Fatal("unban restored listing")
		}
	}
	expectCode(t, e.do("POST", "/v1/operator/listings/infected/restore", opToken, nil), 400, "validation")
	if !strings.Contains(string(e.do("POST", "/v1/operator/listings/infected/restore", opToken, nil).body), "verified malware") {
		t.Fatal("restore error lacks cause")
	}
	expectCode(t, e.do("POST", "/v1/operator/listings/other/restore", opToken, nil), 400, "validation")
	for _, l := range snapshot(e).Listings {
		if !l.Pulled || !l.VerifiedMalwarePull {
			t.Fatal("verified ban pull was restored or unmarked", l)
		}
	}
	expectCode(t, e.do("POST", "/v1/sessions", "", map[string]string{"email": "banned@example.test", "password": "synthetic author password"}), 201, "")
}

func TestRescanCriticalFlagsExistingVersion(t *testing.T) {
	e := newEnv(t)
	a := e.author("Rescan", "rescan@example.test")
	expectCode(t, e.publish(a, pkg(t, "rescan-mod", "1.0.0"), nil), 202, "")
	clearMail(t, e)
	scannerFake(t, e, `{"verdict":"clean","vulnerabilities":[{"id":"CVE-new","severity":"CRITICAL"}],"image":{"available":true,"digest_matches":true}}`)
	e.now = e.now.Add(25 * time.Hour)
	if err := e.m.RescanTick(); err != nil {
		t.Fatal(err)
	}
	scanOne(t, e)
	st := snapshot(e)
	if st.Listings[0].Versions[0].ScanStatus != "flagged" || st.Listings[0].Pulled || len(st.Alerts) != 1 || len(st.Outbox) != 2 {
		t.Fatalf("rescan should flag %+v", st)
	}
}

func TestReportsHideRescanThresholdRestoreAndLimits(t *testing.T) {
	for _, threshold := range []int{1, 3} {
		t.Run(fmt.Sprint(threshold), func(t *testing.T) {
			e := newEnv(t)
			a := e.author("Report", "report@example.test")
			e.publish(a, pkg(t, "reported", "1.0.0"), nil)
			clearMail(t, e)
			scannerFake(t, e, cleanScan)
			configure(t, e, func(c *Config) { c.ReportThreshold = threshold; c.ReportsPerIPPerDay = 2 })
			r := e.do("POST", "/v1/reports", "", map[string]string{"module_id": "reported", "reason": "Suspicious behavior", "contact_email": "contact@example.test", "source": "firm"})
			expectCode(t, r, 202, "")
			if len(e.m.Search("")) != 0 {
				t.Fatal("reported listing searchable")
			}
			refusal := e.do("GET", "/v1/listings/reported/versions/1.0.0/package", "", nil)
			expectCode(t, refusal, 410, "under_review")
			var problem struct {
				Detail string `json:"detail"`
			}
			if err := json.Unmarshal(refusal.body, &problem); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(strings.ToLower(problem.Detail), "review") || !strings.Contains(problem.Detail, "automatic rescan") {
				t.Fatalf("report hold detail: %q", problem.Detail)
			}
			page := e.do("GET", "/listings/reported", "", nil)
			if !strings.Contains(string(page.body), "Hidden while an automatic rescan runs after a report") || strings.Contains(strings.ToLower(string(page.body)), "under review") {
				t.Fatal(string(page.body))
			}
			if len(snapshot(e).Alerts) != 0 || len(snapshot(e).Outbox) != 1 || !strings.Contains(snapshot(e).Outbox[0].Body, "Suspicious behavior") {
				t.Fatal("report should email operator without firm alert")
			}
			expectCode(t, e.do("POST", "/v1/reports", "", map[string]string{"module_id": "reported", "reason": "Duplicate"}), 429, "rate_limited")
			scanOne(t, e)
			st := snapshot(e)
			if st.Listings[0].Hidden || len(st.Outbox) != 2 || !st.Reports[0].Closed {
				t.Fatal("report resolution", st)
			}
			if !strings.Contains(st.Outbox[1].Body, "rescan clean; listing restored") {
				t.Fatal(st.Outbox)
			}
			expectCode(t, e.do("POST", "/v1/operator/listings/reported/restore", "", nil), 401, "unauthenticated")
			expectCode(t, e.do("POST", "/v1/operator/listings/reported/restore", opToken, nil), 400, "validation")
			if snapshot(e).Listings[0].Hidden {
				t.Fatal("clearing rescan did not unhide")
			}
			// Daily report limit still counts closed reports.
			e.publish(a, pkg(t, "reported-two", "1.0.0"), nil)
			e.publish(a, pkg(t, "reported-three", "1.0.0"), nil)
			if err := e.m.Report("198.51.100.1", Report{ModuleID: "reported", Reason: "one"}); err != nil {
				t.Fatal(err)
			}
			if err := e.m.Report("198.51.100.1", Report{ModuleID: "reported-two", Reason: "two"}); err != nil {
				t.Fatal(err)
			}
			if err := e.m.Report("198.51.100.1", Report{ModuleID: "reported-three", Reason: "three"}); !errors.Is(err, ErrRateLimited) {
				t.Fatal("daily report limit", err)
			}
		})
	}
}

func TestOutboxRetryAndOldStateMigration(t *testing.T) {
	e := newEnv(t)
	a := e.author("Outbox", "outbox@example.test")
	calls := 0
	e.m.SetMailSender(func(_ context.Context, msg Message) error {
		calls++
		if calls == 1 {
			return errors.New("synthetic SMTP failure")
		}
		return nil
	})
	if err := e.m.MailTick(context.Background()); err == nil {
		t.Fatal("send failure missing")
	}
	st := snapshot(e)
	if len(st.Outbox) != 1 || st.Outbox[0].Attempts != 1 || st.Outbox[0].LastError == "" {
		t.Fatal("mail lost after failure")
	}
	e.now = e.now.Add(time.Minute)
	e.open()
	e.m.SetMailSender(func(_ context.Context, msg Message) error { calls++; return nil })
	if err := e.m.MailTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(snapshot(e).Outbox) != 0 || calls != 2 {
		t.Fatal("outbox did not retry after restart")
	}
	// Write a genuine old document without any of the new fields.
	raw := pkg(t, "legacy", "1.0.0")
	digest := shared.Digest(raw)
	if err := e.m.store.putPackage(digest, raw); err != nil {
		t.Fatal(err)
	}
	doc := map[string]any{"authors": []map[string]any{{"id": "old-author", "name": "Old author", "email": "old@example.test"}}, "keys": []any{}, "tokens": []any{}, "alerts": []any{}, "listings": []map[string]any{{"id": "legacy", "author_id": "old-author", "versions": []map[string]any{{"version": "1.0.0", "name": "Legacy", "digest": digest, "released_at": e.now, "manifest": map[string]any{}}}}}}
	body, _ := json.Marshal(doc)
	if err := os.WriteFile(filepath.Join(e.dir, "state.json"), body, 0600); err != nil {
		t.Fatal(err)
	}
	e.open()
	if len(e.m.Search("")) != 1 {
		t.Fatal("old listing disappeared")
	}
	if _, err := e.m.Package("legacy", "1.0.0"); err != nil {
		t.Fatal(err)
	}
	if err := e.m.RescanTick(); err != nil {
		t.Fatal(err)
	}
	if len(snapshot(e).ScanQueue) != 1 {
		t.Fatal("old version not queued on first rescan")
	}
	if !snapshot(e).Authors[0].EmailVerified {
		t.Fatal("legacy author was not migrated as verified")
	}
	_ = a
}

func TestReportThresholdCountsDistinctIPsWithinWindow(t *testing.T) {
	e := newEnv(t)
	a := e.author("Threshold", "threshold@example.test")
	expectCode(t, e.publish(a, pkg(t, "threshold", "1.0.0"), nil), 202, "")
	clearMail(t, e)
	scannerFake(t, e, cleanScan)
	// An older reporter is outside the window and does not keep this listing hidden.
	if err := e.m.commit(func(st *State) error {
		st.Reports = append(st.Reports, Report{ID: "old", ModuleID: "threshold", IP: "192.0.2.99", Reason: "old", CreatedAt: e.now.AddDate(0, 0, -31), Closed: true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		if err := e.m.Report(fmt.Sprintf("192.0.2.%d", i), Report{ModuleID: "threshold", Reason: "check"}); err != nil {
			t.Fatal(err)
		}
	}
	scanOne(t, e)
	if snapshot(e).Listings[0].Hidden {
		t.Fatal("old reporter counted toward threshold")
	}
	// Repeating a closed reporter does not increase the distinct count.
	if err := e.m.Report("192.0.2.1", Report{ModuleID: "threshold", Reason: "check again"}); !errors.Is(err, ErrRateLimited) {
		t.Fatal(err)
	}
	if err := e.m.Report("192.0.2.3", Report{ModuleID: "threshold", Reason: "third distinct IP"}); err != nil {
		t.Fatal(err)
	}
	scanOne(t, e)
	if snapshot(e).Listings[0].Hidden {
		t.Fatal("reports after a clean rescan hid the listing again")
	}
}

func TestReportRescanMalwareAndRejectedHistory(t *testing.T) {
	t.Run("malware", func(t *testing.T) {
		e := newEnv(t)
		a := e.author("Report malware", "report-malware@example.test")
		expectCode(t, e.publish(a, pkg(t, "reported-malware", "1.0.0"), nil), 202, "")
		clearMail(t, e)
		scannerFake(t, e, `{"verdict":"malware","malware":[{"where":"image","path":"payload","signature":"test"}]}`)
		if err := e.m.Report("192.0.2.1", Report{ModuleID: "reported-malware", Reason: "harmful"}); err != nil {
			t.Fatal(err)
		}
		scanOne(t, e)
		st := snapshot(e)
		if !st.Listings[0].Pulled || st.Authors[0].Banned || len(st.Alerts) != 1 || !st.Listings[0].MalwarePending || len(st.Outbox) != 3 {
			t.Fatal("reported malware did not quarantine and mail")
		}
	})
	t.Run("historical rejection", func(t *testing.T) {
		e := newEnv(t)
		a := e.author("History", "history@example.test")
		expectCode(t, e.publish(a, pkg(t, "history", "2.0.0"), nil), 202, "")
		scannerFake(t, e, cleanScan)
		if err := e.m.commit(func(st *State) error {
			st.Listings[0].Versions = append(st.Listings[0].Versions, Version{Version: "1.0.0", ScanStatus: "rejected", LastScanned: e.now.Add(-time.Hour)})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := e.m.Report("192.0.2.1", Report{ModuleID: "history", Reason: "please check"}); err != nil {
			t.Fatal(err)
		}
		scanOne(t, e)
		if snapshot(e).Listings[0].Hidden {
			t.Fatal("an old rejected upload blocked restoration of a clean listed version")
		}
	})
}

func TestReportAndOperatorNewFormsRequireCSRF(t *testing.T) {
	e := newEnv(t)
	a := e.author("Forms", "forms@example.test")
	expectCode(t, e.publish(a, pkg(t, "forms", "1.0.0"), nil), 202, "")
	cfg := e.m.config()
	s, err := NewServer(e.m, cfg, opToken, e.clock)
	if err != nil {
		t.Fatal(err)
	}
	handler := s.Handler()
	form := func(path string, values url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, c := range cookies {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	page := httptest.NewRecorder()
	handler.ServeHTTP(page, httptest.NewRequest("GET", "/listings/forms", nil))
	var reportCSRF *http.Cookie
	for _, c := range page.Result().Cookies() {
		if c.Name == reportCookie {
			reportCSRF = c
		}
	}
	if reportCSRF == nil {
		t.Fatal("report CSRF cookie missing")
	}
	if w := form("/listings/forms/report", url.Values{"csrf": {"forged"}, "reason": {"test"}}, reportCSRF); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := form("/listings/forms/report", url.Values{"csrf": {reportCSRF.Value}, "reason": {"test"}}, reportCSRF); w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	login := form("/operator/login", url.Values{"token": {opToken}})
	var operatorCookie *http.Cookie
	for _, c := range login.Result().Cookies() {
		if c.Name == opCookie {
			operatorCookie = c
		}
	}
	if operatorCookie == nil {
		t.Fatal("operator cookie missing")
	}
	var csrf string
	s.mu.Lock()
	csrf = s.sessions[hashToken(operatorCookie.Value)].csrf
	s.mu.Unlock()
	if w := form("/operator/listings/forms/restore", url.Values{"csrf": {"forged"}}, operatorCookie); w.Code != 403 {
		t.Fatal("restore bypassed CSRF")
	}
	if !snapshot(e).Listings[0].Hidden {
		t.Fatal("forged restore changed state")
	}
	if w := form("/operator/listings/forms/restore", url.Values{"csrf": {csrf}}, operatorCookie); w.Code != 400 || !strings.Contains(w.Body.String(), "Only a clearing report rescan") {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := form("/operator/listings/forms/pull", url.Values{"csrf": {csrf}, "note": {"operator pull"}}, operatorCookie); w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := form("/operator/listings/forms/restore", url.Values{"csrf": {csrf}}, operatorCookie); w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	authorID := snapshot(e).Authors[0].ID
	if err := e.m.commit(func(st *State) error { findAuthor(st, authorID).Banned = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if w := form("/operator/authors/"+authorID+"/unban", url.Values{"csrf": {"forged"}}, operatorCookie); w.Code != 403 {
		t.Fatal("unban bypassed CSRF")
	}
	if !snapshot(e).Authors[0].Banned {
		t.Fatal("forged unban changed state")
	}
	if w := form("/operator/authors/"+authorID+"/unban", url.Values{"csrf": {csrf}}, operatorCookie); w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	if snapshot(e).Authors[0].Banned {
		t.Fatal("valid unban did not apply")
	}
	if len(snapshot(e).Outbox) == 0 {
		t.Fatal("queued mail was discarded")
	}
}

func TestScannerUnavailableAndMailFailureKeepWork(t *testing.T) {
	e := newEnv(t)
	a := e.author("Unavailable", "unavailable@example.test")
	e.autoScan = false
	expectCode(t, e.publish(a, pkg(t, "unavailable", "1.0.0"), nil), 202, "")
	clearMail(t, e)
	unavailable := httptest.NewServer(http.NotFoundHandler())
	unavailable.Close()
	configure(t, e, func(c *Config) { c.ScannerURL = unavailable.URL; c.OperatorEmail = "operator@example.test" })
	for i := 0; i < 4; i++ {
		if next := snapshot(e).ScanQueue[0].NextAttempt; next.After(e.now) {
			e.now = next
		}
		if err := e.m.ScanTick(context.Background()); err == nil {
			t.Fatal("scanner failure missing")
		}
	}
	if len(snapshot(e).Outbox) != 1 || len(snapshot(e).ScanQueue) != 1 {
		t.Fatal("scanner retries lost work or repeated warning")
	}
	sendErr := errors.New("synthetic SMTP failure")
	e.m.SetMailSender(func(context.Context, Message) error { return sendErr })
	if err := e.m.MailTick(context.Background()); !errors.Is(err, sendErr) {
		t.Fatalf("expected delivery failure, got %v", err)
	}
	mail := snapshot(e).Outbox
	if len(mail) != 1 || mail[0].Attempts != 1 || mail[0].LastError != sendErr.Error() {
		t.Fatal("failed mail delivery lost message or failure details")
	}
}
