package billing

import (
	"net/http"
	"strings"
	"testing"
)

// TestPaymentReceivedOnPreservedAndValidated covers IMPORT-01 for payment received_on:
// supplied YYYY-MM-DD dates are preserved on single and bulk writes and returned on read
// and reports; omitted values default to today; invalid or explicitly blank dates return
// row-specific errors without writing.
func TestPaymentReceivedOnPreservedAndValidated(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	m, client := f.matter("Historical Payment Estate", "hourly", 0, 250_00)

	// Single create preserves supplied received_on and returns it on create, get, filter, and report.
	code, body, _ := a.do(f.staff, http.MethodPost, "/api/v1/payments", map[string]any{
		"contact_id": client, "matter_id": m.ID, "amount_cents": 125_00,
		"destination": "operating", "method": "check", "reference_number": "HIST-101",
		"received_on": "2023-04-12",
	})
	if code != http.StatusCreated {
		t.Fatalf("create with received_on: %d %s", code, body)
	}
	created := decodeMap(t, body)
	if created["received_on"] != "2023-04-12" {
		t.Fatalf("expected received_on 2023-04-12, got %v", created["received_on"])
	}
	payID := created["id"].(string)
	code, body, _ = a.do(f.staff, http.MethodGet, "/api/v1/payments/"+payID, nil)
	if code != http.StatusOK || decodeMap(t, body)["received_on"] != "2023-04-12" {
		t.Fatalf("get payment: %d %s", code, body)
	}
	code, body, _ = a.do(f.staff, http.MethodGet, "/api/v1/payments?from_date=2023-04-01&to_date=2023-04-30", nil)
	if code != http.StatusOK || !strings.Contains(string(body), payID) {
		t.Fatalf("date filter missed historical payment: %d %s", code, body)
	}
	rep, err := f.svc.PaymentsReport(f.ctx, f.accountant, ReportFilter{FromDate: "2023-04-01", ToDate: "2023-04-30"})
	if err != nil || len(rep.Rows) != 1 || rep.Rows[0]["received_on"] != "2023-04-12" {
		t.Fatalf("payments report: %v %+v", err, rep.Rows)
	}

	// Omitted received_on retains normal default behavior (firm today = 2026-06-15 in fixture).
	code, body, _ = a.do(f.staff, http.MethodPost, "/api/v1/payments", map[string]any{
		"contact_id": client, "matter_id": m.ID, "amount_cents": 50_00,
		"destination": "operating", "method": "cash",
	})
	if code != http.StatusCreated {
		t.Fatalf("create without received_on: %d %s", code, body)
	}
	if got := decodeMap(t, body)["received_on"]; got != "2026-06-15" {
		t.Fatalf("omitted received_on expected 2026-06-15, got %v", got)
	}

	// Invalid, blank, or null received_on is refused with no write.
	before, err := f.svc.Payments(f.ctx, f.staff, PaymentFilter{MatterID: m.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, badDate := range []any{"2023-02-30", "04/12/2023", "", "   ", nil} {
		code, body, _ = a.do(f.staff, http.MethodPost, "/api/v1/payments", map[string]any{
			"contact_id": client, "matter_id": m.ID, "amount_cents": 10_00,
			"destination": "operating", "method": "cash", "received_on": badDate,
		})
		if code != http.StatusBadRequest || decodeMap(t, body)["field"] != "received_on" {
			t.Fatalf("bad received_on %#v: %d %s", badDate, code, body)
		}
	}
	after, err := f.svc.Payments(f.ctx, f.staff, PaymentFilter{MatterID: m.ID})
	if err != nil || len(after) != len(before) {
		t.Fatalf("invalid received_on wrote rows: before=%d after=%d err=%v", len(before), len(after), err)
	}

	// Imported payment omitting received_on without explicit default_received_on is refused
	// without writing; explicit default_received_on opts into today's default; conflicting
	// received_on + default_received_on is refused.
	before, err = f.svc.Payments(f.ctx, f.staff, PaymentFilter{MatterID: m.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, bodyIn := range []map[string]any{
		{"contact_id": client, "matter_id": m.ID, "amount_cents": 10_00, "destination": "operating", "method": "cash", "imported": true},
		{"contact_id": client, "matter_id": m.ID, "amount_cents": 10_00, "destination": "operating", "method": "cash", "source": "importer"},
		{"contact_id": client, "matter_id": m.ID, "amount_cents": 10_00, "destination": "operating", "method": "cash", "imported": true, "received_on": "2023-04-12", "default_received_on": true},
	} {
		code, body, _ = a.do(f.staff, http.MethodPost, "/api/v1/payments", bodyIn)
		if code != http.StatusBadRequest || decodeMap(t, body)["field"] != "received_on" {
			t.Fatalf("imported payment without explicit default choice %v: %d %s", bodyIn, code, body)
		}
	}
	// Mixed historical bulk batch refuses an omitted received_on unless explicitly opted in.
	code, body, _ = a.do(f.staff, http.MethodPost, "/api/v1/payments:bulk", map[string]any{
		"items": []any{
			map[string]any{
				"contact_id": client, "matter_id": m.ID, "amount_cents": 20_00,
				"destination": "operating", "method": "check", "received_on": "2022-11-05",
			},
			map[string]any{
				"contact_id": client, "matter_id": m.ID, "amount_cents": 30_00,
				"destination": "operating", "method": "cash",
			},
		},
	})
	if code != http.StatusBadRequest || decodeMap(t, body)["field"] != "items[1].received_on" {
		t.Fatalf("mixed bulk without default_received_on: %d %s", code, body)
	}
	after, err = f.svc.Payments(f.ctx, f.staff, PaymentFilter{MatterID: m.ID})
	if err != nil || len(after) != len(before) {
		t.Fatalf("rejected import payment wrote rows: before=%d after=%d err=%v", len(before), len(after), err)
	}

	// Bulk import preserves supplied dates and defaults omitted ones only when explicitly chosen.
	code, body, _ = a.do(f.staff, http.MethodPost, "/api/v1/payments:bulk", map[string]any{
		"items": []any{
			map[string]any{
				"contact_id": client, "matter_id": m.ID, "amount_cents": 20_00,
				"destination": "operating", "method": "check", "imported": true, "received_on": "2022-11-05",
			},
			map[string]any{
				"contact_id": client, "matter_id": m.ID, "amount_cents": 30_00,
				"destination": "operating", "method": "cash", "imported": true, "default_received_on": true,
			},
		},
	})
	if code != http.StatusCreated {
		t.Fatalf("bulk payments with explicit default_received_on: %d %s", code, body)
	}
	bulkData := decodeMap(t, body)["data"].([]any)
	if len(bulkData) != 2 || bulkData[0].(map[string]any)["received_on"] != "2022-11-05" || bulkData[1].(map[string]any)["received_on"] != "2026-06-15" {
		t.Fatalf("unexpected bulk payment dates: %s", body)
	}

	// Bulk batch with one invalid received_on (bad string or wrong JSON type) returns a
	// row-specific error and writes nothing.
	before, err = f.svc.Payments(f.ctx, f.staff, PaymentFilter{MatterID: m.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, badBulkDate := range []any{"2022-13-40", 20221001, true, nil} {
		code, body, _ = a.do(f.staff, http.MethodPost, "/api/v1/payments:bulk", map[string]any{
			"items": []any{
				map[string]any{
					"contact_id": client, "matter_id": m.ID, "amount_cents": 40_00,
					"destination": "operating", "method": "check", "reference_number": "SHOULD-ROLLBACK",
					"received_on": "2022-10-01",
				},
				map[string]any{
					"contact_id": client, "matter_id": m.ID, "amount_cents": 45_00,
					"destination": "operating", "method": "check", "received_on": badBulkDate,
				},
			},
		})
		if code != http.StatusBadRequest {
			t.Fatalf("bad bulk payment date %#v: %d %s", badBulkDate, code, body)
		}
		errBody := decodeMap(t, body)
		if errBody["field"] != "items[1].received_on" || !strings.Contains(errBody["message"].(string), "items[1]") {
			t.Fatalf("expected row-specific error for items[1].received_on (%#v), got %s", badBulkDate, body)
		}
	}
	after, err = f.svc.Payments(f.ctx, f.staff, PaymentFilter{MatterID: m.ID})
	if err != nil || len(after) != len(before) {
		t.Fatalf("rejected bulk payment wrote rows: before=%d after=%d err=%v", len(before), len(after), err)
	}

	// Role check remains unchanged: accountant cannot record payments.
	code, body, _ = a.do(f.accountant, http.MethodPost, "/api/v1/payments", map[string]any{
		"contact_id": client, "matter_id": m.ID, "amount_cents": 10_00,
		"destination": "operating", "method": "cash", "received_on": "2023-04-12",
	})
	if code != http.StatusForbidden {
		t.Fatalf("accountant write should be forbidden: %d %s", code, body)
	}
}
