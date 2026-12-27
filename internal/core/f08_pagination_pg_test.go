package core

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// TestPGF08ListPagesStayStable walks empty, first, middle and final pages with
// default and explicit limits, and checks the published page envelope.
func TestPGF08ListPagesStayStable(t *testing.T) {
	app, srv := start(t, testDSN(t))
	admin := firstRun(t, srv.URL)
	staff, _ := enrollUser(t, app, srv.URL, admin, "Sam Staff", "sam@firm.example", domain.RoleStaff)
	area := str(t, admin.must(http.StatusCreated, "POST", "/api/v1/practice-areas", map[string]any{"name": "Probate", "stages": []string{"Intake"}}).json, "id")

	assertPageEnvelope(t, staff.must(http.StatusOK, "GET", "/api/v1/matters", nil), 50)
	assertPageEnvelope(t, staff.must(http.StatusOK, "GET", "/api/v1/contacts", nil), 0)
	assertPageEnvelope(t, admin.must(http.StatusOK, "GET", "/api/v1/users", nil), 0)
	assertPageEnvelope(t, admin.must(http.StatusOK, "GET", "/api/v1/settings", nil), 0)
	assertPageEnvelope(t, staff.must(http.StatusOK, "GET", "/api/v1/notes", nil), 25)
	assertPageEnvelope(t, staff.must(http.StatusOK, "GET", "/api/v1/invoices", nil), 50)
	assertPageEnvelope(t, staff.must(http.StatusOK, "GET", "/api/v1/files", nil), 50)
	assertPageEnvelope(t, staff.must(http.StatusOK, "GET", "/api/v1/trust-ledger", nil), 50)
	assertPageEnvelope(t, admin.must(http.StatusOK, "GET", "/api/v1/help/topics", nil), 50)

	admin.must(http.StatusOK, "PATCH", "/api/v1/settings/api.page_size", map[string]any{"value": 2})
	admin.must(http.StatusOK, "PATCH", "/api/v1/settings/api.max_page_size", map[string]any{"value": 3})
	admin.must(http.StatusOK, "PATCH", "/api/v1/settings/notes.page_size", map[string]any{"value": 2})

	var matterIDs []string
	for i := 0; i < 5; i++ {
		id := str(t, admin.must(http.StatusCreated, "POST", "/api/v1/matters", map[string]any{
			"name": fmt.Sprintf("F08 matter %d", i), "practice_area_id": area, "billing_type": "hourly",
		}).json, "id")
		matterIDs = append(matterIDs, id)
		admin.must(http.StatusCreated, "POST", "/api/v1/notes", map[string]any{
			"matter_id": id, "title": fmt.Sprintf("F08 note %d", i), "body": "synthetic",
		})
	}

	walkList(t, staff, "/api/v1/matters", "", 2, matterIDs)
	walkList(t, staff, "/api/v1/matters", "limit=2", 2, matterIDs)
	walkList(t, staff, "/api/v1/notes", "", 2, nil)
	walkList(t, staff, "/api/v1/notes", "limit=2", 2, nil)

	for _, path := range []string{
		"/api/v1/matters?limit=0",
		"/api/v1/matters?limit=-1",
		"/api/v1/matters?limit=4",
		"/api/v1/matters?limit=nope",
		"/api/v1/files?limit=0",
		"/api/v1/files?limit=4",
		"/api/v1/invoices?limit=4",
		"/api/v1/trust-ledger?limit=4",
		"/api/v1/notes?limit=0",
		"/api/v1/notes?limit=201",
		"/api/v1/notes?limit=nope",
	} {
		r := staff.do("GET", path, nil)
		if r.code != http.StatusBadRequest || r.json["code"] != "validation" || r.json["field"] != "limit" {
			t.Fatalf("%s: want 400 validation on limit, got %d %s", path, r.code, r.body)
		}
	}

	help := admin.must(http.StatusOK, "GET", "/api/v1/help/topics?limit=4", nil)
	assertPageEnvelope(t, help, 3)

	if r := staff.do("GET", "/api/v1/matters?cursor=not-a-cursor", nil); r.code != http.StatusBadRequest || r.json["code"] != "validation" {
		t.Fatalf("invalid matter cursor: %d %s", r.code, r.body)
	}
}

// TestPGF08TrustLedgerFlagsMatchTheContract compares deposit and reversal rows
// with the published TrustEntry schema, including A05 reversal identity.
func TestPGF08TrustLedgerFlagsMatchTheContract(t *testing.T) {
	f := newFin(t)
	matter, clientID := f.matter("F08 Trust", "f08.trust@client.example", nil)
	dep := f.post(f.staff, matter, clientID, "deposit", 250_00)
	wd := f.post(f.atty, matter, clientID, "withdrawal", 40_00)
	f.post(f.staff, matter, clientID, "deposit", 250_00)
	rev := f.atty.must(http.StatusCreated, "POST", "/api/v1/trust-ledger/"+dep+"/reversals", map[string]any{"reason": "keyed twice"})
	entry := rev.json["entry"].(map[string]any)
	if entry["entry_type"] != "reversal" || entry["reverses_entry_id"] != dep {
		t.Fatalf("reversal identity: %s", rev.body)
	}
	if entry["direction"] != "debit" {
		t.Fatalf("deposit reversal direction: %v", entry["direction"])
	}
	if _, ok := entry["is_reversal"]; ok {
		t.Fatalf("reversal grew an is_reversal flag: %s", rev.body)
	}

	list := f.acct.must(http.StatusOK, "GET", "/api/v1/trust-ledger?matter_id="+matter+"&limit=10", nil)
	assertPageEnvelope(t, list, 10)
	foundDeposit, foundReversal, foundWithdrawal := false, false, false
	for _, row := range items(t, list) {
		switch row["id"] {
		case dep:
			foundDeposit = true
			if row["entry_type"] != "deposit" {
				t.Fatalf("deposit type: %v", row)
			}
			if row["reverses_entry_id"] != nil {
				t.Fatalf("deposit reverses_entry_id: %v", row["reverses_entry_id"])
			}
			if _, ok := row["reversed"]; ok {
				t.Fatalf("deposit grew a reversed flag: %v", row)
			}
		case wd:
			foundWithdrawal = true
			if row["entry_type"] != "withdrawal" {
				t.Fatalf("withdrawal type: %v", row)
			}
		}
		if row["entry_type"] == "reversal" && row["reverses_entry_id"] == dep {
			foundReversal = true
			if row["direction"] != "debit" {
				t.Fatalf("listed reversal: %v", row)
			}
		}
	}
	if !foundDeposit || !foundWithdrawal || !foundReversal {
		t.Fatalf("ledger list missing rows: deposit=%v withdrawal=%v reversal=%v body=%s", foundDeposit, foundWithdrawal, foundReversal, list.body)
	}

	got := f.acct.must(http.StatusOK, "GET", "/api/v1/trust-ledger/"+dep, nil)
	if got.json["entry_type"] != "deposit" || got.json["reverses_entry_id"] != nil {
		t.Fatalf("get deposit: %s", got.body)
	}
}

// TestPGF08TrustWriteFlagsAreEmptyArrays checks every trust write returns flags as
// [] when no below-zero flag is raised, never JSON null.
func TestPGF08TrustWriteFlagsAreEmptyArrays(t *testing.T) {
	f := newFin(t)
	matter, clientID := f.matter("F08 Flags", "f08.flags@client.example", nil)
	assertFlagsArray(t, f.entry(f.staff, matter, clientID, "deposit", 500_00), "deposit", "")
	assertFlagsArray(t, f.entry(f.atty, matter, clientID, "withdrawal", 20_00), "withdrawal", "")
	assertFlagsArray(t, f.entry(f.atty, matter, clientID, "transfer_to_operating", 20_00), "transfer", "")
	assertFlagsArray(t, f.entry(f.atty, matter, clientID, "refund", 20_00), "refund", "")
	dep := f.post(f.staff, matter, clientID, "deposit", 50_00)
	wd := f.post(f.atty, matter, clientID, "withdrawal", 10_00)
	credit := f.atty.must(http.StatusCreated, "POST", "/api/v1/trust-ledger/"+wd+"/reversals", map[string]any{"reason": "credit reverse"})
	assertFlagsArray(t, credit, "credit reversal", "/api/v1/trust-ledger/{trust_entry_id}/reversals")
	debit := f.atty.must(http.StatusCreated, "POST", "/api/v1/trust-ledger/"+dep+"/reversals", map[string]any{"reason": "debit reverse"})
	assertFlagsArray(t, debit, "debit reversal", "/api/v1/trust-ledger/{trust_entry_id}/reversals")
}

func assertFlagsArray(t *testing.T, r resp, where, path string) {
	t.Helper()
	if path == "" {
		path = "/api/v1/trust-ledger"
	}
	if r.code != http.StatusCreated {
		t.Fatalf("%s: %d %s", where, r.code, r.body)
	}
	if strings.Contains(r.body, `"flags":null`) {
		t.Fatalf("%s returned flags null: %s", where, r.body)
	}
	flags, ok := r.json["flags"].([]any)
	if !ok {
		t.Fatalf("%s flags is not an array: %s", where, r.body)
	}
	if flags == nil {
		t.Fatalf("%s flags decoded as null: %s", where, r.body)
	}
	assertOpenAPIBody(t, "post", path, http.StatusCreated, "application/json", []byte(r.body))
}

// TestPGF08ModuleBannersMatchListEnvelope validates empty and populated banner lists
// against the published list envelope.
func TestPGF08ModuleBannersMatchListEnvelope(t *testing.T) {
	x := newExt(t)
	empty := x.admin.must(http.StatusOK, "GET", "/api/v1/modules/banners", nil)
	assertPageEnvelope(t, empty, 0)
	assertOpenAPIBody(t, "get", "/api/v1/modules/banners", http.StatusOK, "application/json", []byte(empty.body))

	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	x.rt.Serve("banner-mod", func(m testkit.Module) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("banner"))
		})
	})
	pkg := x.build(func(f map[string][]byte) {
		f[modules.ManifestFile] = patchManifest(f[modules.ManifestFile], "banner-mod", "Banner",
			"  - scope: banner:show\n    reason: Staff banner.\n",
			"staff_banner:\n  path: /banner\n  height: 40\n")
	})
	if _, problem := x.tabForm(x.admin, "install", nil, pkg); problem != "" {
		t.Fatalf("install: %s", problem)
	}
	x.approveOnTab("banner-mod")
	populated := x.admin.must(http.StatusOK, "GET", "/api/v1/modules/banners", nil)
	assertPageEnvelope(t, populated, 0)
	if len(items(t, populated)) == 0 {
		t.Fatalf("populated banners empty: %s", populated.body)
	}
	assertOpenAPIBody(t, "get", "/api/v1/modules/banners", http.StatusOK, "application/json", []byte(populated.body))
}

// TestPGF08ModuleListPaginates seeds installed module rows and walks pages.
func TestPGF08ModuleListPaginates(t *testing.T) {
	app, srv := start(t, testDSN(t))
	admin := firstRun(t, srv.URL)
	empty := admin.must(http.StatusOK, "GET", "/api/v1/modules", nil)
	assertPageEnvelope(t, empty, 0)
	assertOpenAPIBody(t, "get", "/api/v1/modules", http.StatusOK, "application/json", []byte(empty.body))

	adminID := str(t, admin.must(http.StatusOK, "GET", "/api/v1/me", nil).json, "id")
	var ids []string
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("f08-mod-%d", i)
		ids = append(ids, id)
		if _, err := app.Pool.Exec(`INSERT INTO core.modules (id,created_at,updated_at,created_by,name,version,status,enabled,source,package_id,pending_package_id,token_id,token_secret,webhook_secret,db_role,db_password,schema_state,last_error) VALUES ($1,1,1,$2,$1,'1.0.0','installed',0,'local','','','','','','','','none','')`, id, adminID); err != nil {
			t.Fatal(err)
		}
	}

	walkList(t, admin, "/api/v1/modules", "limit=2", 2, ids)
	first := admin.must(http.StatusOK, "GET", "/api/v1/modules?limit=1", nil)
	assertPageEnvelope(t, first, 1)
	if len(items(t, first)) != 1 {
		t.Fatalf("limit=1 returned %d rows: %s", len(items(t, first)), first.body)
	}
	if first.json["page"].(map[string]any)["next_cursor"] == nil {
		t.Fatalf("limit=1 missing next_cursor: %s", first.body)
	}

	for _, path := range []string{
		"/api/v1/modules?limit=0",
		"/api/v1/modules?limit=201",
		"/api/v1/modules?limit=abc",
		"/api/v1/modules?cursor=not-a-cursor",
	} {
		r := admin.do("GET", path, nil)
		if r.code != http.StatusBadRequest || r.json["code"] != "validation" {
			t.Fatalf("%s: want 400 validation, got %d %s", path, r.code, r.body)
		}
	}
}

// TestPGF08LiveErrorsMatchOpenAPI validates live 400/401/403/404/409/422/500 bodies
// against the compiled OpenAPI document.
func TestPGF08LiveErrorsMatchOpenAPI(t *testing.T) {
	app, srv := start(t, testDSN(t))
	admin := firstRun(t, srv.URL)
	staff, _ := enrollUser(t, app, srv.URL, admin, "Sam Staff", "sam@firm.example", domain.RoleStaff)
	anon := newClient(t, srv.URL)
	area := str(t, admin.must(http.StatusCreated, "POST", "/api/v1/practice-areas", map[string]any{"name": "Probate", "stages": []string{"Intake"}}).json, "id")

	bad := admin.do("GET", "/api/v1/matters?limit=0", nil)
	assertProblem(t, bad, http.StatusBadRequest, "validation", false)
	assertOpenAPIBody(t, "get", "/api/v1/matters", http.StatusBadRequest, "application/problem+json", []byte(bad.body))

	unauth := anon.do("GET", "/api/v1/settings", nil)
	assertProblem(t, unauth, http.StatusUnauthorized, "unauthenticated", true)
	assertOpenAPIBody(t, "get", "/api/v1/settings", http.StatusUnauthorized, "application/problem+json", []byte(unauth.body))

	forbid := staff.do("GET", "/api/v1/settings", nil)
	assertProblem(t, forbid, http.StatusForbidden, "forbidden", false)
	assertOpenAPIBody(t, "get", "/api/v1/settings", http.StatusForbidden, "application/problem+json", []byte(forbid.body))

	missing := admin.do("GET", "/api/v1/matters/00000000-0000-7000-8000-000000000000", nil)
	assertProblem(t, missing, http.StatusNotFound, "not_found", false)
	assertOpenAPIBody(t, "get", "/api/v1/matters/{matter_id}", http.StatusNotFound, "application/problem+json", []byte(missing.body))

	created := admin.must(http.StatusCreated, "POST", "/api/v1/matters", map[string]any{"name": "F08 conflict", "practice_area_id": area, "billing_type": "hourly"})
	conflict := admin.do("POST", "/api/v1/matters", map[string]any{"name": "F08 conflict 2", "practice_area_id": area, "billing_type": "hourly", "number": created.json["number"]})
	if conflict.code != http.StatusConflict {
		t.Fatalf("duplicate matter number: %d %s", conflict.code, conflict.body)
	}
	assertOpenAPIBody(t, "post", "/api/v1/matters", http.StatusConflict, "application/problem+json", []byte(conflict.body))

	batch := admin.do("POST", "/api/v1/trust-ledger:bulk", map[string]any{"items": []any{map[string]any{"entry_type": "deposit"}}})
	if batch.code != http.StatusUnprocessableEntity {
		t.Fatalf("bulk reject: %d %s", batch.code, batch.body)
	}
	assertOpenAPIBody(t, "post", "/api/v1/trust-ledger:bulk", http.StatusUnprocessableEntity, "application/problem+json", []byte(batch.body))

	if _, err := app.Pool.Exec(`CREATE OR REPLACE FUNCTION core.f08_fail_matter() RETURNS trigger AS $$ BEGIN RAISE EXCEPTION 'synthetic f08 insert failure'; END; $$ LANGUAGE plpgsql`); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Pool.Exec(`CREATE TRIGGER f08_fail_matter BEFORE INSERT ON core.matters FOR EACH ROW EXECUTE FUNCTION core.f08_fail_matter()`); err != nil {
		if _, err2 := app.Pool.Exec(`CREATE TRIGGER f08_fail_matter BEFORE INSERT ON core.matters FOR EACH ROW EXECUTE PROCEDURE core.f08_fail_matter()`); err2 != nil {
			t.Fatal(err)
		}
	}
	fail := admin.do("POST", "/api/v1/matters", map[string]any{"name": "F08 boom", "practice_area_id": area, "billing_type": "hourly"})
	if fail.code != http.StatusInternalServerError {
		t.Fatalf("synthetic insert failure: %d %s", fail.code, fail.body)
	}
	assertProblem(t, fail, http.StatusInternalServerError, "internal", false)
	assertOpenAPIBody(t, "post", "/api/v1/matters", http.StatusInternalServerError, "application/problem+json", []byte(fail.body))
}

// TestPGF08WrongMethodMatchesOpenAPI checks PUT on GET /api/v1/settings stays the
// ServeMux 405 with Allow and validates against the published MethodNotAllowed contract.
func TestPGF08WrongMethodMatchesOpenAPI(t *testing.T) {
	_, srv := start(t, testDSN(t))
	admin := firstRun(t, srv.URL)
	req, err := http.NewRequest(http.MethodPut, srv.URL+"/api/v1/settings", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if admin.csrf != "" {
		req.Header.Set("X-CSRF-Token", admin.csrf)
	}
	res, err := admin.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("PUT /api/v1/settings: %d %s", res.StatusCode, body)
	}
	if allow := res.Header.Get("Allow"); allow != "GET, HEAD" {
		t.Fatalf("Allow = %q, want GET, HEAD", allow)
	}
	if ct := res.Header.Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if string(body) != "Method Not Allowed\n" {
		t.Fatalf("body = %q", body)
	}
	assertOpenAPIResponse(t, "put", "/api/v1/settings", res.StatusCode, res.Header, body)
}

// TestPGF08Domain500sMatchOpenAPI forces billing and practice 500s and validates
// both against the strict OpenAPI media type and schema.
func TestPGF08Domain500sMatchOpenAPI(t *testing.T) {
	app, srv := start(t, testDSN(t))
	admin := firstRun(t, srv.URL)
	area := str(t, admin.must(http.StatusCreated, "POST", "/api/v1/practice-areas", map[string]any{"name": "Probate", "stages": []string{"Intake"}}).json, "id")

	if _, err := app.Pool.Exec(`ALTER TABLE core.billing_records RENAME TO billing_records_f08_hidden`); err != nil {
		t.Fatal(err)
	}
	billingReq, err := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/invoices", nil)
	if err != nil {
		t.Fatal(err)
	}
	billingRes, err := admin.http.Do(billingReq)
	if err != nil {
		t.Fatal(err)
	}
	billingBody, _ := io.ReadAll(billingRes.Body)
	billingRes.Body.Close()
	if billingRes.StatusCode != http.StatusInternalServerError {
		t.Fatalf("billing 500: %d %s", billingRes.StatusCode, billingBody)
	}
	if ct := billingRes.Header.Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("billing 500 Content-Type = %q", ct)
	}
	billing := resp{code: billingRes.StatusCode, body: string(billingBody)}
	_ = json.Unmarshal(billingBody, &billing.json)
	assertProblem(t, billing, http.StatusInternalServerError, "internal", false)
	assertOpenAPIBody(t, "get", "/api/v1/invoices", http.StatusInternalServerError, billingRes.Header.Get("Content-Type"), billingBody)

	if _, err := app.Pool.Exec(`CREATE OR REPLACE FUNCTION core.f08_fail_matter() RETURNS trigger AS $$ BEGIN RAISE EXCEPTION 'synthetic f08 insert failure'; END; $$ LANGUAGE plpgsql`); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Pool.Exec(`CREATE TRIGGER f08_fail_matter BEFORE INSERT ON core.matters FOR EACH ROW EXECUTE FUNCTION core.f08_fail_matter()`); err != nil {
		if _, err2 := app.Pool.Exec(`CREATE TRIGGER f08_fail_matter BEFORE INSERT ON core.matters FOR EACH ROW EXECUTE PROCEDURE core.f08_fail_matter()`); err2 != nil {
			t.Fatal(err)
		}
	}
	practicePayload, err := json.Marshal(map[string]any{"name": "F08 boom", "practice_area_id": area, "billing_type": "hourly"})
	if err != nil {
		t.Fatal(err)
	}
	practiceReq, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/matters", bytes.NewReader(practicePayload))
	if err != nil {
		t.Fatal(err)
	}
	practiceReq.Header.Set("Content-Type", "application/json")
	if admin.csrf != "" {
		practiceReq.Header.Set("X-CSRF-Token", admin.csrf)
	}
	practiceRes, err := admin.http.Do(practiceReq)
	if err != nil {
		t.Fatal(err)
	}
	practiceBody, _ := io.ReadAll(practiceRes.Body)
	practiceRes.Body.Close()
	if practiceRes.StatusCode != http.StatusInternalServerError {
		t.Fatalf("practice 500: %d %s", practiceRes.StatusCode, practiceBody)
	}
	if ct := practiceRes.Header.Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("practice 500 Content-Type = %q", ct)
	}
	practice := resp{code: practiceRes.StatusCode, body: string(practiceBody)}
	_ = json.Unmarshal(practiceBody, &practice.json)
	assertProblem(t, practice, http.StatusInternalServerError, "internal", false)
	assertOpenAPIBody(t, "post", "/api/v1/matters", http.StatusInternalServerError, practiceRes.Header.Get("Content-Type"), practiceBody)
}

// TestPGF08SettingsAndTrustedKeysMatchOpenAPI validates live settings and trusted
// signing key lists against the compiled OpenAPI schemas.
func TestPGF08SettingsAndTrustedKeysMatchOpenAPI(t *testing.T) {
	_, srv := start(t, testDSN(t))
	admin := firstRun(t, srv.URL)
	settings := admin.must(http.StatusOK, "GET", "/api/v1/settings", nil)
	assertOpenAPIBody(t, "get", "/api/v1/settings", http.StatusOK, "application/json", []byte(settings.body))
	sawBool := false
	for _, row := range items(t, settings) {
		if row["type"] == "bool" {
			sawBool = true
			break
		}
	}
	if !sawBool {
		t.Fatalf("settings omitted type bool: %s", settings.body)
	}
	keys := admin.must(http.StatusOK, "GET", "/api/v1/trusted-signing-keys", nil)
	assertOpenAPIBody(t, "get", "/api/v1/trusted-signing-keys", http.StatusOK, "application/json", []byte(keys.body))
	if rows := items(t, keys); len(rows) == 0 || rows[0]["key_id"] == nil || rows[0]["key_id"] == "" {
		t.Fatalf("trusted keys omitted key_id: %s", keys.body)
	}
}

// TestPGF08DomainHandlersRejectBadPages checks module domain-handler lists refuse
// over-cap, non-positive, non-integer limits and invalid cursors.
func TestPGF08DomainHandlersRejectBadPages(t *testing.T) {
	_, srv := start(t, testDSN(t))
	admin := firstRun(t, srv.URL)
	ok := admin.must(http.StatusOK, "GET", "/api/v1/domain-handlers", nil)
	assertPageEnvelope(t, ok, 0)
	assertOpenAPIBody(t, "get", "/api/v1/domain-handlers", http.StatusOK, "application/json", []byte(ok.body))
	// The original contract issued decimal offsets. Follow the returned cursor
	// and check that replaying "1" still selects the second domain.
	const first = "/api/v1/domain-handlers?limit=1"
	path := first
	for _, want := range []struct {
		domain string
		next   any
	}{{"time", "1"}, {"trust", "2"}, {"calendar", nil}} {
		page := admin.must(http.StatusOK, "GET", path, nil)
		assertPageEnvelope(t, page, 1)
		if rows := items(t, page); len(rows) != 1 || rows[0]["domain"] != want.domain {
			t.Fatalf("%s: want just %s, got %s", path, want.domain, page.body)
		}
		next := page.json["page"].(map[string]any)["next_cursor"]
		if next != want.next {
			t.Fatalf("%s: want cursor %v, got %v", path, want.next, next)
		}
		if next != nil {
			path = first + "&cursor=" + next.(string)
		}
	}
	for _, path := range []string{
		"/api/v1/domain-handlers?limit=0",
		"/api/v1/domain-handlers?limit=-1",
		"/api/v1/domain-handlers?limit=201",
		"/api/v1/domain-handlers?limit=abc",
		"/api/v1/domain-handlers?cursor=not-a-cursor",
		"/api/v1/domain-handlers?cursor=-1",
	} {
		r := admin.do("GET", path, nil)
		if r.code != http.StatusBadRequest || r.json["code"] != "validation" {
			t.Fatalf("%s: want 400 validation, got %d %s", path, r.code, r.body)
		}
		assertOpenAPIBody(t, "get", "/api/v1/domain-handlers", http.StatusBadRequest, "application/problem+json", []byte(r.body))
	}
}

func TestPGF08WholePagesMatchOpenAPI(t *testing.T) {
	app, srv := start(t, testDSN(t))
	admin := firstRun(t, srv.URL)
	const types = "/api/v1/doc-tender/document-types"
	for _, path := range []string{
		types, "/api/v1/doc-tender/categories", "/api/v1/storage-backends",
		"/api/v1/calendar/accounts", "/api/v1/calendar/links", "/api/v1/calendar/deleted-events",
	} {
		t.Run(path, func(t *testing.T) {
			r := f08GetJSON(t, admin, path, "", http.StatusOK)
			assertPageEnvelope(t, r, 0)
			if r.json["page"].(map[string]any)["next_cursor"] != nil {
				t.Fatalf("whole list returned a cursor: %s", r.body)
			}
			rows := items(t, r)
			switch path {
			case types:
				if len(rows) != 0 {
					t.Fatalf("expected no document types: %s", r.body)
				}
			case "/api/v1/storage-backends":
				if len(rows) != 1 || rows[0]["default"] != true || rows[0]["settings"] == nil {
					t.Fatalf("missing default backend settings: %s", r.body)
				}
			}
			ignored := f08GetJSON(t, admin, path, "?limit=1&cursor=not-a-cursor", http.StatusOK)
			if ignored.body != r.body {
				t.Fatalf("whole list changed with pagination parameters: %s", ignored.body)
			}
		})
	}
	if _, err := app.Pool.Exec(`ALTER TABLE core.document_types RENAME TO document_types_f08_hidden`); err != nil {
		t.Fatal(err)
	}
	r := f08GetJSON(t, admin, types, "", http.StatusInternalServerError)
	if problem, _ := r.json["error"].(map[string]any); problem["code"] != "internal" {
		t.Fatalf("expected nested Doc Tender error: %s", r.body)
	}
}

func f08GetJSON(t *testing.T, c *client, path, query string, status int) resp {
	t.Helper()
	res, err := c.http.Get(c.base + path + query)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	ct := res.Header.Get("Content-Type")
	if res.StatusCode != status || ct != "application/json" {
		t.Fatalf("%s: got %d %s: %s", path, res.StatusCode, ct, body)
	}
	assertOpenAPIBody(t, "get", path, status, ct, body)
	r := resp{code: status, body: string(body)}
	if err := json.Unmarshal(body, &r.json); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestPGF08BillingHistoryPages(t *testing.T) {
	f := newFin(t)
	matter, _ := f.matter("History", "history@client.example", nil)
	agreement := str(t, f.staff.must(http.StatusCreated, "POST", "/api/v1/fee-agreements", map[string]any{
		"matter_id": matter, "fee_type": "hourly", "services_description": "Drafting",
	}).json, "id")
	f.staff.must(http.StatusOK, "PATCH", "/api/v1/fee-agreements/"+agreement, map[string]any{"status": "sent"})
	entry := f.timeEntry(matter, 2, 10000)
	expType := str(t, f.admin.must(http.StatusCreated, "POST", "/api/v1/expense-types", map[string]any{"name": "Filing"}).json, "id")
	expense := str(t, f.staff.must(http.StatusCreated, "POST", "/api/v1/expenses", map[string]any{
		"matter_id": matter, "incurred_on": "2026-02-01", "description": "Filing fee",
		"amount_cents": 7500, "expense_type_id": expType, "billable": true,
	}).json, "id")
	for _, path := range []string{"time-entries/" + entry, "expenses/" + expense} {
		f.atty.must(http.StatusOK, "PATCH", "/api/v1/"+path, map[string]any{"description": "Updated description"})
	}
	drafts := f.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": matter})
	invoice := str(t, items(t, drafts)[0], "id")
	f.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+invoice+"/approve", nil)
	for _, record := range []string{"fee-agreements/" + agreement, "time-entries/" + entry, "expenses/" + expense, "invoices/" + invoice} {
		path := "/api/v1/" + record + "/history"
		want := items(t, f.atty.must(http.StatusOK, "GET", path, nil))
		if len(want) < 2 {
			t.Fatalf("%s: need at least two audit entries, got %d", path, len(want))
		}
		query := "?limit=1"
		for i, row := range want {
			r := f.atty.must(http.StatusOK, "GET", path+query, nil)
			assertPageEnvelope(t, r, 1)
			if rows := items(t, r); len(rows) != 1 || rows[0]["id"] != row["id"] {
				t.Fatalf("%s page %d: want %v, got %s", path, i, row["id"], r.body)
			}
			if i+1 < len(want) {
				query = "?limit=1&cursor=" + str(t, r.json, "page", "next_cursor")
			} else if next := r.json["page"].(map[string]any)["next_cursor"]; next != nil {
				t.Fatalf("%s: final cursor = %v", path, next)
			}
		}
	}
}

// TestPGF08UnpagedListsMatchPublishedContract checks lists that conventions keep
// whole still agree with OpenAPI parameters and runtime.
func TestPGF08UnpagedListsMatchPublishedContract(t *testing.T) {
	_, srv := start(t, testDSN(t))
	admin := firstRun(t, srv.URL)
	for _, path := range []string{
		"/api/v1/settings",
		"/api/v1/users",
		"/api/v1/modules/banners",
		"/api/v1/editor/commands",
	} {
		r := admin.do("GET", path+"?limit=1", nil)
		if path == "/api/v1/editor/commands" && r.code != http.StatusOK {
			continue
		}
		if r.code != http.StatusOK {
			t.Fatalf("GET %s?limit=1: want 200, got %d: %s", path, r.code, r.body)
		}
		assertPageEnvelope(t, r, 0)
		all := admin.must(http.StatusOK, "GET", path, nil)
		if len(items(t, r)) != len(items(t, all)) {
			t.Fatalf("%s started cursor paging: limit=1 returned %d of %d", path, len(items(t, r)), len(items(t, all)))
		}
	}
}

// TestPGF08ErrorEnvelopesStayConsistent checks representative status codes and
// bodies on core, billing, practice, files, help and module-kit routes.
func TestPGF08ErrorEnvelopesStayConsistent(t *testing.T) {
	_, srv := start(t, testDSN(t))
	admin := firstRun(t, srv.URL)
	anon := newClient(t, srv.URL)

	assertProblem(t, anon.do("GET", "/api/v1/settings", nil), http.StatusUnauthorized, "unauthenticated", true)
	assertProblem(t, admin.do("GET", "/api/v1/matters/00000000-0000-7000-8000-000000000000", nil), http.StatusNotFound, "not_found", false)
	assertProblem(t, admin.do("GET", "/api/v1/no-such-f08-operation", nil), http.StatusNotFound, "not_found", true)
	assertProblem(t, admin.do("GET", "/api/v1/invoices?limit=0", nil), http.StatusBadRequest, "validation", false)
	assertProblem(t, admin.do("GET", "/api/v1/files?limit=-1", nil), http.StatusBadRequest, "validation", false)
	assertProblem(t, admin.do("GET", "/api/v1/help/topics?limit=0", nil), http.StatusBadRequest, "validation", false)

	api := modulekit.NewAPI("f08")
	api.Handle("GET", "/api/notes", "listNotes", "List notes", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[],"page":{"limit":1,"next_cursor":null}}`))
	})
	h := api.Handler()
	miss := httptestJSON(t, h, http.MethodGet, "/api/missing")
	if miss.code != http.StatusNotFound || miss.json["code"] != "unsupported_operation" {
		t.Fatalf("module kit routing miss: %d %s", miss.code, miss.body)
	}
	method := httptestJSON(t, h, http.MethodPost, "/api/notes")
	if method.code != http.StatusMethodNotAllowed {
		t.Fatalf("module kit wrong method: %d %s", method.code, method.body)
	}
}

func assertPageEnvelope(t *testing.T, r resp, wantLimit int) {
	t.Helper()
	if r.json["data"] == nil {
		t.Fatalf("data is null: %s", r.body)
	}
	if _, ok := r.json["data"].([]any); !ok {
		t.Fatalf("data is not an array: %s", r.body)
	}
	page, _ := r.json["page"].(map[string]any)
	if page == nil {
		t.Fatalf("missing page: %s", r.body)
	}
	limit, ok := page["limit"].(float64)
	if !ok || limit < 1 {
		t.Fatalf("page.limit missing or < 1: %s", r.body)
	}
	if wantLimit > 0 && int(limit) != wantLimit {
		t.Fatalf("page.limit = %v, want %d: %s", page["limit"], wantLimit, r.body)
	}
	if _, present := page["next_cursor"]; !present {
		t.Fatalf("next_cursor omitted: %s", r.body)
	}
	if page["next_cursor"] == "" {
		t.Fatalf("next_cursor is empty string: %s", r.body)
	}
}

func walkList(t *testing.T, c *client, path, query string, pageSize int, want []string) {
	t.Helper()
	seen := map[string]bool{}
	var got []string
	cursor := ""
	pages := 0
	for {
		q := path + "?"
		if query != "" {
			q += query + "&"
		}
		if cursor != "" {
			q += "cursor=" + cursor
		}
		r := c.must(http.StatusOK, "GET", strings.TrimSuffix(q, "?"), nil)
		assertPageEnvelope(t, r, pageSize)
		rows := items(t, r)
		if pages == 0 && len(rows) == 0 {
			t.Fatalf("%s first page empty", path)
		}
		for _, row := range rows {
			id, _ := row["id"].(string)
			if id == "" {
				t.Fatalf("%s row missing id: %v", path, row)
			}
			if seen[id] {
				t.Fatalf("%s duplicated %s", path, id)
			}
			seen[id] = true
			got = append(got, id)
		}
		pages++
		next := r.json["page"].(map[string]any)["next_cursor"]
		if next == nil {
			if len(rows) > pageSize {
				t.Fatalf("%s last page longer than limit", path)
			}
			break
		}
		s, ok := next.(string)
		if !ok || s == "" {
			t.Fatalf("%s next_cursor: %v", path, next)
		}
		if len(rows) != pageSize {
			t.Fatalf("%s middle/first page size %d, want %d", path, len(rows), pageSize)
		}
		cursor = s
		if pages > 20 {
			t.Fatalf("%s did not finish paging", path)
		}
	}
	if pages < 3 {
		t.Fatalf("%s walked %d pages, want first/middle/final", path, pages)
	}
	if want != nil {
		if len(got) != len(want) {
			t.Fatalf("%s got %d ids, want %d (%v vs %v)", path, len(got), len(want), got, want)
		}
		for _, id := range want {
			if !seen[id] {
				t.Fatalf("%s skipped %s", path, id)
			}
		}
	}
}

func assertProblem(t *testing.T, r resp, status int, code string, wantStatusField bool) {
	t.Helper()
	if r.code != status {
		t.Fatalf("status %d, want %d: %s", r.code, status, r.body)
	}
	if r.json["code"] != code || r.json["message"] == nil || r.json["message"] == "" {
		t.Fatalf("problem body: %s", r.body)
	}
	_, hasStatus := r.json["status"]
	if wantStatusField && !hasStatus {
		t.Fatalf("core problem omitted status: %s", r.body)
	}
}

type kitResp struct {
	code int
	body string
	json map[string]any
}

func httptestJSON(t *testing.T, h http.Handler, method, path string) kitResp {
	t.Helper()
	req, err := http.NewRequest(method, path, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	out := kitResp{code: rec.Code, body: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &out.json)
	return out
}
