package billing

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// historyInvoice is one imported invoice for 100.00 with paid cents already received.
// extra fields go on the item.
func historyInvoice(matter domain.ID, number, status string, paid int64, extra map[string]any) map[string]any {
	item := map[string]any{
		"matter_id": matter, "number": number, "issued_on": "2023-06-01", "due_on": "2023-06-30", "status": status,
		"lines":          []any{map[string]any{"kind": LineFlatFee, "description": "Historical fee", "amount_cents": 100_00}},
		"subtotal_cents": 100_00, "adjustment_cents": 0, "interest_cents": 0, "total_cents": 100_00,
		"amount_paid_cents": paid, "balance_due_cents": 100_00 - paid, "write_off_cents": 0,
	}
	for k, v := range extra {
		item[k] = v
	}
	return item
}

func (a *api) importInvoice(item map[string]any) map[string]any {
	a.f.t.Helper()
	code, body, _ := a.do(a.f.attorney, http.MethodPost, "/api/v1/invoices:bulk", map[string]any{"items": []any{item}})
	if code != http.StatusCreated {
		a.f.t.Fatalf("import %v: %d %s", item["number"], code, body)
	}
	return decodeMap(a.f.t, body)["data"].([]any)[0].(map[string]any)
}

func (a *api) readInvoice(id string) map[string]any {
	a.f.t.Helper()
	code, body, _ := a.do(a.f.staff, http.MethodGet, "/api/v1/invoices/"+id, nil)
	if code != http.StatusOK {
		a.f.t.Fatalf("read invoice: %d %s", code, body)
	}
	return decodeMap(a.f.t, body)
}

// wantCents checks an invoice's money, which a date marker never changes.
func wantCents(t *testing.T, inv map[string]any, total, paid, balance float64) {
	t.Helper()
	if inv["total_cents"] != total || inv["amount_paid_cents"] != paid || inv["balance_due_cents"] != balance {
		t.Fatalf("%v cents: total %v paid %v balance %v, want %v %v %v", inv["number"],
			inv["total_cents"], inv["amount_paid_cents"], inv["balance_due_cents"], total, paid, balance)
	}
}

// An import with no known sent or paid date reports null and a flag, never the import time
// or a linked payment's date; known dates come back as given.
func TestImportedInvoiceUnknownDates(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	m, _ := f.matter("Unknown dates", "hourly", 0, 0)
	pays := []any{map[string]any{"amount_cents": 100_00, "method": "check", "received_on": "2023-06-20"}}
	for _, tc := range []struct {
		name, status string
		paid         int64
		extra        map[string]any
		sent, paidAt any
		noSent       bool
		noPaid       bool
	}{
		{"known", StatusPaid, 100_00, map[string]any{"sent_at": "2023-06-02", "paid_at": "2023-06-21", "payments": pays}, "2023-06-02T00:00:00Z", "2023-06-21T00:00:00Z", false, false},
		{"paid-with-payments", StatusPaid, 100_00, map[string]any{"payments": pays}, nil, nil, true, true},
		{"paid-without-payments", StatusPaid, 100_00, map[string]any{"sent_at": "2023-06-02"}, "2023-06-02T00:00:00Z", nil, false, true},
		{"sent", StatusSent, 0, nil, nil, nil, true, false},
		{"viewed", StatusViewed, 0, nil, nil, nil, true, false},
		{"draft", StatusDraft, 0, nil, nil, nil, false, false},
	} {
		row := a.importInvoice(historyInvoice(m.ID, tc.name, tc.status, tc.paid, tc.extra))
		for _, inv := range []map[string]any{row, a.readInvoice(row["id"].(string))} {
			if inv["sent_at"] != tc.sent || inv["paid_at"] != tc.paidAt || inv["sent_at_unknown"] != tc.noSent || inv["paid_at_unknown"] != tc.noPaid {
				t.Fatalf("%s: sent_at %v (unknown %v), paid_at %v (unknown %v)", tc.name, inv["sent_at"], inv["sent_at_unknown"], inv["paid_at"], inv["paid_at_unknown"])
			}
			wantCents(t, inv, 100_00, float64(tc.paid), float64(100_00-tc.paid))
		}
	}
}

// A client gets the same null dates, without the staff flags or the source status.
func TestClientSeesNoStandInDates(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	m, contact := f.matter("Client dates", "hourly", 0, 0)
	cl := f.clientUser(contact)
	a.who[cl.UserID] = cl
	id := a.importInvoice(historyInvoice(m.ID, "CL-1", StatusPaid, 100_00, map[string]any{"source_status": "settled_offline"}))["id"].(string)
	code, body, _ := a.do(cl, http.MethodGet, "/api/v1/invoices/"+id, nil)
	if code != http.StatusOK {
		t.Fatalf("client read: %d %s", code, body)
	}
	inv := decodeMap(t, body)
	if inv["sent_at"] != nil || inv["paid_at"] != nil {
		t.Fatalf("client got a stand-in date: %s", body)
	}
	for _, field := range []string{"source_status", "sent_at_unknown", "paid_at_unknown"} {
		if _, ok := inv[field]; ok {
			t.Fatalf("client got %s: %s", field, body)
		}
	}
	code, page := a.page(cl, "/billing/invoices/"+id)
	if code != http.StatusOK || !strings.Contains(page, "Sent Unknown") || !strings.Contains(page, "Paid Unknown") {
		t.Fatalf("client page dates: %d\n%s", code, page)
	}
	if strings.Contains(page, "settled_offline") || strings.Contains(page, "Source status") {
		t.Fatalf("client page shows the source status:\n%s", page)
	}
}

// An opening import's paid-to-date payment has no known date unless paid_at gave one. The
// issue date still places it in a report's period, but is not reported as the day received.
func TestOpeningImportPaymentUnknownDate(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	m, client := f.matter("Opening dates", "hourly", 0, 0)
	payment := func(invoice string) map[string]any {
		t.Helper()
		code, body, _ := a.do(f.staff, http.MethodGet, "/api/v1/payments?invoice_id="+invoice, nil)
		rows, _ := decodeMap(t, body)["data"].([]any)
		if code != http.StatusOK || len(rows) != 1 {
			t.Fatalf("payments on %s: %d %s", invoice, code, body)
		}
		return rows[0].(map[string]any)
	}
	opening := func(number, status string, paid int64, extra map[string]any) string {
		t.Helper()
		item := historyInvoice(m.ID, number, status, paid, extra)
		item["source"], item["external_ref"] = ImportSourceAPI, "ref-"+number
		return a.importInvoice(item)["id"].(string)
	}
	known := payment(opening("OPEN-1", StatusPaid, 100_00, map[string]any{"sent_at": "2023-06-02", "paid_at": "2023-06-21"}))
	if known["received_on"] != "2023-06-21" || known["received_on_unknown"] != false || known["amount_cents"] != float64(100_00) {
		t.Fatalf("known payment: %v", known)
	}
	paidID, partID := opening("OPEN-2", StatusPaid, 100_00, nil), opening("OPEN-3", StatusSent, 40_00, nil)
	unknown := payment(paidID)
	if unknown["received_on"] != nil || unknown["received_on_unknown"] != true || unknown["amount_cents"] != float64(100_00) {
		t.Fatalf("unknown payment: %v", unknown)
	}
	if part := payment(partID); part["received_on"] != nil || part["received_on_unknown"] != true || part["amount_cents"] != float64(40_00) {
		t.Fatalf("unknown part payment: %v", part)
	}
	for _, path := range []string{"/billing/payments", "/billing/invoices/" + paidID} {
		if code, page := a.page(f.staff, path); code != http.StatusOK || !strings.Contains(page, `<td data-label="Received">Unknown</td>`) || strings.Contains(page, `<td data-label="Received">2023-06-01</td>`) {
			t.Fatalf("%s payment date: %d\n%s", path, code, page)
		}
	}
	rep, err := f.svc.PaymentsReport(f.ctx, f.accountant, ReportFilter{FromDate: "2023-06-01", ToDate: "2023-06-01"})
	if err != nil || len(rep.Rows) != 2 || rep.Rows[0]["received_on"] != nil || rep.Rows[1]["received_on"] != nil {
		t.Fatalf("payments report: %v %+v", err, rep.Rows)
	}
	if code, page := a.page(f.accountant, "/billing/reports/payments-received?from_date=2023-06-01&to_date=2023-06-01"); code != http.StatusOK || strings.Count(page, ">Unknown</td>") != 2 {
		t.Fatalf("payments report page: %d\n%s", code, page)
	}

	// Settling the part-paid invoice takes the real payment's date, though it is earlier than
	// the stand-in on the other payment.
	code, body, _ := a.do(f.staff, http.MethodPost, "/api/v1/payments", map[string]any{
		"contact_id": client, "matter_id": m.ID, "invoice_id": partID, "amount_cents": 60_00,
		"destination": DestOperating, "method": "check", "received_on": "2023-05-20",
	})
	if code != http.StatusCreated {
		t.Fatalf("settle: %d %s", code, body)
	}
	settled := a.readInvoice(partID)
	if settled["status"] != StatusPaid || settled["paid_at"] != "2023-05-20T00:00:00Z" || settled["paid_at_unknown"] != false || settled["sent_at_unknown"] != true {
		t.Fatalf("settled invoice: %v", settled)
	}
	wantCents(t, settled, 100_00, 100_00, 0)

	// Reversing the imported payment reopens the invoice and clears its unknown paid date.
	if _, err := f.svc.ReversePayment(f.ctx, f.attorney, domain.ID(unknown["id"].(string)), "entered twice"); err != nil {
		t.Fatal(err)
	}
	open := a.readInvoice(paidID)
	if open["status"] != StatusSent || open["paid_at"] != nil || open["paid_at_unknown"] != false {
		t.Fatalf("reopened invoice: %v", open)
	}
	wantCents(t, open, 100_00, 0, 100_00)
}

// The invoice page shows sent, paid and source status, and the list shows the due date.
func TestInvoicePagesShowHistoryDates(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	m, _ := f.matter("Page dates", "hourly", 0, 0)
	known := a.importInvoice(historyInvoice(m.ID, "PG-1", StatusPaid, 100_00, map[string]any{
		"sent_at": "2023-06-02", "paid_at": "2023-06-21", "source_status": "closed_paid"}))["id"].(string)
	unknown := a.importInvoice(historyInvoice(m.ID, "PG-2", StatusPaid, 100_00, nil))["id"].(string)
	sent := a.importInvoice(historyInvoice(m.ID, "PG-3", StatusSent, 0, map[string]any{"sent_at": "2023-06-02"}))["id"].(string)
	for _, tc := range []struct {
		id        string
		want, not []string
	}{
		{known, []string{"Issued 2023-06-01 · Due 2023-06-30 · Sent 2023-06-02 · Paid 2023-06-21", "Source status: closed_paid"}, []string{"Unknown"}},
		{unknown, []string{"Due 2023-06-30 · Sent Unknown · Paid Unknown"}, []string{"Source status"}},
		{sent, []string{"Sent 2023-06-02 ·"}, []string{"· Paid 2", "Paid Unknown"}},
	} {
		code, page := a.page(f.accountant, "/billing/invoices/"+tc.id)
		if code != http.StatusOK {
			t.Fatalf("page: %d", code)
		}
		for _, s := range tc.want {
			if !strings.Contains(page, s) {
				t.Fatalf("page lacks %q:\n%s", s, page)
			}
		}
		for _, s := range tc.not {
			if strings.Contains(page, s) {
				t.Fatalf("page has %q:\n%s", s, page)
			}
		}
	}
	if code, page := a.page(f.staff, "/billing/invoices"); code != http.StatusOK || strings.Count(page, `<td data-label="Date">2023-06-01</td><td data-label="Due">2023-06-30</td>`) != 3 {
		t.Fatalf("invoice list due dates: %d\n%s", code, page)
	}
}

// A calendar date stored as midnight UTC keeps its day; any other time is the firm's day.
func TestShownDay(t *testing.T) {
	f := newFx(t)
	date := time.Date(2023, 6, 2, 0, 0, 0, 0, time.UTC).UnixMicro()
	if got := f.svc.shownDay(f.ctx, date, false); got != "2023-06-02" {
		t.Fatalf("date %q", got)
	}
	at := time.Date(2023, 6, 2, 3, 30, 0, 0, time.UTC)
	if got, want := f.svc.shownDay(f.ctx, at.UnixMicro(), false), f.svc.firmDate(f.ctx, at); got != want {
		t.Fatalf("time %q, want %q", got, want)
	}
	if got := f.svc.shownDay(f.ctx, 0, false); got != "" {
		t.Fatalf("unset %q", got)
	}
	if got := f.svc.shownDay(f.ctx, date, true); got != "Unknown" {
		t.Fatalf("unknown %q", got)
	}
}

// Migration 2540 mirrors the markers on core.invoices. It copies the unknown sent dates
// earlier imports recorded and leaves their paid dates unmarked.
func TestPostgresInvoiceUnknownDateColumns(t *testing.T) {
	f, pool := pgFx(t)
	a := newAPI(t, f)
	m, _ := f.matter("Mirror dates", "hourly", 0, 0)
	unknown := a.importInvoice(historyInvoice(m.ID, "MIR-1", StatusPaid, 100_00, nil))["id"].(string)
	known := a.importInvoice(historyInvoice(m.ID, "MIR-2", StatusPaid, 100_00, map[string]any{"sent_at": "2023-06-02", "paid_at": "2023-06-21"}))["id"].(string)
	want := func(step, id string, sent, paid int) {
		t.Helper()
		var gotSent, gotPaid int
		if err := pool.QueryRow(`SELECT sent_at_unknown, paid_at_unknown FROM invoices WHERE id = $1`, id).Scan(&gotSent, &gotPaid); err != nil {
			t.Fatal(err)
		}
		if gotSent != sent || gotPaid != paid {
			t.Fatalf("%s: sent_at_unknown %d paid_at_unknown %d, want %d %d", step, gotSent, gotPaid, sent, paid)
		}
	}
	want("import", unknown, 1, 1)
	want("import", known, 0, 0)

	raw, err := os.ReadFile("migrations/2540_invoice_unknown_dates.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, down, ok := strings.Cut(string(raw), "-- +goose Down")
	if !ok {
		t.Fatal("migration 2540 has no down section")
	}
	for _, stmt := range []string{down, up} {
		if _, err := pool.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	want("upgrade", unknown, 1, 0)
	want("upgrade", known, 0, 0)
}
