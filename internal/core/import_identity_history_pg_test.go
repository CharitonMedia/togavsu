package core

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// TestImportIdentityHistoryOnCore covers IMPORT-01 and IMPORT-02 end-to-end against
// Postgres: payment received_on, unique matter numbers and closed_on for closed matters,
// related_party conflict records, strict unknown-field refusal on contacts/matters/notes,
// transactional rollback on bad bulk rows, and preserved role checks.
func TestImportIdentityHistoryOnCore(t *testing.T) {
	ctx := context.Background()
	app, srv := start(t, testDSN(t))
	admin := firstRun(t, srv.URL)
	staff, _ := enrollUser(t, app, srv.URL, admin, "Sam", "sam.import@firm.example", "staff")
	acct, _ := enrollUser(t, app, srv.URL, admin, "Ace", "ace.import@firm.example", "accountant")
	area := str(t, admin.must(http.StatusCreated, "POST", "/api/v1/practice-areas", map[string]any{
		"name": "Probate", "stages": []string{"Open"},
	}).json, "id")

	// IMPORT-01: matters preserve supplied unique number and valid closed_on in API and SQL projection.
	bulkMatters := staff.must(http.StatusCreated, "POST", "/api/v1/matters:bulk", map[string]any{
		"items": []any{
			map[string]any{
				"number": "2022-0101", "name": "Historical Open Matter", "practice_area_id": area,
				"billing_type": "hourly", "opened_on": "2022-03-01",
			},
			map[string]any{
				"number": "2022-0102", "name": "Historical Closed Matter", "practice_area_id": area,
				"billing_type": "flat", "status": "closed", "opened_on": "2022-03-01",
				"closed_on": "2022-11-18",
			},
		},
	})
	mRows := bulkMatters.json["data"].([]any)
	openID := mRows[0].(map[string]any)["id"].(string)
	closedID := mRows[1].(map[string]any)["id"].(string)
	if mRows[0].(map[string]any)["number"] != "2022-0101" || mRows[1].(map[string]any)["number"] != "2022-0102" || mRows[1].(map[string]any)["closed_on"] != "2022-11-18" {
		t.Fatalf("bulk matters did not preserve identifiers/closed_on: %s", bulkMatters.body)
	}
	var sqlNum, sqlStatus, sqlClosed string
	if err := app.Pool.QueryRowContext(ctx, `SELECT number, status, closed_on FROM core.matters WHERE id = $1`, closedID).Scan(&sqlNum, &sqlStatus, &sqlClosed); err != nil {
		t.Fatalf("projected closed matter: %v", err)
	}
	if sqlNum != "2022-0102" || sqlStatus != "closed" || sqlClosed != "2022-11-18" {
		t.Fatalf("unexpected projected closed matter: num=%q status=%q closed=%q", sqlNum, sqlStatus, sqlClosed)
	}

	// Duplicate matter number or omitted number in a historical bulk rolls back the whole batch in Postgres.
	missingNumBatch := staff.do("POST", "/api/v1/matters:bulk", map[string]any{
		"items": []any{
			map[string]any{"number": "2022-0998", "name": "Should Roll Back Missing", "practice_area_id": area, "billing_type": "hourly", "opened_on": "2022-04-01"},
			map[string]any{"name": "Omitted Number", "practice_area_id": area, "billing_type": "hourly", "opened_on": "2022-04-02"},
		},
	})
	if missingNumBatch.code != http.StatusBadRequest || !strings.Contains(missingNumBatch.body, "items[1].number") {
		t.Fatalf("missing number in historical matter bulk: %d %s", missingNumBatch.code, missingNumBatch.body)
	}
	dupBatch := staff.do("POST", "/api/v1/matters:bulk", map[string]any{
		"items": []any{
			map[string]any{"number": "2022-0999", "name": "Should Roll Back", "practice_area_id": area, "billing_type": "hourly", "opened_on": "2022-04-01"},
			map[string]any{"number": "2022-0101", "name": "Collides With Existing", "practice_area_id": area, "billing_type": "hourly", "opened_on": "2022-04-02"},
		},
	})
	if dupBatch.code != http.StatusConflict || !strings.Contains(dupBatch.body, "items[1].number") {
		t.Fatalf("duplicate matter bulk: %d %s", dupBatch.code, dupBatch.body)
	}
	var rolledCount int
	if err := app.Pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM core.matters WHERE number IN ('2022-0998', '2022-0999')`).Scan(&rolledCount); err != nil || rolledCount != 0 {
		t.Fatalf("rolled-back matter remained in Postgres: count=%d err=%v", rolledCount, err)
	}

	// Close endpoint preserves explicit closed_on.
	closedResp := staff.must(http.StatusOK, "POST", "/api/v1/matters/"+openID+"/close", map[string]any{
		"reason": "Archived closing", "acknowledge": true, "closed_on": "2023-05-10",
	})
	if closedResp.json["matter"].(map[string]any)["closed_on"] != "2023-05-10" {
		t.Fatalf("close did not preserve closed_on: %s", closedResp.body)
	}

	// IMPORT-01: payments preserve supplied received_on and reject bad bulk rows atomically.
	contactID := str(t, staff.must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{
		"kind": "person", "given_name": "Payer", "family_name": "History",
	}).json, "id")
	staff.must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{
		"matter_id": openID, "contact_id": contactID, "role": "client", "primary": true,
	})
	pay := staff.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{
		"contact_id": contactID, "matter_id": openID, "amount_cents": 250_00,
		"destination": "operating", "method": "check", "reference_number": "CHK-2023",
		"received_on": "2023-02-14",
	})
	if pay.json["received_on"] != "2023-02-14" {
		t.Fatalf("payment did not preserve received_on: %s", pay.body)
	}
	badPayBatch := staff.do("POST", "/api/v1/payments:bulk", map[string]any{
		"items": []any{
			map[string]any{
				"contact_id": contactID, "matter_id": openID, "amount_cents": 100_00,
				"destination": "operating", "method": "cash", "reference_number": "ROLLBACK-PAY",
				"received_on": "2023-02-15",
			},
			map[string]any{
				"contact_id": contactID, "matter_id": openID, "amount_cents": 100_00,
				"destination": "operating", "method": "cash", "received_on": "2023-02-30",
			},
		},
	})
	if badPayBatch.code != http.StatusBadRequest || badPayBatch.json["field"] != "items[1].received_on" {
		t.Fatalf("bad payment bulk date: %d %s", badPayBatch.code, badPayBatch.body)
	}
	if r := staff.must(http.StatusOK, "GET", "/api/v1/payments?matter_id="+openID, nil); strings.Contains(r.body, "ROLLBACK-PAY") {
		t.Fatalf("rejected payment batch wrote item 0: %s", r.body)
	}

	// IMPORT-02: related_party conflict records accepted and scored.
	conflict := staff.must(http.StatusCreated, "POST", "/api/v1/conflict-records", map[string]any{
		"name": "Morgan Related", "relationship": "related_party", "scope": "client",
		"matter_id": openID, "reason": "Related entity",
	})
	if conflict.json["relationship"] != "related_party" {
		t.Fatalf("conflict record lost related_party: %s", conflict.body)
	}
	check := staff.must(http.StatusCreated, "POST", "/api/v1/matters/"+openID+"/conflict-checks", map[string]any{
		"names": []string{"Morgan Related"},
	})
	if hits, _ := check.json["hits"].([]any); len(hits) == 0 {
		t.Fatalf("conflict check did not match related_party record: %s", check.body)
	}

	// IMPORT-02: unknown fields refused for contacts, matters, and notes without writes.
	for _, tc := range []struct {
		path  string
		body  map[string]any
		field string
	}{
		{"/api/v1/contacts", map[string]any{"kind": "person", "given_name": "Bad", "family_name": "Contact", "unknown_c": 1}, "unknown_c"},
		{"/api/v1/matters", map[string]any{"name": "Bad Matter", "practice_area_id": area, "billing_type": "hourly", "unknown_m": 1}, "unknown_m"},
		{"/api/v1/notes", map[string]any{"matter_id": openID, "title": "Bad Note", "body": "x", "unknown_n": 1}, "unknown_n"},
	} {
		r := staff.do("POST", tc.path, tc.body)
		if r.code != http.StatusBadRequest || r.json["field"] != tc.field {
			t.Fatalf("%s unknown field: %d %s", tc.path, r.code, r.body)
		}
	}
	// Bulk unknown field rolls back earlier rows atomically in Postgres.
	if r := staff.do("POST", "/api/v1/contacts:bulk", map[string]any{
		"items": []any{
			map[string]any{"kind": "person", "given_name": "RollbackContact", "family_name": "One"},
			map[string]any{"kind": "person", "given_name": "RollbackContact", "family_name": "Two", "extra_field": true},
		},
	}); r.code != http.StatusBadRequest || r.json["field"] != "items[1].extra_field" {
		t.Fatalf("bulk contact unknown field: %d %s", r.code, r.body)
	}
	if r := staff.must(http.StatusOK, "GET", "/api/v1/contacts", nil); strings.Contains(r.body, "RollbackContact") {
		t.Fatalf("rejected contact batch wrote item 0: %s", r.body)
	}
	// Documented OpenAPI fields (including empty custom_fields) remain accepted.
	staff.must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{
		"kind": "person", "given_name": "Doc", "family_name": "Contact", "custom_fields": []any{},
	})
	staff.must(http.StatusCreated, "POST", "/api/v1/matters", map[string]any{
		"name": "Doc Matter", "practice_area_id": area, "billing_type": "hourly",
		"opened_on": "2024-01-10", "custom_fields": []any{},
	})

	// Role checks remain unchanged.
	if r := acct.do("POST", "/api/v1/payments", map[string]any{
		"contact_id": contactID, "matter_id": openID, "amount_cents": 10_00,
		"destination": "operating", "method": "cash", "received_on": "2023-02-14",
	}); r.code != http.StatusForbidden {
		t.Fatalf("accountant payment create: %d %s", r.code, r.body)
	}
}
