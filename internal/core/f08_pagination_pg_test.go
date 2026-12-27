package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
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
