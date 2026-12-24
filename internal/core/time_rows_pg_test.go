package core

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"net/http"
	"strings"
	"testing"
)

// coreTime is what a module sees of a time entry in core.time_entries.
type coreTime struct {
	matter, user, workedOn, description, invoice string
	increments, billable                         int
	rate                                         int64
}

func readCoreTime(t *testing.T, x *ext, id string) (row coreTime, ok bool) {
	t.Helper()
	err := x.app.Pool.QueryRowContext(context.Background(), `SELECT matter_id, user_id, worked_on, description, COALESCE(invoice_id, ''), increments, billable, rate_cents
FROM core.time_entries WHERE id = $1`, id).Scan(&row.matter, &row.user, &row.workedOn, &row.description, &row.invoice, &row.increments, &row.billable, &row.rate)
	if err == sql.ErrNoRows {
		return row, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return row, true
}

// The core.time_entries row matches the entry through create, edit, bill, void and delete.
func TestTimeEntryCoreRow(t *testing.T) {
	x := newExt(t)
	open, _ := x.matter("Time Rows Estate", "time.rows@client.example", nil)
	id := x.timeEntry(open, 5, 200_00)
	path := "/api/v1/time-entries/" + id
	match := func(step string) coreTime {
		t.Helper()
		api := x.atty.must(http.StatusOK, "GET", path, nil).json
		row, ok := readCoreTime(t, x, id)
		if !ok {
			t.Fatalf("%s: no core row", step)
		}
		invoice, _ := api["invoice_id"].(string)
		if row.matter != open || row.user != str(t, api, "user_id") || row.workedOn != str(t, api, "worked_on") || row.description != str(t, api, "description") ||
			int64(row.increments) != num(t, api, "increments") || (row.billable == 1) != api["billable"].(bool) || row.rate != num(t, api, "rate_cents") || row.invoice != invoice {
			t.Fatalf("%s: core row %+v, API %v", step, row, api)
		}
		return row
	}
	match("create")
	x.atty.must(http.StatusOK, "PATCH", path, map[string]any{"increments": 7, "description": "Edited drafting", "rate_cents": 250_00})
	if row := match("edit"); row.increments != 7 || row.description != "Edited drafting" || row.rate != 250_00 {
		t.Fatalf("edit: %+v", row)
	}
	inv := items(t, x.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": open}))[0]["id"].(string)
	if row := match("bill"); row.invoice != inv {
		t.Fatalf("billed row %+v, invoice %s", row, inv)
	}
	x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv+"/approve", nil)
	x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv+"/void", map[string]any{"reason": "Synthetic mistake"})
	if row := match("void"); row.invoice != "" {
		t.Fatalf("voided row %+v", row)
	}
	x.atty.must(http.StatusOK, "PATCH", path, map[string]any{"billable": false})
	if row := match("not billable"); row.billable != 0 {
		t.Fatalf("not billable row %+v", row)
	}
	x.atty.must(http.StatusNoContent, "DELETE", path, nil)
	if row, ok := readCoreTime(t, x, id); ok {
		t.Fatalf("deleted entry kept its core row %+v", row)
	}
}

// A module row can point at a time entry, and the entry can't be deleted while it does.
func TestModuleHoldsTimeEntry(t *testing.T) {
	x := newExt(t)
	ctx := context.Background()
	open, _ := x.matter("Held Time Estate", "held.time@client.example", nil)
	held, free := x.timeEntry(open, 2, 200_00), x.timeEntry(open, 3, 200_00)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	pkg := x.build(func(f map[string][]byte) {
		f["migrations/0002_link_time.sql"] = []byte(
			"-- +goose Up\nCREATE TABLE linked_time (time_entry_id TEXT PRIMARY KEY REFERENCES core.time_entries (id) ON DELETE RESTRICT);\n-- +goose Down\nDROP TABLE linked_time;\n")
	})
	if _, problem := x.tabForm(x.admin, "install", nil, pkg); problem != "" {
		t.Fatalf("install: %s", problem)
	}
	x.approveOnTab("matter-clock")
	secrets := x.rt.Last("matter-clock").Secrets
	db := x.moduleDB(secrets["togavsu_db_role"], secrets["togavsu_db_password"])
	if _, err := db.ExecContext(ctx, `INSERT INTO linked_time (time_entry_id) VALUES ($1)`, held); err != nil {
		t.Fatalf("a module row for a time entry: %v", err)
	}
	r := x.atty.do("DELETE", "/api/v1/time-entries/"+held, nil)
	if r.code != http.StatusConflict || !strings.Contains(r.body, "matter-clock") {
		t.Fatalf("delete of a held entry: %d %s", r.code, r.body)
	}
	x.atty.must(http.StatusOK, "GET", "/api/v1/time-entries/"+held, nil)
	if _, ok := readCoreTime(t, x, held); !ok {
		t.Fatal("the refused delete took the core row")
	}
	x.atty.must(http.StatusNoContent, "DELETE", "/api/v1/time-entries/"+free, nil)
	if _, err := db.ExecContext(ctx, `DELETE FROM linked_time`); err != nil {
		t.Fatal(err)
	}
	x.atty.must(http.StatusNoContent, "DELETE", "/api/v1/time-entries/"+held, nil)
}

// Entries written before core.time_entries was kept are copied once at start. One whose user
// is gone gets no row, doesn't stop the start, and can still be billed.
func TestTimeRowsBackfill(t *testing.T) {
	x := newExt(t)
	ctx := context.Background()
	open, _ := x.matter("Backfill Time Estate", "backfill.time@client.example", nil)
	orphans, _ := x.matter("Orphan Time Estate", "orphan.time@client.example", nil)
	kept, orphan := x.timeEntry(open, 4, 150_00), x.timeEntry(orphans, 6, 150_00)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := x.app.Pool.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`DELETE FROM core.time_entries`)
	exec(`DELETE FROM core.billing_time_rows_backfill`)
	exec(`UPDATE core.billing_records SET body = replace(body, $1, 'synthetic-gone-user') WHERE kind = 'time_entry' AND id = $2`, x.attyID, orphan)
	x.restart()
	if row, ok := readCoreTime(t, x, kept); !ok || row.increments != 4 || row.rate != 150_00 || row.user != x.attyID {
		t.Fatalf("copied row %+v %v", row, ok)
	}
	if row, ok := readCoreTime(t, x, orphan); ok {
		t.Fatalf("an entry with no user got a row %+v", row)
	}
	if n := x.count(`SELECT COUNT(*) FROM core.billing_time_rows_backfill`); n != 1 {
		t.Fatalf("%d backfill markers", n)
	}
	x.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": orphans})

	exec(`DELETE FROM core.time_entries`)
	x.restart()
	if n := x.count(`SELECT COUNT(*) FROM core.time_entries`); n != 0 {
		t.Fatalf("a second start copied %d entries", n)
	}
}

// The matter page's Time logged figure is billing's own total, and a change to the firm's
// increment doesn't rewrite hours already logged.
func TestMatterPageTimeLogged(t *testing.T) {
	x := newExt(t)
	open, _ := x.matter("Logged Time Estate", "logged.time@client.example", nil)
	page := func(tab string) string {
		t.Helper()
		return x.atty.must(http.StatusOK, "GET", "/practice/matters/"+open+tab, nil).body
	}
	logged := func(hours, entries string) {
		t.Helper()
		if want := `<span class="label">Time logged</span><span class="value">` + hours + ` h</span><span class="sub">` + entries + `</span>`; !strings.Contains(page(""), want) {
			t.Fatalf("the matter page lacks %s", want)
		}
	}
	logged("0.00", "0 entries")
	x.timeEntry(open, 5, 200_00) // 5 increments of 6 minutes
	logged("0.50", "1 entry")
	if !strings.Contains(page("?tab=time"), `<td class="num">0.50</td>`) {
		t.Fatal("the Time tab doesn't show 0.50 hours")
	}
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/billing.time_increment_minutes", map[string]any{"value": "15"})
	logged("0.50", "1 entry")
	x.timeEntry(open, 1, 200_00) // one increment of 15 minutes
	logged("0.75", "2 entries")
	if tab := page("?tab=time"); !strings.Contains(tab, `<td class="num">0.50</td>`) || !strings.Contains(tab, `<td class="num">0.25</td>`) {
		t.Fatal("the Time tab doesn't show 0.50 and 0.25 hours")
	}
}
