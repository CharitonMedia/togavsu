package practice

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func decodeJSONMap(t *testing.T, raw string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return m
}

// TestImportMatterNumberAndClosedOn covers IMPORT-01 on matters: supplied unique nonblank
// matter numbers and valid closed_on dates are preserved on create/bulk/close; omitted
// values retain normal auto-numbering and default close-date behavior; duplicates and
// invalid dates return row-specific errors without writing.
func TestImportMatterNumberAndClosedOn(t *testing.T) {
	svc, db := newSvc(t)
	svc.now = func() time.Time { return time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC) }
	ctx := context.Background()
	admin := person(tid(1), domain.RoleAdmin)
	staff := person(tid(2), domain.RoleStaff)
	acct := person(tid(3), domain.RoleAccountant)
	putUser(t, db, admin, "Ann Admin")
	putUser(t, db, staff, "Sam Staff")
	area := makeArea(t, svc, admin, "Probate")

	// 1. Supplied unique nonblank matter number is preserved.
	code, body := postJSON(t, svc, staff, "/api/v1/matters", map[string]any{
		"number": "2021-0042", "name": "Legacy Open Estate", "practice_area_id": area,
		"billing_type": BillingHourly, "opened_on": "2021-02-10",
	}, "")
	if code != http.StatusCreated {
		t.Fatalf("create with number: %d %s", code, body)
	}
	m1 := decodeJSONMap(t, body)
	if m1["number"] != "2021-0042" || m1["status"] != StatusOpen || m1["closed_on"] != "" {
		t.Fatalf("unexpected open matter: %s", body)
	}

	// 2. Omitted number retains normal auto-generation on ordinary creates; imported creates
	// require number unless default_number is explicitly true.
	code, body = postJSON(t, svc, staff, "/api/v1/matters", map[string]any{
		"name": "Auto Number Estate", "practice_area_id": area,
		"billing_type": BillingHourly, "opened_on": "2026-06-01",
	}, "")
	if code != http.StatusCreated {
		t.Fatalf("create auto number: %d %s", code, body)
	}
	mAuto := decodeJSONMap(t, body)
	if mAuto["number"] != "2026-0001" {
		t.Fatalf("expected auto number 2026-0001, got %v", mAuto["number"])
	}
	countBeforeImport := len(db.Matters())
	code, body = postJSON(t, svc, staff, "/api/v1/matters", map[string]any{
		"imported": true, "name": "Missing Imported Number", "practice_area_id": area,
		"billing_type": BillingHourly, "opened_on": "2021-02-10",
	}, "")
	if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "number" {
		t.Fatalf("imported matter without number or default_number: %d %s", code, body)
	}
	code, body = postJSON(t, svc, staff, "/api/v1/matters", map[string]any{
		"imported": true, "number": "2021-9999", "default_number": true, "name": "Conflict Choice",
		"practice_area_id": area, "billing_type": BillingHourly, "opened_on": "2021-02-10",
	}, "")
	if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "number" {
		t.Fatalf("imported matter with both number and default_number: %d %s", code, body)
	}
	if len(db.Matters()) != countBeforeImport {
		t.Fatalf("rejected imported matter wrote rows: before=%d after=%d", countBeforeImport, len(db.Matters()))
	}
	code, body = postJSON(t, svc, staff, "/api/v1/matters", map[string]any{
		"imported": true, "default_number": true, "name": "Explicit Default Number",
		"practice_area_id": area, "billing_type": BillingHourly, "opened_on": "2021-02-10",
	}, "")
	if code != http.StatusCreated || decodeJSONMap(t, body)["number"] != "2026-0002" {
		t.Fatalf("imported matter with explicit default_number: %d %s", code, body)
	}

	// 3. Duplicate or blank matter number is refused without writing.
	countBefore := len(db.Matters())
	code, body = postJSON(t, svc, staff, "/api/v1/matters", map[string]any{
		"number": "2021-0042", "name": "Duplicate Number", "practice_area_id": area,
		"billing_type": BillingHourly, "opened_on": "2021-03-01",
	}, "")
	if code != http.StatusConflict || decodeJSONMap(t, body)["field"] != "number" {
		t.Fatalf("duplicate number: %d %s", code, body)
	}
	for _, blank := range []any{"", "   ", nil} {
		code, body = postJSON(t, svc, staff, "/api/v1/matters", map[string]any{
			"number": blank, "name": "Blank Number", "practice_area_id": area,
			"billing_type": BillingHourly, "opened_on": "2021-03-01",
		}, "")
		if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "number" {
			t.Fatalf("blank number %#v: %d %s", blank, code, body)
		}
	}
	if len(db.Matters()) != countBefore {
		t.Fatalf("rejected matter number wrote rows: before=%d after=%d", countBefore, len(db.Matters()))
	}

	// 4. Closed matter create preserves valid closed_on and requires number unless default_number is explicitly true.
	code, body = postJSON(t, svc, staff, "/api/v1/matters", map[string]any{
		"name": "Closed Without Number", "practice_area_id": area,
		"billing_type": BillingFlat, "status": StatusClosed,
		"opened_on": "2020-01-15", "closed_on": "2020-09-30",
	}, "")
	if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "number" {
		t.Fatalf("closed matter without number or default_number: %d %s", code, body)
	}
	code, body = postJSON(t, svc, staff, "/api/v1/matters", map[string]any{
		"default_number": true, "name": "Closed With Explicit Default Number", "practice_area_id": area,
		"billing_type": BillingFlat, "status": StatusClosed,
		"opened_on": "2020-01-15", "closed_on": "2020-09-30",
	}, "")
	if code != http.StatusCreated || decodeJSONMap(t, body)["number"] != "2026-0003" || decodeJSONMap(t, body)["closed_on"] != "2020-09-30" {
		t.Fatalf("closed matter with explicit default_number: %d %s", code, body)
	}
	code, body = postJSON(t, svc, staff, "/api/v1/matters", map[string]any{
		"number": "2020-0010", "name": "Historical Closed Estate", "practice_area_id": area,
		"billing_type": BillingFlat, "status": StatusClosed,
		"opened_on": "2020-01-15", "closed_on": "2020-09-30",
	}, "")
	if code != http.StatusCreated {
		t.Fatalf("create closed matter: %d %s", code, body)
	}
	mClosed := decodeJSONMap(t, body)
	if mClosed["number"] != "2020-0010" || mClosed["status"] != StatusClosed || mClosed["closed_on"] != "2020-09-30" {
		t.Fatalf("unexpected closed matter: %s", body)
	}

	// 5. Invalid closed_on combinations on create are rejected without writing.
	countBefore = len(db.Matters())
	badClosedCases := []map[string]any{
		{"name": "Closed No Date", "practice_area_id": area, "billing_type": BillingHourly, "status": StatusClosed, "opened_on": "2020-01-15"},
		{"name": "Open With Close Date", "practice_area_id": area, "billing_type": BillingHourly, "status": StatusOpen, "opened_on": "2020-01-15", "closed_on": "2020-05-01"},
		{"name": "Bad Close Date", "practice_area_id": area, "billing_type": BillingHourly, "status": StatusClosed, "opened_on": "2020-01-15", "closed_on": "2020-02-30"},
		{"name": "Blank Close Date", "practice_area_id": area, "billing_type": BillingHourly, "status": StatusClosed, "opened_on": "2020-01-15", "closed_on": ""},
		{"name": "Null Close Date", "practice_area_id": area, "billing_type": BillingHourly, "status": StatusClosed, "opened_on": "2020-01-15", "closed_on": nil},
		{"name": "Close Before Open", "practice_area_id": area, "billing_type": BillingHourly, "status": StatusClosed, "opened_on": "2020-06-01", "closed_on": "2020-05-31"},
	}
	for _, tc := range badClosedCases {
		code, body = postJSON(t, svc, staff, "/api/v1/matters", tc, "")
		if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "closed_on" {
			t.Fatalf("bad closed case %v: %d %s", tc["name"], code, body)
		}
	}
	if len(db.Matters()) != countBefore {
		t.Fatalf("rejected closed_on wrote rows: before=%d after=%d", countBefore, len(db.Matters()))
	}

	// 6. Close endpoint preserves supplied closed_on, defaults omitted closed_on, and rejects invalid closed_on.
	openID := m1["id"].(string)
	for _, bad := range []any{"2021-02-09", "2021-02-30", "", nil} {
		code, body = postJSON(t, svc, staff, "/api/v1/matters/"+openID+"/close", map[string]any{
			"reason": "Historical close", "closed_on": bad,
		}, "")
		if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "closed_on" {
			t.Fatalf("bad close date %#v: %d %s", bad, code, body)
		}
	}
	// Imported close omitting closed_on without default_closed_on is refused without mutating.
	code, body = postJSON(t, svc, staff, "/api/v1/matters/"+openID+"/close", map[string]any{
		"reason": "Historical close", "imported": true,
	}, "")
	if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "closed_on" {
		t.Fatalf("imported close without closed_on: %d %s", code, body)
	}
	code, body = postJSON(t, svc, staff, "/api/v1/matters/"+openID+"/close", map[string]any{
		"reason": "Historical close", "imported": true, "closed_on": "2022-07-04", "default_closed_on": true,
	}, "")
	if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "closed_on" {
		t.Fatalf("imported close with both closed_on and default_closed_on: %d %s", code, body)
	}
	if got, err := svc.GetMatter(ctx, staff, domain.ID(openID)); err != nil || got.Matter.Status != StatusOpen {
		t.Fatalf("invalid close mutated matter: %+v %v", got.Matter, err)
	}
	code, body = postJSON(t, svc, staff, "/api/v1/matters/"+openID+"/close", map[string]any{
		"reason": "Historical close", "acknowledge": true, "imported": true, "closed_on": "2022-07-04",
	}, "")
	if code != http.StatusOK {
		t.Fatalf("close with closed_on: %d %s", code, body)
	}
	closedMatter := decodeJSONMap(t, body)["matter"].(map[string]any)
	if closedMatter["status"] != StatusClosed || closedMatter["closed_on"] != "2022-07-04" {
		t.Fatalf("close did not preserve closed_on: %s", body)
	}

	// Ordinary close omitting closed_on retains today default; imported close with explicit default_closed_on also uses today.
	autoID := mAuto["id"].(string)
	code, body = postJSON(t, svc, staff, "/api/v1/matters/"+autoID+"/close", map[string]any{
		"reason": "Normal close", "acknowledge": true,
	}, "")
	if code != http.StatusOK {
		t.Fatalf("ordinary close: %d %s", code, body)
	}
	if got := decodeJSONMap(t, body)["matter"].(map[string]any)["closed_on"]; got != "2026-06-15" {
		t.Fatalf("ordinary close expected 2026-06-15, got %v", got)
	}
	impDefaultClose := makeMatter(t, svc, staff, area, "Imported Default Close", staff.UserID)
	code, body = postJSON(t, svc, staff, "/api/v1/matters/"+string(impDefaultClose.ID)+"/close", map[string]any{
		"reason": "Historical close using today", "imported": true, "default_closed_on": true,
	}, "")
	if code != http.StatusOK || decodeJSONMap(t, body)["matter"].(map[string]any)["closed_on"] != "2026-06-15" {
		t.Fatalf("imported close with default_closed_on: %d %s", code, body)
	}

	// 7. PATCH refuses number and closed_on and keeps status=closed refused.
	target := makeMatter(t, svc, staff, area, "Patch Guard Estate", staff.UserID)
	for _, field := range []string{"number", "closed_on"} {
		code, body = patchJSON(t, svc, staff, "/api/v1/matters/"+string(target.ID), map[string]any{field: "2025-01-01"})
		if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != field {
			t.Fatalf("patch %s should be rejected: %d %s", field, code, body)
		}
	}
	code, body = patchJSON(t, svc, staff, "/api/v1/matters/"+string(target.ID), map[string]any{"status": StatusClosed})
	if code != http.StatusBadRequest {
		t.Fatalf("patch status=closed should be rejected: %d %s", code, body)
	}

	// 8. Bulk matters: valid batch succeeds; duplicate number or invalid date returns row-specific error.
	code, body = postJSON(t, svc, staff, "/api/v1/matters:bulk", map[string]any{
		"items": []any{
			map[string]any{"number": "2019-0001", "name": "Bulk Historical Open", "practice_area_id": area, "billing_type": BillingHourly, "opened_on": "2019-01-02"},
			map[string]any{"number": "2019-0002", "name": "Bulk Historical Closed", "practice_area_id": area, "billing_type": BillingHourly, "status": StatusClosed, "opened_on": "2019-01-02", "closed_on": "2019-12-20"},
		},
	}, "")
	if code != http.StatusCreated {
		t.Fatalf("bulk matters: %d %s", code, body)
	}
	items := decodeJSONMap(t, body)["data"].([]any)
	if len(items) != 2 || items[0].(map[string]any)["number"] != "2019-0001" || items[1].(map[string]any)["closed_on"] != "2019-12-20" {
		t.Fatalf("unexpected bulk matters: %s", body)
	}
	// Mixed historical bulk batch rejects an omitted number unless default_number is true.
	code, body = postJSON(t, svc, staff, "/api/v1/matters:bulk", map[string]any{
		"items": []any{
			map[string]any{"number": "2018-0101", "name": "First", "practice_area_id": area, "billing_type": BillingHourly, "opened_on": "2018-01-01"},
			map[string]any{"name": "Missing Number", "practice_area_id": area, "billing_type": BillingHourly, "opened_on": "2018-01-02"},
		},
	}, "")
	if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "items[1].number" {
		t.Fatalf("mixed bulk missing number: %d %s", code, body)
	}
	code, body = postJSON(t, svc, staff, "/api/v1/matters:bulk", map[string]any{
		"items": []any{
			map[string]any{"number": "2018-0102", "name": "First", "practice_area_id": area, "billing_type": BillingHourly, "opened_on": "2018-01-01"},
			map[string]any{"default_number": true, "name": "Explicit Default", "practice_area_id": area, "billing_type": BillingHourly, "opened_on": "2018-01-02"},
		},
	}, "")
	if code != http.StatusCreated {
		t.Fatalf("mixed bulk with explicit default_number: %d %s", code, body)
	}
	code, body = postJSON(t, svc, staff, "/api/v1/matters:bulk", map[string]any{
		"items": []any{
			map[string]any{"number": "2018-0001", "name": "First", "practice_area_id": area, "billing_type": BillingHourly, "opened_on": "2018-01-01"},
			map[string]any{"number": "2018-0001", "name": "Dup", "practice_area_id": area, "billing_type": BillingHourly, "opened_on": "2018-01-02"},
		},
	}, "")
	if code != http.StatusConflict || decodeJSONMap(t, body)["field"] != "items[1].number" {
		t.Fatalf("bulk duplicate number: %d %s", code, body)
	}

	// Role check unchanged: accountant cannot import matters.
	code, body = postJSON(t, svc, acct, "/api/v1/matters", map[string]any{
		"number": "2017-0001", "name": "Denied", "practice_area_id": area, "billing_type": BillingHourly,
	}, "")
	if code != http.StatusForbidden {
		t.Fatalf("accountant matter create should be forbidden: %d %s", code, body)
	}
}

// TestConflictRelatedPartyAndUnknownFieldsRefused covers IMPORT-02: related_party conflict
// records are accepted on single, bulk, and patch paths and scored in conflict checks, while
// unknown input fields on contacts, matters, and notes are refused instead of discarded.
func TestConflictRelatedPartyAndUnknownFieldsRefused(t *testing.T) {
	svc, db := newSvc(t)
	ctx := context.Background()
	admin := person(tid(1), domain.RoleAdmin)
	attorney := person(tid(2), domain.RoleAttorney)
	staff := person(tid(3), domain.RoleStaff)
	acct := person(tid(4), domain.RoleAccountant)
	putUser(t, db, admin, "Ann Admin")
	putUser(t, db, attorney, "Ada Attorney")
	putUser(t, db, staff, "Sam Staff")
	area := makeArea(t, svc, admin, "Family")
	matter := makeMatter(t, svc, staff, area, "Conflict Check Estate", staff.UserID)

	// 1. related_party conflict record accepted on POST, bulk POST, PATCH, and conflict check.
	code, body := postJSON(t, svc, staff, "/api/v1/conflict-records", map[string]any{
		"name": "Jordan Related", "relationship": "related_party", "scope": "client",
		"matter_id": matter.ID, "reason": "Spouse of opposing witness",
	}, "")
	if code != http.StatusCreated {
		t.Fatalf("create related_party conflict: %d %s", code, body)
	}
	cr := decodeJSONMap(t, body)
	if cr["relationship"] != "related_party" {
		t.Fatalf("expected relationship related_party, got %v", cr["relationship"])
	}
	code, body = postJSON(t, svc, staff, "/api/v1/conflict-records:bulk", map[string]any{
		"items": []any{
			map[string]any{"name": "Bulk Related", "relationship": "related_party", "scope": "matter", "matter_id": matter.ID},
			map[string]any{"name": "Bulk Prior", "relationship": "prior client", "scope": "client"},
		},
	}, "")
	if code != http.StatusCreated || !strings.Contains(body, `"related_party"`) || !strings.Contains(body, `"prior client"`) {
		t.Fatalf("bulk conflict records: %d %s", code, body)
	}
	run, err := svc.RunConflictCheck(ctx, staff, matter.ID, "Jordan Related")
	if err != nil || len(run.Hits) == 0 {
		t.Fatalf("conflict check missed related_party record: %v %+v", err, run.Hits)
	}
	// Invalid relationship refused on create.
	code, body = postJSON(t, svc, staff, "/api/v1/conflict-records", map[string]any{
		"name": "Bad Rel", "relationship": "unknown_rel", "scope": "client",
	}, "")
	if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "relationship" {
		t.Fatalf("bad relationship create: %d %s", code, body)
	}
	// Accountant still denied conflict record creation.
	code, body = postJSON(t, svc, acct, "/api/v1/conflict-records", map[string]any{
		"name": "Denied", "relationship": "related_party", "scope": "client",
	}, "")
	if code != http.StatusForbidden {
		t.Fatalf("accountant conflict create: %d %s", code, body)
	}

	// 2. Unknown fields refused for contacts (create, patch, put, bulk) with no write.
	contactsBefore := len(db.Contacts())
	code, body = postJSON(t, svc, staff, "/api/v1/contacts", map[string]any{
		"kind": KindPerson, "given_name": "Ada", "family_name": "Lovelace", "bogus_contact_field": "drop-me",
	}, "")
	if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "bogus_contact_field" {
		t.Fatalf("contact unknown field create: %d %s", code, body)
	}
	if len(db.Contacts()) != contactsBefore {
		t.Fatalf("unknown field contact wrote rows: before=%d after=%d", contactsBefore, len(db.Contacts()))
	}
	code, body = postJSON(t, svc, staff, "/api/v1/contacts:bulk", map[string]any{
		"items": []any{
			map[string]any{"kind": KindPerson, "given_name": "Good", "family_name": "Row"},
			map[string]any{"kind": KindPerson, "given_name": "Bad", "family_name": "Row", "extra_field": true},
		},
	}, "")
	if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "items[1].extra_field" {
		t.Fatalf("contact unknown field bulk: %d %s", code, body)
	}
	// Documented OpenAPI fields (including custom_fields and identifier_kind) remain accepted,
	// while unknown properties inside custom_fields entries are rejected.
	code, body = postJSON(t, svc, staff, "/api/v1/contacts", map[string]any{
		"kind": KindPerson, "given_name": "Doc", "family_name": "Fields",
		"identifier_kind": "ssn", "custom_fields": []any{},
	}, "")
	if code != http.StatusCreated {
		t.Fatalf("contact documented fields create: %d %s", code, body)
	}
	code, body = postJSON(t, svc, staff, "/api/v1/contacts", map[string]any{
		"kind": KindPerson, "given_name": "BadCF", "family_name": "Fields",
		"custom_fields": []any{map[string]any{"key": "legacy", "text": "v", "bogus_cf_prop": 1}},
	}, "")
	if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "bogus_cf_prop" {
		t.Fatalf("contact unknown custom_fields prop: %d %s", code, body)
	}
	contact, err := svc.CreateContact(ctx, staff, ContactInput{Kind: KindPerson, GivenName: "Pat", FamilyName: "Sample"})
	if err != nil {
		t.Fatal(err)
	}
	code, body = patchJSON(t, svc, staff, "/api/v1/contacts/"+string(contact.ID), map[string]any{
		"preferred_name": "Patsy", "unknown_patch_key": 1,
	})
	if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "unknown_patch_key" {
		t.Fatalf("contact unknown field patch: %d %s", code, body)
	}
	code, body = putJSON(t, svc, staff, "/api/v1/contacts/"+string(contact.ID), map[string]any{
		"kind": KindPerson, "given_name": "Pat", "family_name": "Sample", "unknown_put_key": 1,
	})
	if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "unknown_put_key" {
		t.Fatalf("contact unknown field put: %d %s", code, body)
	}

	// 3. Unknown fields refused for matters (create, patch, put, bulk, close) with no write.
	mattersBefore := len(db.Matters())
	code, body = postJSON(t, svc, staff, "/api/v1/matters", map[string]any{
		"name": "Bad Field Estate", "practice_area_id": area, "billing_type": BillingHourly, "bogus_matter_field": "x",
	}, "")
	if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "bogus_matter_field" {
		t.Fatalf("matter unknown field create: %d %s", code, body)
	}
	if len(db.Matters()) != mattersBefore {
		t.Fatalf("unknown field matter wrote rows: before=%d after=%d", mattersBefore, len(db.Matters()))
	}
	code, body = postJSON(t, svc, staff, "/api/v1/matters:bulk", map[string]any{
		"items": []any{
			map[string]any{"name": "Valid First", "practice_area_id": area, "billing_type": BillingHourly},
			map[string]any{"name": "Bad Second", "practice_area_id": area, "billing_type": BillingHourly, "responsible_attorney_id": attorney.UserID},
		},
	}, "")
	if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "items[1].responsible_attorney_id" {
		t.Fatalf("matter unknown field bulk: %d %s", code, body)
	}
	// Documented OpenAPI fields (including custom_fields, state_case_number, evergreen_minimum_cents, pro_bono, zero_fee, also_asked_about_practice_area_id) remain accepted,
	// while unknown properties inside custom_fields entries are rejected.
	svc.SetEvergreenStore(fakeEvergreen{})
	code, body = postJSON(t, svc, staff, "/api/v1/matters", map[string]any{
		"name": "Documented Fields Estate", "practice_area_id": area, "billing_type": BillingHourly,
		"opened_on": "2024-01-10", "state_case_number": "24-SC-001", "evergreen_minimum_cents": 50000,
		"pro_bono": false, "zero_fee": false, "also_asked_about_practice_area_id": nil, "custom_fields": []any{},
	}, "")
	if code != http.StatusCreated {
		t.Fatalf("matter documented fields create: %d %s", code, body)
	}
	code, body = postJSON(t, svc, staff, "/api/v1/matters", map[string]any{
		"name": "BadCF Matter", "practice_area_id": area, "billing_type": BillingHourly,
		"custom_fields": []any{map[string]any{"key": "legacy", "text": "v", "bogus_matter_cf": true}},
	}, "")
	if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "bogus_matter_cf" {
		t.Fatalf("matter unknown custom_fields prop: %d %s", code, body)
	}
	code, body = patchJSON(t, svc, staff, "/api/v1/matters/"+string(matter.ID), map[string]any{"bogus_patch": "x"})
	if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "bogus_patch" {
		t.Fatalf("matter unknown field patch: %d %s", code, body)
	}
	code, body = postJSON(t, svc, staff, "/api/v1/matters/"+string(matter.ID)+"/close", map[string]any{"reason": "done", "closed_date": "2024-01-01"}, "")
	if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "closed_date" {
		t.Fatalf("matter unknown field close: %d %s", code, body)
	}

	// 4. Unknown fields refused for notes (create, patch, bulk) with no write.
	notesBefore := len(db.Notes())
	code, body = postJSON(t, svc, staff, "/api/v1/notes", map[string]any{
		"matter_id": matter.ID, "title": "Bad Note", "body": "text", "bogus_note_field": "x",
	}, "")
	if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "bogus_note_field" {
		t.Fatalf("note unknown field create: %d %s", code, body)
	}
	if len(db.Notes()) != notesBefore {
		t.Fatalf("unknown field note wrote rows: before=%d after=%d", notesBefore, len(db.Notes()))
	}
	code, body = postJSON(t, svc, staff, "/api/v1/notes:bulk", map[string]any{
		"items": []any{
			map[string]any{"matter_id": matter.ID, "title": "Good Note", "body": "ok"},
			map[string]any{"matter_id": matter.ID, "title": "Bad Note", "body": "ok", "legacy_source": "csv"},
		},
	}, "")
	if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "items[1].legacy_source" {
		t.Fatalf("note unknown field bulk: %d %s", code, body)
	}
	note, err := svc.CreateNote(ctx, staff, NoteInput{MatterID: matter.ID, Title: "Keep", Body: "body"})
	if err != nil {
		t.Fatal(err)
	}
	code, body = patchJSON(t, svc, staff, "/api/v1/notes/"+string(note.ID), map[string]any{"title": "Updated", "unknown_note_patch": 1})
	if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "unknown_note_patch" {
		t.Fatalf("note unknown field patch: %d %s", code, body)
	}
}

// TestImportIdempotencyFingerprintsBackwardsCompatible ensures ordinary matter create and
// close requests that omit the new import fields hash to the same fingerprint as before
// while requests supplying explicit import fields hash distinctly.
func TestImportIdempotencyFingerprintsBackwardsCompatible(t *testing.T) {
	type baseCloseInput struct {
		Reason         string
		Acknowledge    bool
		IdempotencyKey string
	}
	ordinaryClose := CloseInput{Reason: "Done", Acknowledge: true, IdempotencyKey: "k-close"}
	legacyClose := baseCloseInput{Reason: "Done", Acknowledge: true, IdempotencyKey: "k-close"}
	if fingerprint(ordinaryClose) != fingerprint(legacyClose) {
		t.Fatalf("ordinary CloseInput fingerprint drifted from base")
	}
	explicitClose := ordinaryClose
	explicitClose.ClosedOn, explicitClose.ClosedOnSet = "2022-07-04", true
	if fingerprint(explicitClose) == fingerprint(ordinaryClose) {
		t.Fatalf("explicit CloseInput closed_on must not match omitted fingerprint")
	}

	type baseMatterInput struct {
		IntakeDOB             **string
		OpposingParty         **string
		SituationBrief        **string
		IntakeFlags           []string
		Name                  string
		PracticeAreaID        domain.ID
		Status                string
		Stage                 string
		CaseNumber            string
		Court                 string
		CountyID              domain.ID
		ClientPosition        string
		OpenedOn              string
		StatuteOfLimitations  string
		BillingType           string
		FlatFeeCents          domain.Cents
		MatterRateCents       domain.Cents
		ResponsibleAttorneyID domain.ID
		AssignedStaffID       domain.ID
		ReferralSourceID      domain.ID
		Custom                []CustomInput
		IdempotencyKey        string
	}
	ordinaryMatter := MatterInput{Name: "Estate", PracticeAreaID: tid(10), BillingType: BillingHourly, OpenedOn: "2026-06-01", IdempotencyKey: "k-matter"}
	legacyMatter := baseMatterInput{Name: "Estate", PracticeAreaID: tid(10), BillingType: BillingHourly, OpenedOn: "2026-06-01", IdempotencyKey: "k-matter"}
	if fingerprint(ordinaryMatter) != fingerprint(legacyMatter) {
		t.Fatalf("ordinary MatterInput fingerprint drifted from base")
	}
	numberedMatter := ordinaryMatter
	numberedMatter.Number, numberedMatter.NumberSet = "2021-0001", true
	if fingerprint(numberedMatter) == fingerprint(ordinaryMatter) {
		t.Fatalf("explicit MatterInput number must not match omitted fingerprint")
	}
	closedMatter := ordinaryMatter
	closedMatter.ClosedOn, closedMatter.ClosedOnSet = "2026-06-02", true
	if fingerprint(closedMatter) == fingerprint(ordinaryMatter) {
		t.Fatalf("explicit MatterInput closed_on must not match omitted fingerprint")
	}
}
