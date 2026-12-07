package marketplace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// MKT-11 protects the image for 30 days after a clean report rescan.
// Publishing the same image under another version must not reset that protection.
func TestMKT11CleanReportProtectionFollowsSameImage(t *testing.T) {
	e := newEnv(t)
	a := e.author("Image protection", "image-protection@example.test")
	expectCode(t, e.publish(a, pkg(t, "image-protection", "1.0.0"), nil), 202, "")
	if err := e.m.Report("192.0.2.1", Report{ModuleID: "image-protection", Version: "1.0.0", Reason: "Check this image."}); err != nil {
		t.Fatal(err)
	}
	if !snapshot(e).Listings[0].Hidden {
		t.Fatal("initial report did not hide the listing")
	}
	scanOne(t, e)
	clean := snapshot(e).Listings[0]
	if clean.Hidden || !snapshot(e).Reports[0].Closed || clean.Versions[0].ReportCleanAt.IsZero() {
		t.Fatal("clean report rescan did not restore the listing and close its report")
	}
	expectCode(t, e.publish(a, pkg(t, "image-protection", "2.0.0"), nil), 202, "")
	before := snapshot(e)
	listing := before.Listings[0]
	if len(listing.Versions) != 2 || imageDigest(listing.Versions[0]) == "" || imageDigest(listing.Versions[0]) != imageDigest(listing.Versions[1]) {
		t.Fatal("fixture must publish the same image under both versions")
	}
	if !e.now.Before(clean.Versions[0].ReportCleanAt.AddDate(0, 0, 30)) {
		t.Fatal("fixture is outside the image protection window")
	}
	if err := e.m.Report("192.0.2.2", Report{ModuleID: "image-protection", Version: "2.0.0", Reason: "Report the same image again."}); err != nil {
		t.Fatal(err)
	}
	after := snapshot(e)
	if len(after.Reports) != len(before.Reports)+1 {
		t.Fatal("repeat report was not retained")
	}
	if after.Listings[0].Hidden || len(after.ScanQueue) != len(before.ScanQueue) {
		t.Fatal("a new version with the same image bypassed the 30-day clean-rescan protection: listing hidden and rescans queued")
	}
	if _, err := e.m.Package("image-protection", "2.0.0"); err != nil {
		t.Fatalf("protected image became unavailable: %v", err)
	}
}

func TestMKT11LatestCleanTimeAndDistinctIPsFollowImage(t *testing.T) {
	e := newEnv(t)
	a := e.author("Latest clean", "latest@example.test")
	expectCode(t, e.publish(a, pkg(t, "latest", "1.0.0"), nil), 202, "")
	if err := e.m.Report("192.0.2.1", Report{ModuleID: "latest", Reason: "check"}); err != nil {
		t.Fatal(err)
	}
	scanOne(t, e)
	expectCode(t, e.publish(a, pkg(t, "latest", "2.0.0"), nil), 202, "")
	// Two historical report rescans of the same image: the older clean is expired.
	now := e.now
	if err := e.m.commit(func(st *State) error {
		l := &st.Listings[0]
		l.Versions[0].ReportCleanAt = now.Add(-31 * 24 * time.Hour)
		l.Versions[1].ReportCleanAt = now.Add(-29 * 24 * time.Hour)
		l.Versions[1].ReportCleanImageDigest = imageDigest(l.Versions[1])
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	clearMail(t, e)
	// Reports across both version strings jointly reach the distinct-address threshold.
	for i, version := range []string{"1.0.0", "2.0.0", "1.0.0", "2.0.0"} {
		if err := e.m.Report(fmt.Sprintf("198.51.100.%d", i+1), Report{ModuleID: "latest", Version: version, Reason: "again"}); err != nil {
			t.Fatal(err)
		}
		st := snapshot(e)
		want := 0
		if i >= 2 {
			want = 1
		}
		if st.Listings[0].Hidden || len(st.ScanQueue) != 0 || len(st.Outbox) != want {
			t.Fatalf("report %d: hidden=%v jobs=%d mail=%d", i, st.Listings[0].Hidden, len(st.ScanQueue), len(st.Outbox))
		}
	}
	e.now = now.Add(24 * time.Hour)
	if err := e.m.Report("203.0.113.1", Report{ModuleID: "latest", Version: "1.0.0", Reason: "expired"}); err != nil {
		t.Fatal(err)
	}
	if !snapshot(e).Listings[0].Hidden {
		t.Fatal("latest clean protection did not expire at 30 days")
	}
}

func TestMKT11ReportLimitsAreSettings(t *testing.T) {
	cfg := Defaults()
	if cfg.ReportWindowDays != 30 || cfg.ReportsPerIPPerDay != 10 || cfg.IPRequestsPerMinute != 20 || cfg.ReportRequestsPerMinute != 20 {
		t.Fatalf("defaults: %+v", cfg)
	}
	e := newEnv(t)
	a := e.author("Limits", "limits@example.test")
	expectCode(t, e.publish(a, pkg(t, "limits", "1.0.0"), nil), 202, "")
	configure(t, e, func(c *Config) { c.ReportWindowDays = 1 })
	if err := e.m.Report("192.0.2.1", Report{ModuleID: "limits", Reason: "one"}); err != nil {
		t.Fatal(err)
	}
	scanOne(t, e)
	e.now = e.now.Add(24*time.Hour + time.Minute)
	if err := e.m.Report("192.0.2.1", Report{ModuleID: "limits", Reason: "after configured window"}); err != nil {
		t.Fatal(err)
	}
}

func TestMKT05PriceChangeAndSubmissionSendNoApprovalOrSalesMail(t *testing.T) {
	e := newEnv(t)
	a := e.author("Mail", "mail-check@example.test")
	clearMail(t, e)
	expectCode(t, e.publish(a, pkg(t, "mail-check", "1.0.0"), nil), 202, "")
	expectCode(t, e.do("PATCH", "/v1/authors/me/listings/mail-check/price", a.token, map[string]any{"amount_cents": 2000, "currency": "USD", "interval": "month", "sales_url": "https://example.test/buy"}), 200, "")
	if len(snapshot(e).Outbox) != 0 {
		t.Fatal("clean submission or price edit queued approval/sales mail")
	}
}

func TestMKT06DummyFeeDoesNotPersistCardOrSecrets(t *testing.T) {
	e := newEnv(t)
	a := e.author("Private", "private@example.test")
	configure(t, e, func(c *Config) { c.FeeMode = "dummy" })
	author, err := e.m.Author(a.token)
	if err != nil {
		t.Fatal(err)
	}
	address, err := e.m.Fee(context.Background(), author)
	if err != nil {
		t.Fatal(err)
	}
	id := strings.TrimPrefix(address, "/fee/")
	for _, card := range []string{"4000000000000002", "4242424242424242"} {
		err := e.m.PayDummy(id, card)
		if card == "4000000000000002" && err == nil {
			t.Fatal("decline accepted")
		}
		if card == "4242424242424242" && err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(e.dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"4000000000000002", "4242424242424242", "card_number", "license_key", "whsec_", "sk_live_"} {
		if strings.Contains(string(raw), bad) {
			t.Fatalf("state contains %s", bad)
		}
	}
}

func TestMKT06FeeRecordFieldsAreLimited(t *testing.T) {
	// Patrick's Dec 7 ruling (control PR #123) permits precisely this metadata.
	const requirement = "No card detail, license key or provider secret appears in marketplace state, logs or responses. Fee records hold only the author they belong to, Stripe session and event ids, amount, currency, status, the fee mode (test or live), the record's own id and when it was made; the Stripe keys are operator secrets."
	var criteria []struct {
		ID          string `json:"id"`
		Requirement string `json:"requirement"`
	}
	acceptance, err := os.ReadFile("../docs/build/acceptance-batch2.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(acceptance, &criteria); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, criterion := range criteria {
		if criterion.ID == "MKT-06" {
			found = true
			if criterion.Requirement != requirement {
				t.Fatalf("MKT-06 differs from the Dec 7 ruling: %q", criterion.Requirement)
			}
		}
	}
	if !found {
		t.Fatal("MKT-06 is missing")
	}
	changes, err := os.ReadFile("../docs/modules/CORE-CHANGES-2.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(changes), "\nMKT-06 "+requirement+"\n") {
		t.Fatal("CORE-CHANGES-2 MKT-06 differs from the Dec 7 ruling")
	}
	allowed := map[string]bool{
		"author_id": true, "session_id": true, "amount_cents": true,
		"currency": true, "completed": true, "status": true,
		"mode": true, "id": true, "created_at": true,
	}
	// Inspect declarations too: omitempty must not conceal a forbidden field.
	typ := reflect.TypeOf(Checkout{})
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		field := strings.Split(f.Tag.Get("json"), ",")[0]
		if !allowed[field] || f.Anonymous || f.PkgPath != "" {
			t.Errorf("fee record contains field beyond the Dec 7 ruling: %s (%s)", f.Name, field)
		}
	}
	raw, err := json.Marshal(Checkout{})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err = json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for field := range fields {
		if !allowed[field] {
			t.Errorf("serialized fee record contains field beyond the Dec 7 ruling: %s", field)
		}
	}
	// Stripe event ids live separately; no event payload belongs in fee state.
	if reflect.TypeOf(State{}.StripeEvents) != reflect.TypeOf([]string{}) {
		t.Fatal("Stripe event records must contain only event ids")
	}
}

func TestMKT13ListingShowsPermissionsNetworkAndNotice(t *testing.T) {
	e := newEnv(t)
	a := e.author("Listing", "listing-evidence@example.test")
	expectCode(t, e.publish(a, pkg(t, "listing-evidence", "1.0.0", "matters:read"), nil), 202, "")
	// Use the published permission set, with a nonempty declared destination.
	if err := e.m.commit(func(st *State) error {
		st.Listings[0].Versions[0].Manifest["network"] = []any{map[string]any{"host": "api.example.com", "port": 443, "reason": "Sync records."}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	page := e.do("GET", "/listings/listing-evidence", "", nil)
	expectCode(t, page, 200, "")
	listing, err := e.m.Listing("listing-evidence")
	if err != nil {
		t.Fatal(err)
	}
	if len(listing.Permissions) == 0 {
		t.Fatal("fixture has no permissions")
	}
	for _, want := range append(listing.Permissions, "api.example.com", "Sync records.", "does not review, test or warrant any module", "An automated malware scan is not a review or a warranty.") {
		if !strings.Contains(string(page.body), want) {
			t.Errorf("listing omits %q", want)
		}
	}
}

func TestMKT07HelpersRefuseOutsideRedirect(t *testing.T) {
	e := newEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://api.stripe.com/forbidden", http.StatusFound)
	}))
	defer server.Close()
	// An instrumented underlying transport guarantees this regression test cannot dial outside.
	original := http.DefaultClient
	calls := 0
	http.DefaultClient = &http.Client{Transport: mkt07Transport(func(r *http.Request) (*http.Response, error) {
		if err := RequireLocalBaseURL(r.URL.String()); err != nil {
			calls++
			return nil, errors.New("outside transport was reached")
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	defer func() { http.DefaultClient = original }()
	if _, err := e.tryURL("GET", server.URL, "", nil); !errors.Is(err, ErrOutsideHostRefused) {
		t.Fatalf("redirect: %v", err)
	}
	if calls != 0 {
		t.Fatal("outside redirect reached underlying transport")
	}
}

type mkt07Transport func(*http.Request) (*http.Response, error)

func (f mkt07Transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMKT06StripeErrorsKeepSecretsOutOfStateLogsAndResponses(t *testing.T) {
	e := newEnv(t)
	a := e.author("Stripe private", "stripe-private@example.test")
	secret := "sk_test_operator_synthetic"
	webhook := "whsec_operator_synthetic"
	secretPath := filepath.Join(e.dir, "stripe-private-secret")
	if err := os.WriteFile(secretPath, []byte(secret), 0600); err != nil {
		t.Fatal(err)
	}
	hookPath := filepath.Join(e.dir, "stripe-private-hook")
	if err := os.WriteFile(hookPath, []byte(webhook), 0600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	calls := 0
	stripe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Bearer "+secret {
			t.Error("operator secret missing from Stripe authorization")
		}
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, secret+webhook+"4242424242424242")
	}))
	defer stripe.Close()
	configure(t, e, func(c *Config) {
		c.StripeURL = stripe.URL
		c.StripeSecretFile = secretPath
		c.StripeWebhookSecretFile = hookPath
	})
	expectCode(t, e.do("POST", "/v1/authors/me/fee", a.token, nil), 400, "validation")
	if calls != 0 {
		t.Fatal("fee-off contacted Stripe")
	}
	configure(t, e, func(c *Config) { c.FeeMode = "stripe" })
	response := e.do("POST", "/v1/authors/me/fee", a.token, nil)
	expectCode(t, response, 500, "internal")
	if calls != 1 {
		t.Fatal("Stripe checkout did not run")
	}
	raw, err := os.ReadFile(filepath.Join(e.dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	for name, surface := range map[string]string{"state": string(raw), "response": string(response.body), "logs": logs.String()} {
		for _, bad := range []string{secret, webhook, "4242424242424242"} {
			if strings.Contains(surface, bad) {
				t.Errorf("%s leaked %s", name, bad)
			}
		}
	}
}

func TestMKT05NoModuleBillingSurfaceOrDependency(t *testing.T) {
	forbidden := []string{"subscription", "renewal", "refund", "platform_fee", "price_change_notice"}
	for _, typ := range []reflect.Type{reflect.TypeOf(Config{}), reflect.TypeOf(State{}), reflect.TypeOf(Author{}), reflect.TypeOf(ListingRecord{}), reflect.TypeOf(Version{}), reflect.TypeOf(Message{})} {
		for i := 0; i < typ.NumField(); i++ {
			field := typ.Field(i)
			name := strings.ToLower(field.Name + " " + field.Tag.Get("json"))
			for _, bad := range forbidden {
				if strings.Contains(name, bad) {
					t.Errorf("%s.%s adds forbidden module billing", typ.Name(), field.Name)
				}
			}
		}
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), entry.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range file.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(strings.Split(path, "/")[0], ".") && !strings.HasPrefix(path, "github.com/CharitonMedia/togavsu/") {
				t.Errorf("unreviewed external marketplace dependency: %s", path)
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			literal, ok := n.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			value, err := strconv.Unquote(literal.Value)
			if err != nil {
				t.Fatal(err)
			}
			lower := strings.ToLower(value)
			for _, bad := range forbidden {
				if strings.Contains(lower, bad) {
					t.Errorf("%s has forbidden billing route/state/mail literal %q", entry.Name(), value)
				}
			}
			return true
		})
	}
}

func TestMKT12SameMalwareAfterDatabaseUpdateBans(t *testing.T) {
	e := quarantinedUpload(t)
	calls := recheckScanner(t, e, "27801/Dec 7 2026", withDatabase(t, malwareScan, "27801/Dec 7 2026"))
	scanOne(t, e)
	st := snapshot(e)
	if calls.Load() != 1 || !st.Authors[0].Banned || !st.Keys[0].Revoked || len(st.Tokens) != 0 || !st.Listings[0].Pulled || !st.Listings[0].MalwareHits[0].Verified {
		t.Fatal("same malware did not verify and ban")
	}
}

func TestMKT11AnonymousAndSignedInReports(t *testing.T) {
	e := newEnv(t)
	a := e.author("Report access", "report-access@example.test")
	for i, token := range []string{"", a.token} {
		id := fmt.Sprintf("report-access-%d", i)
		expectCode(t, e.publish(a, pkg(t, id, "1.0.0"), nil), 202, "")
		scanOne(t, e) // Finish this version even if an earlier report rescan was queued first.
		expectCode(t, e.do("POST", "/v1/reports", token, map[string]string{"module_id": id, "version": "1.0.0", "reason": "Check this module."}), 202, "")
		if !snapshot(e).Listings[i].Hidden {
			t.Fatal("accepted report did not hide listing")
		}
	}
}
