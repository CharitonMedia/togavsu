package doctender

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
)

// fakeLaya stands in for the category model service. With no answer for a document it
// answers 503, as the service does with no model loaded, so the language model decides.
type fakeLaya struct {
	srv     *httptest.Server
	mu      sync.Mutex
	answers map[string]layaAnswer
	calls   []string
}

func newFakeLaya(t *testing.T) *fakeLaya {
	f := &fakeLaya{answers: map[string]layaAnswer{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/health" {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "model": "doc-categories-v4", "device": "cpu"})
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/categorize" {
			http.NotFound(w, r)
			return
		}
		var in struct{ Name, Text string }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if strings.TrimSpace(in.Text) == "" {
			http.Error(w, "no text", http.StatusUnprocessableEntity)
			return
		}
		f.mu.Lock()
		f.calls = append(f.calls, in.Name)
		var got *layaAnswer
		for key, a := range f.answers {
			if strings.Contains(in.Text, key) {
				a := a
				got = &a
			}
		}
		f.mu.Unlock()
		if got == nil {
			http.Error(w, "no model loaded", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(got)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeLaya) answer(key, category string, confidence float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers[key] = layaAnswer{Category: category, Confidence: confidence, Model: "doc-categories-v4", Device: "cpu"}
}

func (f *fakeLaya) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (e *env) categoryHow(fileID string) (string, string) {
	e.t.Helper()
	var key, how string
	if err := e.pool.QueryRowContext(e.ctx, `SELECT COALESCE(r.category, ''), r.category_how FROM doc_tender_results r
JOIN file_versions v ON v.id = r.file_version_id WHERE v.file_id = $1 ORDER BY r.created_at DESC LIMIT 1`, fileID).Scan(&key, &how); err != nil {
		e.t.Fatal(err)
	}
	return key, how
}

func TestCategoryHTTPClientUsesOnlyDirectInternalAddresses(t *testing.T) {
	client := categoryHTTPClient(nil, time.Second, false)
	transport, ok := client.Transport.(*http.Transport)
	if !ok || transport.Proxy != nil || transport.DialContext == nil {
		t.Fatal("the production decision client must use direct checked connections")
	}
	link := []netip.Prefix{netip.MustParsePrefix("172.19.0.2/24"), netip.MustParsePrefix("fd00::2/64")}
	for _, tc := range []struct {
		host   string
		ips    []string
		secure bool
		link   []netip.Prefix
		want   bool
	}{
		{"laya-decision", []string{"172.19.0.3", "fd00::3"}, false, link, true},
		{"laya-decision", []string{"172.19.0.3", "192.168.50.5"}, false, link, false},
		{"laya-decision", []string{"192.168.50.5"}, false, link, false},
		{"laya-decision", []string{"172.19.0.3"}, false, nil, false},
		{"laya-decision", []string{"172.19.0.1"}, false, link, false},
		{"laya-decision", []string{"172.19.0.3", "fd00::1"}, false, link, false},
		{"laya-decision", []string{"172.19.0.2"}, false, link, false},
		{"laya-decision", []string{"127.0.0.1"}, false, link, false},
		{"laya-decision", nil, false, link, false},
		{"laya-decision", []string{"192.168.50.5"}, true, nil, true},
		{"laya-decision", []string{"192.0.2.5"}, true, nil, false},
		{"localhost", []string{"127.0.0.1", "::1"}, false, nil, true},
		{"localhost", []string{"172.19.0.3"}, false, link, false},
		{"10.0.0.1", []string{"10.0.0.1"}, false, nil, false},
		{"10.0.0.1", []string{"10.0.0.1"}, true, nil, true},
		{"10.0.0.1", []string{"10.0.0.2"}, true, nil, false},
		{"192.0.2.5", []string{"192.0.2.5"}, true, nil, false},
	} {
		var ips []netip.Addr
		for _, raw := range tc.ips {
			ips = append(ips, netip.MustParseAddr(raw))
		}
		if got := internalCategoryIPs(tc.host, ips, tc.secure, tc.link); got != tc.want {
			t.Fatalf("host %s, HTTPS %t, addresses %v, link %v: accepted %t, want %t", tc.host, tc.secure, tc.ips, tc.link, got, tc.want)
		}
	}
}

func TestCategoryLinkOnlyAcceptsOneMarkedInterface(t *testing.T) {
	defaultLink := net.Interface{Name: "eth0", Flags: net.FlagUp}
	marked := net.Interface{Name: "tgvdec0", Flags: net.FlagUp}
	if got := categoryLink([]net.Interface{defaultLink, marked}); got == nil || got.Name != marked.Name {
		t.Fatalf("private category link: got %v", got)
	}
	if categoryLink([]net.Interface{defaultLink}) != nil {
		t.Fatal("a general-purpose Docker link passed as the private category link")
	}
	if categoryLink([]net.Interface{marked, {Name: "tgvdec1"}}) != nil {
		t.Fatal("ambiguous category links must fail closed")
	}
	marked.Flags = 0
	if categoryLink([]net.Interface{marked}) != nil {
		t.Fatal("a down interface passed as the private category link")
	}
}

func TestCategoryHTTPClientClosesStalledTLSHandshake(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	done := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()
		if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			done <- err
			return
		}
		n, err := io.Copy(io.Discard, conn)
		if err == nil && n == 0 {
			err = errors.New("client closed without starting a TLS handshake")
		}
		done <- err
	}()
	// The overall test guard is deliberately longer than the transport's own
	// deadline. The transport must close the socket rather than leave it idle.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+listener.Addr().String()+"/v1/categorize", nil)
	if err != nil {
		t.Fatal(err)
	}
	client := categoryHTTPClient(nil, time.Second, true)
	resp, err := client.Do(req)
	if resp != nil {
		resp.Body.Close()
	}
	var timeout net.Error
	if !errors.As(err, &timeout) || !timeout.Timeout() || ctx.Err() != nil {
		t.Fatalf("expected a TLS timeout before the outer deadline, got %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("stalled TLS connection did not close cleanly: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("the transport left the TLS socket open")
	}
}

func TestCategoryHTTPClientDoesNotFollowRedirects(t *testing.T) {
	called := false
	injected := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		called = true
		return nil
	}}
	client := categoryHTTPClient(injected, time.Second, false)
	if err := client.CheckRedirect(nil, nil); err != http.ErrUseLastResponse || called {
		t.Fatalf("category redirects must be refused: %v, underlying callback called: %t", err, called)
	}
	if err := injected.CheckRedirect(nil, nil); err != nil || !called {
		t.Fatal("category redirect policy must not change the shared client")
	}
}

func TestPGCategoryServiceDiagnosticsStayOutOfMarkdown(t *testing.T) {
	const diagnostic = "synthetic-service-only-diagnostic"
	for _, tc := range []struct {
		name, body, check string
		status            int
	}{
		{"redirect", diagnostic, "category model answered 307", http.StatusTemporaryRedirect},
		{"error", diagnostic, "category model answered 503", http.StatusServiceUnavailable},
		{"invalid JSON", diagnostic, "category model answer was not valid JSON", http.StatusOK},
		{"inactive category", `{"category":"` + diagnostic + `","confidence":0.99,"model":"` + diagnostic + `\nnot-an-id"}`, "category model returned an inactive category", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnvWithLaya(t, false)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/categorize" {
					t.Error("the internal decision client followed a redirect")
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if tc.status == http.StatusTemporaryRedirect {
					w.Header().Set("Location", "/unused")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			e.set("doctender.laya_url", srv.URL)
			f := e.upload(e.staff, e.open, "motion.txt", "text/plain", []byte(motion))
			e.drain()
			if key, how := e.categoryHow(string(f.ID)); key != "court_filing" || how != "model" {
				t.Fatalf("fallback decision = %q by %q", key, how)
			}
			_, md := e.markdown(e.attorney, f.ID)
			if !strings.Contains(md, tc.check) || strings.Contains(md, diagnostic) {
				t.Fatalf("expected a sanitized category check %q in the Markdown copy", tc.check)
			}

		})
	}
}

// A fresh install uses the administrator's Categorizing selection through the
// existing provider router. The providers are loopback fakes, not live services.
func TestCategoryModelFreshInstallUsesAdminSelection(t *testing.T) {
	for _, provider := range []string{ProviderLocal, ProviderOpenAI} {
		t.Run(provider, func(t *testing.T) {
			e := newEnvWithLaya(t, false)
			if address, err := e.reg.Get(e.ctx, "doctender.laya_url"); err != nil || address != "" {
				t.Fatalf("default decision service = %q: %v", address, err)
			}
			const model = "admin-selected-category-model"
			if provider == ProviderLocal {
				e.set("ai.openai_api_key", "")
				e.set("ai.primary_provider", ProviderLocal)
				e.set("ai.local_base_url", e.ai.srv.URL)
				e.set("ai.local_api_key", "test-openai-key")
				e.set("ai.task_overrides", `{"categorizing":{"provider":"local","model":"admin-selected-category-model"}}`)
			} else {
				e.set("ai.categorizing_model", model)
			}
			e.laya.answer("MOTION TO WITHDRAW", "correspondence", 0.99)
			f := e.upload(e.staff, e.open, "motion.txt", "text/plain", []byte(motion))
			e.drain()
			if key, how := e.categoryHow(string(f.ID)); key != "court_filing" || how != "model" {
				t.Fatalf("category result %q by %q", key, how)
			}
			if n := e.laya.count(); n != 0 {
				t.Fatalf("unconfigured decision service was called %d times", n)
			}
			if n := e.ai.callCount("categorizing:" + model); n != 1 {
				t.Fatalf("selected categorizing model received %d calls", n)
			}
			if n := e.aiCalls("file_id = ? AND task = ? AND provider = ? AND model = ?", string(f.ID), TaskCategorizing, provider, model); n != 1 {
				t.Fatalf("expected one call logged for %s/%s, got %d", provider, model, n)
			}

			// Enabling a compatible internal service takes effect without restarting,
			// ahead of the chosen fallback model when the decision is confident.
			e.set("doctender.laya_url", e.laya.srv.URL)
			next := e.upload(e.staff, e.open, "second-motion.txt", "text/plain", []byte(motion+"\nSecond copy for the opt-in test."))
			e.drain()
			if key, how := e.categoryHow(string(next.ID)); key != "correspondence" || how != "laya" {
				t.Fatalf("opted-in category result %q by %q", key, how)
			}
			if e.laya.count() != 1 || e.ai.callCount("categorizing:"+model) != 1 {
				t.Fatal("the opted-in service should handle the second file without asking the fallback")
			}
		})
	}
}

// The category model's pick is applied when it is at least doctender.review_confidence
// sure, and no language model is asked.
func TestCategoryModelDecidesWhenSure(t *testing.T) {
	e := newEnv(t)
	e.laya.answer("MOTION TO WITHDRAW", "court_filing", 0.99)
	f := e.upload(e.staff, e.open, "motion.txt", "text/plain", []byte(motion))
	e.drain()
	got := e.get(e.attorney, f.ID)
	if got.CategoryID == nil || *got.CategoryID != "court_filing" {
		t.Fatalf("category %v", got.CategoryID)
	}
	if key, how := e.categoryHow(string(f.ID)); key != "court_filing" || how != "laya" {
		t.Fatalf("result %s by %s", key, how)
	}
	if n := e.ai.callCount("categorizing:"); n != 0 {
		t.Fatalf("the language model was asked %d times", n)
	}
	if len(e.openExceptions(f.ID)) != 0 {
		t.Fatalf("review items %+v", e.openExceptions(f.ID))
	}
}

// Below the confidence setting, or on a category that is not active, the language
// model decides with categoryRules, and its answer is applied without review.
func TestLanguageModelDecidesWhenTheCategoryModelIsUnsure(t *testing.T) {
	for _, tc := range []struct {
		name, laya string
		conf       float64
	}{{"unsure", "court_filing", 0.80}, {"not a category", "nonsense", 0.99}, {"invalid confidence", "court_filing", 1.5}} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.laya.answer("MOTION TO WITHDRAW", tc.laya, tc.conf)
			e.ai.set(func(f *fakeAI) { f.category["MOTION TO WITHDRAW"] = map[string]string{"*": "correspondence"} })
			f := e.upload(e.staff, e.open, "motion.txt", "text/plain", []byte(motion))
			e.drain()
			if got := e.get(e.attorney, f.ID); got.CategoryID == nil || *got.CategoryID != "correspondence" {
				t.Fatalf("category %v", got.CategoryID)
			}
			if _, how := e.categoryHow(string(f.ID)); how != "model" {
				t.Fatalf("decided by %s", how)
			}
			if e.laya.count() != 1 || e.ai.callCount("categorizing:") != 1 {
				t.Fatalf("category model %d calls, language model %d", e.laya.count(), e.ai.callCount("categorizing:"))
			}

		})
	}
}

// The confidence setting moves the line.
func TestCategoryModelConfidenceIsASetting(t *testing.T) {
	e := newEnv(t)
	e.set("doctender.review_confidence", "0.75")
	e.laya.answer("MOTION TO WITHDRAW", "court_filing", 0.80)
	f := e.upload(e.staff, e.open, "motion.txt", "text/plain", []byte(motion))
	e.drain()
	if _, how := e.categoryHow(string(f.ID)); how != "laya" {
		t.Fatalf("decided by %s", how)
	}
}

// A category model that can't be reached, or is turned off, leaves the language model
// to decide; the file is still categorized.
func TestCategoryModelOffOrDown(t *testing.T) {
	for _, url := range []string{"", "http://127.0.0.1:1"} {
		t.Run("url "+url, func(t *testing.T) {
			e := newEnv(t)
			e.set("doctender.laya_url", url)
			f := e.upload(e.staff, e.open, "motion.txt", "text/plain", []byte(motion))
			e.drain()
			if got := e.get(e.attorney, f.ID); got.CategoryID == nil || *got.CategoryID != "court_filing" {
				t.Fatalf("category %v", got.CategoryID)
			}
			if _, how := e.categoryHow(string(f.ID)); how != "model" {
				t.Fatalf("decided by %s", how)
			}
		})
	}
}

// The fixed rules come first: a Zoom recording is a call or meeting and mail
// from one of the firm's court email domains is a court notice. No model is asked. The
// list is empty by default, so no state's courts are built in.
func TestCategoryRules(t *testing.T) {
	e := newEnv(t)
	mail := "From: Missouri Courts <noreply@courts.mo.gov>\nSubject: Notice of filing\n\nA MOTION TO WITHDRAW was filed in 23AR-CV00825.\n"
	before := e.uploadFrom(e.staff, e.open, "filing before.txt", "text/plain", "email", []byte(mail))
	e.drain()
	if _, how := e.categoryHow(string(before.ID)); how == "rule" {
		t.Fatal("court mail matched a rule with no court email domains set")
	}
	e.set("doctender.court_email_domains", "ecf.uscourts.gov, courts.mo.gov")
	before2, lm := e.laya.count(), e.ai.callCount("categorizing:")
	f := e.uploadFrom(e.staff, e.open, "filing.txt", "text/plain", "email", []byte(mail))
	e.drain()
	if key, how := e.categoryHow(string(f.ID)); key != "court_notice" || how != "rule" {
		t.Fatalf("court mail: %s by %s", key, how)
	}
	if e.laya.count() != before2 || e.ai.callCount("categorizing:") != lm {
		t.Fatalf("a model was asked for court mail: category model %d, language model %d", e.laya.count()-before2, e.ai.callCount("categorizing:")-lm)
	}
	// The same text from another source is not a rule match.
	g := e.uploadFrom(e.staff, e.open, "filing copy.txt", "text/plain", "upload", []byte(mail))
	e.drain()
	if _, how := e.categoryHow(string(g.ID)); how == "rule" {
		t.Fatal("a staff upload matched the court mail rule")
	}
}

func TestRuleCategory(t *testing.T) {
	mo := courtDomains("courts.mo.gov,  @ECF.uscourts.gov\nexample.test")
	if len(mo) != 3 || mo[1] != "ecf.uscourts.gov" {
		t.Fatalf("domains %q", mo)
	}
	for _, tc := range []struct {
		source, head string
		domains      []string
		want         string
	}{
		{"zoom", "", nil, "call_meeting"},
		{"email", `From: "Case.net" <casenet@courts.mo.gov>`, mo, "court_notice"},
		{"email", `From: <noreply@efile.courts.mo.gov>`, mo, "court_notice"},
		{"email", `From: "Clerk" <clerk@ECF.USCOURTS.GOV>`, mo, "court_notice"},
		{"email", `From: "Case.net" <casenet@courts.mo.gov>`, nil, ""},
		{"email", `From: <someone@notcourts.mo.gov>`, mo, ""},
		{"email", `see https://www.courts.mo.gov/page`, mo, ""},
		{"upload", `<noreply@courts.mo.gov>`, mo, ""},
	} {
		if got := ruleCategory(tc.source, tc.head, tc.domains); got != tc.want {
			t.Errorf("%s %q %v: %q, want %q", tc.source, tc.head, tc.domains, got, tc.want)
		}
	}
}

// When every attempt fails to name an active category, the file waits in the review
// queue as category_failed and a person picks the category.
func TestCategoryFailedGoesToReview(t *testing.T) {
	e := newEnv(t)
	e.ai.set(func(f *fakeAI) { f.category["UNCLEAR"] = map[string]string{"*": "nonsense"} })
	f := e.upload(e.staff, e.open, "a.txt", "text/plain", []byte("UNCLEAR ONE\n"))
	e.drain()
	for _, wait := range []int{1, 10, 60} {
		e.clock.advance(time.Duration(wait)*minuteUnit + secondUnit)
		e.drain()
	}
	ex := e.openExceptions(f.ID)
	if len(ex) != 1 || ex[0].Kind != "category_failed" {
		t.Fatalf("items %+v", ex)
	}
	if got := e.get(e.attorney, f.ID); got.CategoryID != nil {
		t.Fatalf("category %v", *got.CategoryID)
	}
}

// The category prompt carries categoryRules.
func TestCategoryPromptCarriesTheRules(t *testing.T) {
	p := categoryPrompt([]Category{{Key: "court_filing", Description: "Filed pleadings"}})
	for _, want := range []string{"You file documents", "- court_filing: Filed pleadings", "Depositions are discovery", "only the pleading itself is court_filing", `"confidence"`} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
}

// The training file holds each categorized document an admin can open, its text and
// its category, and marks the ones a person chose, from every matter; staff can't
// download it.
func TestCategoryTrainingFile(t *testing.T) {
	e := newEnv(t)
	a := e.upload(e.staff, e.open, "motion.txt", "text/plain", []byte(motion))
	b := e.upload(e.staff, e.open, "letter.txt", "text/plain", []byte("LETTER to opposing counsel about the hearing.\n"))
	second := e.upload(e.staff, e.second, "second.txt", "text/plain", []byte("MOTION TO SEAL\n"))
	e.drain()
	key := "contracts_agreements"
	if _, err := e.files.UpdateMetadata(e.ctx, e.attorney, b.ID, files.Metadata{CategoryID: &key}); err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	if _, err := e.svc.CategoryTraining(e.ctx, e.staff, &buf); !isCode(err, domain.CodeForbidden) {
		t.Fatalf("staff exported: %v", err)
	}
	n, err := e.svc.CategoryTraining(e.ctx, e.admin, &buf)
	if err != nil {
		t.Fatal(err)
	}
	rows := map[domain.ID]TrainingRow{}
	for _, ln := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var r TrainingRow
		if err := json.Unmarshal([]byte(ln), &r); err != nil {
			t.Fatalf("%v: %s", err, ln)
		}
		rows[r.FileID] = r
	}
	if n != 3 || len(rows) != 3 {
		t.Fatalf("%d rows: %+v", n, rows)
	}
	if _, ok := rows[second.ID]; !ok {
		t.Fatalf("the second matter's file is missing for the admin: %+v", rows)
	}
	if r := rows[a.ID]; r.Category != "court_filing" || r.Corrected || !strings.Contains(r.Text, "Counsel for Jordan Example") {
		t.Fatalf("motion row %+v", r)
	}
	if r := rows[b.ID]; r.Category != "contracts_agreements" || !r.Corrected {
		t.Fatalf("corrected row %+v", r)
	}
}

// A category model that answers more slowly than the AI tab's wait is treated as down:
// the language model picks the category.
func TestCategoryModelStalls(t *testing.T) {
	e := newEnv(t)
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release); slow.Close() })
	e.set("doctender.laya_url", slow.URL)
	e.set("ai.timeout", "1s")
	f := e.upload(e.staff, e.open, "motion.txt", "text/plain", []byte(motion))
	e.drain()
	if got := e.get(e.attorney, f.ID); got.CategoryID == nil || *got.CategoryID != "court_filing" {
		t.Fatalf("category %v", got.CategoryID)
	}
	if _, how := e.categoryHow(string(f.ID)); how != "model" {
		t.Fatalf("decided by %s", how)
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("client went away") }

// The training export is on the audit log before any text leaves, so a stream that breaks
// partway is still recorded, and each row carries no more text than the model reads.
func TestCategoryTrainingAuditedFirstAndCut(t *testing.T) {
	e := newEnv(t)
	e.upload(e.staff, e.open, "long.txt", "text/plain", []byte("MOTION TO WITHDRAW\n"+strings.Repeat("word ", 4000)))
	e.drain()
	if _, err := e.svc.CategoryTraining(e.ctx, e.admin, brokenWriter{}); err == nil {
		t.Fatal("a broken stream reported success")
	}
	var n int
	if err := e.pool.QueryRowContext(e.ctx, db.Rebind(`SELECT COUNT(*) FROM audit_log WHERE entity = ? AND field = ?`, "postgres"), "doc_tender_training_export", "started").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("%d start records", n)
	}
	var buf strings.Builder
	if _, err := e.svc.CategoryTraining(e.ctx, e.admin, &buf); err != nil {
		t.Fatal(err)
	}
	var r TrainingRow
	if err := json.Unmarshal([]byte(strings.TrimSpace(buf.String())), &r); err != nil {
		t.Fatal(err)
	}
	if got := len([]rune(r.Text)); got > layaTextChars {
		t.Fatalf("row text %d runes", got)
	}
}

// A category model call is on the AI call log like any other model call.
func TestCategoryModelCallLogged(t *testing.T) {
	e := newEnv(t)
	e.laya.answer("MOTION TO WITHDRAW", "court_filing", 0.99)
	f := e.upload(e.staff, e.open, "motion.txt", "text/plain", []byte(motion))
	e.drain()
	if n := e.aiCalls("provider = ? AND task = ? AND file_id = ?", "laya", TaskCategorizing, string(f.ID)); n != 1 {
		t.Fatalf("%d category model calls logged", n)
	}
}

// A newly selected remote categorizing model must not be able to put its
// response body in the file's review item, timeline, or emailed notice.
func TestPGSelectedCategoryModelKeepsProviderDiagnosticsPrivate(t *testing.T) {
	e := newEnvWithLaya(t, false)
	const diagnostic = "synthetic-provider-private-diagnostic"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		if bytes.Contains(body, []byte("Choose exactly one category for the document")) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, diagnostic)
			return
		}
		e.ai.srv.Config.Handler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	e.router.BaseURLs[ProviderOpenAI] = srv.URL
	e.set("ai.categorizing_model", "chosen-category-model")
	f := e.upload(e.staff, e.open, "synthetic-private-reply.txt", "text/plain", []byte(motion))
	e.drain()
	for _, wait := range []time.Duration{minuteUnit, 10 * minuteUnit, hourUnit} {
		e.clock.advance(wait + secondUnit)
		e.drain()
	}
	ex := e.openExceptions(f.ID)
	if len(ex) != 1 || ex[0].Kind != "category_failed" ||
		!strings.Contains(ex[0].Detail, "categorizing model request failed") || strings.Contains(ex[0].Detail, diagnostic) {
		t.Fatal("the category review did not retain a safe error")
	}
	var summary string
	if err := e.pool.QueryRowContext(e.ctx, `SELECT summary FROM events WHERE record_id = $1 AND action = 'doc_tender.exception_opened'`, f.ID).Scan(&summary); err != nil ||
		!strings.Contains(summary, "categorizing model request failed") || strings.Contains(summary, diagnostic) {
		t.Fatalf("the category timeline did not retain a safe error: %v", err)
	}
	subject, body, err := e.svc.DailyNotice(e.ctx, "")
	if err != nil || subject == "" || !strings.Contains(body, "Category not decided") {
		t.Fatalf("expected the notice to include the open category review: %v", err)
	}
	e.set("doctender.review_recipients", "admins")
	before := len(e.mail.all())
	if err := e.svc.mailReviewers(e.ctx, subject, body); err != nil {
		t.Fatal(err)
	}
	mail := e.mail.all()[before:]
	if len(mail) != 1 || !strings.Contains(mail[0], "Category not decided") || strings.Contains(mail[0], diagnostic) {
		t.Fatal("provider diagnostics appeared in the delivered review email")
	}
}

type removedCategoryProvider struct {
	Settings
	removed *atomic.Bool
}

func (s removedCategoryProvider) Get(ctx context.Context, key string) (string, error) {
	if s.removed.Load() && (key == "ai.primary_provider" || key == "ai.openai_api_key") {
		return "", nil
	}
	return s.Settings.Get(ctx, key)
}

func TestPGCategoryRoutingHoldsWhenAIIsRemovedAfterPreflight(t *testing.T) {
	e := newEnvWithLaya(t, false)
	var removed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		removed.Store(true)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	e.router.Settings = removedCategoryProvider{Settings: e.router.Settings, removed: &removed}
	e.set("doctender.laya_url", srv.URL)
	f := e.upload(e.staff, e.open, "synthetic-lost-ai-settings.txt", "text/plain", []byte(motion))
	e.drain()
	job := e.jobFor(f.ID)
	if !removed.Load() || job.Status != StatusHeldAISetup {
		t.Fatalf("categorization should wait for AI setup, got %s", job.Status)
	}
	var attempts int
	if err := e.pool.QueryRowContext(e.ctx, `SELECT attempts FROM doc_tender_units WHERE job_id = $1 AND unit = 'categorize'`, job.ID).Scan(&attempts); err != nil || attempts != 0 {
		t.Fatalf("AI setup hold consumed %d categorization attempts: %v", attempts, err)
	}
	if items := e.openExceptions(f.ID); len(items) != 0 {
		t.Fatalf("AI setup hold raised a category exception: %v", items)
	}
}
