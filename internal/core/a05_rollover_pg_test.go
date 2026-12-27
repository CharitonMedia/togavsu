package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

func TestA05LiveTrustRollover(t *testing.T) {
	for _, first := range []string{"balances", "glance", "preview", "close", "status", "retry", "queued", "zone", "zone-restart", "zone-corrupt", "queued-zone"} {
		t.Run(first, func(t *testing.T) {
			midnight := time.Date(2026, 6, 16, 5, 0, 0, 0, time.UTC)
			var clock atomic.Int64
			clock.Store(midnight.Add(-time.Minute).Unix())
			f := newFin(t, func(c *Config) { c.Now = func() time.Time { return time.Unix(clock.Load(), 0).UTC() } })
			f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/firm.time_zone", map[string]any{"value": "America/Chicago"})
			matter, client := f.matter("Maturing funds", "maturity@client.example", nil)
			id, err := domain.NewID()
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			stamp := midnight.Add(-time.Minute).UnixMicro()
			if _, err := f.app.Pool.Exec(`INSERT INTO trust_ledger (id,created_at,updated_at,created_by,trust_account_id,client_id,matter_id,entry_type,amount_cents,method,description)
 VALUES ($1,$2,$2,$3,$4,$5,$6,'deposit',40000,'ach','Leftover receipt')`, id, stamp, f.adminID, f.account, client, matter); err != nil {
				t.Fatal(err)
			}
			if _, err := f.app.Pool.Exec(`INSERT INTO trust_ledger_details (id,created_at,created_by,ledger_id,check_number,effective_on,invoice_id)
 VALUES ($1,$2,$3,$1,'','2026-06-16','')`, id, stamp, f.adminID); err != nil {
				t.Fatal(err)
			}
			if err := f.app.Trust.RebuildBalances(ctx); err != nil {
				t.Fatal(err)
			}
			copies := func(want int64) {
				t.Helper()
				var got int64
				if err := f.app.Pool.QueryRow("SELECT balance_cents FROM trust_balance_cache WHERE matter_id=$1", matter).Scan(&got); err != nil || got != want {
					t.Fatalf("SQL cache %d, want %d: %v", got, want, err)
				}
				var raw []byte
				if err := f.app.Pool.QueryRow("SELECT body FROM practice_records WHERE kind='trust'").Scan(&raw); err != nil {
					t.Fatal(err)
				}
				var stored domain.TrustBalance
				if err := json.Unmarshal(raw, &stored); err != nil || int64(stored.BalanceCents) != want {
					t.Fatalf("durable practice copy %s, want %d: %v", raw, want, err)
				}
				rows := f.app.Store.TrustBalances()
				if len(rows) != 1 || int64(rows[0].BalanceCents) != want {
					t.Fatalf("practice copy %v, want %d", rows, want)
				}
			}
			balances := func(want int64) {
				t.Helper()
				data := items(t, f.atty.must(http.StatusOK, "GET", "/api/v1/trust/balances?matter_id="+matter, nil))
				var got int64
				for _, r := range data {
					if r["matter_id"] == matter {
						got = int64(r["balance_cents"].(float64))
					}
				}
				if got != want {
					t.Fatalf("balances %v, want %d", data, want)
				}
			}
			glance := func(want int64) {
				t.Helper()
				v, err := f.app.Practice.GetMatter(ctx, domain.SystemPrincipal(), domain.ID(matter))
				if err != nil || int64(v.Glance.TrustCents) != want {
					t.Fatalf("At a Glance %v, want %d: %v", v.Glance, want, err)
				}
			}
			preview := func(want bool) {
				t.Helper()
				p := f.atty.must(http.StatusOK, "GET", "/api/v1/matters/"+matter+"/close-preview", nil)
				if strings.Contains(p.body, "nonzero_trust") != want || want && !strings.Contains(p.body, "400.00") {
					t.Fatalf("close preview %s", p.body)
				}
			}
			balances(0)
			copies(0)
			glance(0)
			preview(false)
			if first == "queued" {
				queuedClose(t, f, matter, func() { clock.Store(midnight.Unix()) })
			}
			if first == "zone-corrupt" {
				if _, err := f.app.Pool.Exec("UPDATE trust_balance_cache SET balance_cents=40000"); err != nil {
					t.Fatal(err)
				}
				clock.Store(midnight.Unix())
				// In New York the receipt really is spendable, but it wasn't
				// spendable on the day of the tampered Chicago cache row.
				f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/firm.time_zone", map[string]any{"value": "America/New_York"})
				if err := f.app.Trust.VerifyBalances(ctx); err == nil || !strings.Contains(err.Error(), "does not match") {
					t.Fatalf("missed corrupt cache across zone change: %v", err)
				}
				if f.count("SELECT count(*) FROM trust_balance_cache WHERE balance_day='2026-06-15' AND balance_cents=40000 AND updated_at=$1", stamp) != 1 {
					t.Fatal("overwrote corrupt row")
				}
				if f.app.Store.TrustBalances()[0].BalanceCents != 0 {
					t.Fatal("published corrupt cache")
				}
				f.restart()
				if err := f.app.Trust.VerifyBalances(ctx); err == nil || !strings.Contains(err.Error(), "does not match") {
					t.Fatalf("restart hid corrupt cache: %v", err)
				}
				if f.count("SELECT count(*) FROM trust_balance_cache WHERE balance_day='2026-06-15' AND balance_cents=40000 AND updated_at=$1", stamp) != 1 {
					t.Fatal("restart overwrote corrupt row")
				}
				if f.app.Store.TrustBalances()[0].BalanceCents != 0 {
					t.Fatal("restart published corrupt cache")
				}
				return
			}
			clock.Store(midnight.Unix())
			switch first {
			case "queued-zone":
				queuedZoneClose(t, f, matter)
				copies(0)
				if f.count("SELECT count(*) FROM trust_balance_cache WHERE balance_day='2026-06-15'") != 1 {
					t.Fatal("queued close used the wrong firm day")
				}
				glance(0)
				balances(0)
				clock.Store(midnight.Add(2 * time.Hour).Unix())
				glance(40000)
				copies(40000)
				balances(40000)
				return
			case "zone", "zone-restart":
				balances(40000)
				copies(40000)
				glance(40000)
				if first == "zone-restart" {
					f.restart()
				}
				f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/firm.time_zone", map[string]any{"value": "America/Los_Angeles"})
				copies(0) // The settings callback itself must synchronize both copies.
				balances(0)
				glance(0)
				preview(false)
				if first == "zone-restart" {
					f.restart()
					copies(0)
					glance(0)
				}
				clock.Store(midnight.Add(2 * time.Hour).Unix())
				balances(40000)
				if err := f.app.Trust.VerifyBalances(ctx); err != nil {
					t.Fatal(err)
				}
			case "balances":
				balances(40000)
			case "glance":
				glance(40000)
			case "preview":
				preview(true)
			case "close":
				r := f.atty.must(http.StatusOK, "POST", "/api/v1/matters/"+matter+"/close", map[string]any{"reason": "settled", "acknowledge": true})
				if !strings.Contains(r.body, "nonzero_trust") || !strings.Contains(r.body, "400.00") {
					t.Fatalf("close %s", r.body)
				}
			case "retry":
				// A real failure in practice_records must roll back the cache and
				// leave Memory unchanged. One connection catches nested pool reads.
				f.app.Pool.SetMaxOpenConns(1)
				ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				if _, err := f.app.Pool.ExecContext(ctx, `ALTER TABLE practice_records ADD CONSTRAINT reject_trust CHECK (kind <> 'trust') NOT VALID`); err != nil {
					t.Fatal(err)
				}
				if _, err := f.app.Practice.GetMatter(ctx, domain.SystemPrincipal(), domain.ID(matter)); err == nil || !strings.Contains(err.Error(), "reject_trust") {
					t.Fatalf("sink failure: %v", err)
				}
				copies(0)
				if _, err := f.app.Pool.ExecContext(ctx, "ALTER TABLE practice_records DROP CONSTRAINT reject_trust"); err != nil {
					t.Fatal(err)
				}
				if _, err := f.app.Practice.GetMatter(ctx, domain.SystemPrincipal(), domain.ID(matter)); err != nil {
					t.Fatal(err)
				}
				f.app.Pool.SetMaxOpenConns(0)
			case "status":
				if _, err := f.app.Trust.FlatFeeStatus(ctx, domain.SystemPrincipal(), domain.ID(matter)); err != nil {
					t.Fatal(err)
				}
			}
			copies(40000)
			balances(40000)
			glance(40000)
			preview(true)
		})
	}
}

// Queue the close first. The setting commits while both requests are still
// waiting for the account. Neither request may finish using Chicago's day.
func queuedZoneClose(t *testing.T, f *fin, matter string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tx, err := f.app.Pool.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "SELECT id FROM trust_accounts ORDER BY id FOR UPDATE"); err != nil {
		t.Fatal(err)
	}
	closed, saved := make(chan resp, 1), make(chan resp, 1)
	go func() {
		closed <- f.atty.do("POST", "/api/v1/matters/"+matter+"/close", map[string]any{"reason": "settled", "acknowledge": true})
	}()
	for want := 1; want <= 2; want++ {
		if want == 2 {
			go func() {
				saved <- f.admin.do("PATCH", "/api/v1/settings/firm.time_zone", map[string]any{"value": "America/Los_Angeles"})
			}()
		}
		for {
			var waiting int
			if err := f.app.Pool.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity
				WHERE datname=current_database() AND wait_event_type='Lock'
				AND query LIKE 'SELECT id FROM trust_accounts%FOR UPDATE%'`).Scan(&waiting); err != nil {
				t.Fatalf("waiting for %d blocked trust writers: %v", want, err)
			}
			if waiting == want {
				break
			}
			select {
			case r := <-saved:
				t.Fatalf("settings returned before acquiring the account lock: %d %s", r.code, r.body)
			case r := <-closed:
				t.Fatalf("close returned before acquiring the account lock: %d %s", r.code, r.body)
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	if zone, err := f.app.Settings.Get(ctx, "firm.time_zone"); err != nil || zone != "America/Los_Angeles" {
		t.Fatalf("committed zone %q: %v", zone, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for name, done := range map[string]chan resp{"close": closed, "settings": saved} {
		select {
		case r := <-done:
			if r.code != http.StatusOK || strings.Contains(r.body, "nonzero_trust") {
				t.Fatalf("%s: %d %s", name, r.code, r.body)
			}
		case <-ctx.Done():
			t.Fatalf("%s blocked: %v", name, ctx.Err())
		}
	}
}

// Signal at Begin so the test crosses midnight after any pre-lock refresh.
type queuedPracticeStore struct {
	*practice.Durable
	queued chan struct{}
}

func (s queuedPracticeStore) Begin(ctx context.Context) (context.Context, func(error) error) {
	close(s.queued)
	return s.Durable.Begin(ctx)
}

func queuedClose(t *testing.T, f *fin, matter string, advance func()) {
	t.Helper()
	f.app.Pool.SetMaxOpenConns(1)
	defer f.app.Pool.SetMaxOpenConns(0)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store := queuedPracticeStore{f.app.Store, make(chan struct{})}
	svc := practice.NewWithKey(store, f.app.Settings, testKey)
	svc.SetClockForTest(f.cfg.Now)
	svc.SetTrustRefresh(f.app.Trust.RefreshBalances, f.app.Trust.RefreshMatterBalances)
	h, err := practice.NewHandler(svc, "", func(*http.Request) (domain.Principal, error) {
		return domain.Principal{UserID: domain.ID(f.attyID), Roles: []domain.Role{domain.RoleAttorney}, Source: domain.SourceUI}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(ctx, "POST", "/api/v1/matters/"+matter+"/close", strings.NewReader(`{"reason":"settled","acknowledge":true}`))
	w := httptest.NewRecorder()
	_, release := store.Durable.Begin(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.Routes().ServeHTTP(w, req)
	}()
	select {
	case <-store.queued:
		advance()
	case <-ctx.Done():
		_ = release(ctx.Err())
		t.Fatal("close never reached practice lock")
	}
	if err := release(nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "nonzero_trust") || !strings.Contains(w.Body.String(), "400.00") {
			t.Fatalf("queued close: %d %s", w.Code, w.Body)
		}
	case <-ctx.Done():
		t.Fatal("close blocked with one PostgreSQL connection")
	}
}

// Reversing a leftover future withdrawal must restore At a Glance, close preview,
// the SQL cache, and live balances on the same firm day.
func TestA05ReversedFutureDebitRestoresGlance(t *testing.T) {
	june15 := time.Date(2026, 6, 16, 4, 59, 0, 0, time.UTC) // 23:59 America/Chicago on June 15
	var clock atomic.Int64
	clock.Store(june15.Unix())
	f := newFin(t, func(c *Config) { c.Now = func() time.Time { return time.Unix(clock.Load(), 0).UTC() } })
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/firm.time_zone", map[string]any{"value": "America/Chicago"})
	matter, client := f.matter("Restored future debit", "future.debit@client.example", nil)
	f.post(f.staff, matter, client, "deposit", 200_00)

	id, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	stamp := june15.UnixMicro()
	if _, err := f.app.Pool.Exec(`INSERT INTO trust_ledger (id,created_at,updated_at,created_by,trust_account_id,client_id,matter_id,entry_type,amount_cents,method,description)
 VALUES ($1,$2,$2,$3,$4,$5,$6,'withdrawal',-5000,'check','Leftover June 16 withdrawal')`, id, stamp, f.adminID, f.account, client, matter); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Pool.Exec(`INSERT INTO trust_ledger_details (id,created_at,created_by,ledger_id,check_number,effective_on,invoice_id)
 VALUES ($1,$2,$3,$1,'1001','2026-06-16','')`, id, stamp, f.adminID); err != nil {
		t.Fatal(err)
	}
	if err := f.app.Trust.RebuildBalances(ctx); err != nil {
		t.Fatal(err)
	}

	copies := func(want int64) {
		t.Helper()
		var got int64
		if err := f.app.Pool.QueryRow("SELECT balance_cents FROM trust_balance_cache WHERE matter_id=$1", matter).Scan(&got); err != nil || got != want {
			t.Fatalf("SQL cache %d, want %d: %v", got, want, err)
		}
	}
	balances := func(want int64) {
		t.Helper()
		data := items(t, f.atty.must(http.StatusOK, "GET", "/api/v1/trust/balances?matter_id="+matter, nil))
		var got int64
		for _, r := range data {
			if r["matter_id"] == matter {
				got = int64(r["balance_cents"].(float64))
			}
		}
		if got != want {
			t.Fatalf("balances %v, want %d", data, want)
		}
	}
	glance := func(want int64) {
		t.Helper()
		v, err := f.app.Practice.GetMatter(ctx, domain.SystemPrincipal(), domain.ID(matter))
		if err != nil || int64(v.Glance.TrustCents) != want {
			t.Fatalf("At a Glance %v, want %d: %v", v.Glance, want, err)
		}
	}
	preview := func(wantCents int64) {
		t.Helper()
		p := f.atty.must(http.StatusOK, "GET", "/api/v1/matters/"+matter+"/close-preview", nil)
		shown := domain.Cents(wantCents).String()
		if wantCents == 0 {
			if strings.Contains(p.body, "nonzero_trust") {
				t.Fatalf("close preview %s", p.body)
			}
			return
		}
		if !strings.Contains(p.body, "nonzero_trust") || !strings.Contains(p.body, shown) {
			t.Fatalf("close preview want %s: %s", shown, p.body)
		}
	}

	copies(15000)
	balances(15000)
	glance(15000)
	preview(15000)
	if err := f.app.Trust.VerifyBalances(ctx); err != nil {
		t.Fatal(err)
	}

	f.atty.must(http.StatusCreated, "POST", "/api/v1/trust-ledger/"+string(id)+"/reversals", map[string]any{"reason": "payment cancelled"})

	copies(20000)
	balances(20000)
	glance(20000)
	preview(20000)
	if err := f.app.Trust.VerifyBalances(ctx); err != nil {
		t.Fatal(err)
	}
	if got := items(t, f.atty.must(http.StatusOK, "GET", "/api/v1/trust/balances?matter_id="+matter+"&to_date=2026-06-15", nil)); len(got) == 0 {
		t.Fatal("dated June 15 balances missing")
	} else {
		var dated int64
		for _, r := range got {
			if r["matter_id"] == matter {
				dated = int64(r["balance_cents"].(float64))
			}
		}
		if dated != 20000 {
			t.Fatalf("June 15 dated balances %d, want 20000", dated)
		}
	}
	if got := items(t, f.atty.must(http.StatusOK, "GET", "/api/v1/trust/balances?matter_id="+matter+"&to_date=2026-06-16", nil)); len(got) == 0 {
		t.Fatal("dated June 16 balances missing")
	} else {
		var dated int64
		for _, r := range got {
			if r["matter_id"] == matter {
				dated = int64(r["balance_cents"].(float64))
			}
		}
		if dated != 20000 {
			t.Fatalf("June 16 dated balances %d, want 20000", dated)
		}
	}

	clock.Store(time.Date(2026, 6, 16, 5, 0, 0, 0, time.UTC).Unix())
	copies(20000)
	balances(20000)
	glance(20000)
	preview(20000)
	if err := f.app.Trust.VerifyBalances(ctx); err != nil {
		t.Fatal(err)
	}
}
