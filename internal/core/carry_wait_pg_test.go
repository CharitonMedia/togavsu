package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestStartWaitsForCarryOver: a core that starts while a bring-back's prepared
// transaction holds a trust ledger row waits for it. Once the bring-back commits, startup
// finishes, the rebuilt balance includes the row, and the balance it takes below zero
// raises a flag.
func TestStartWaitsForCarryOver(t *testing.T) {
	f := newFin(t)
	matter, clientID := f.matter("Carry Wait Estate", "carry.wait@example.com", nil)
	f.post(f.staff, matter, clientID, "deposit", 100_00)
	entry, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	restartWithPreparedCarry(t, f, `INSERT INTO core.trust_ledger (id, created_at, updated_at, created_by, trust_account_id, client_id, matter_id, entry_type, amount_cents, method, description)
VALUES ($1, 1, 1, $2, $3, $4, $5, 'withdrawal', -30000, 'check', 'Brought back from a backup')`, entry, f.adminID, f.account, clientID, matter)

	if n := f.count(`SELECT balance_cents FROM core.trust_balance_cache WHERE matter_id = $1`, matter); n != -200_00 {
		t.Fatalf("rebuilt matter balance %d, want -20000", n)
	}
	if n := f.count(`SELECT COUNT(*) FROM core.trust_flags WHERE trust_entry_id = $1 AND matter_id = $2 AND resolved_at = 0`, string(entry), matter); n < 1 {
		t.Fatal("the brought-back withdrawal raised no below-zero flag")
	}
	f.admin.must(http.StatusOK, "GET", "/api/v1/me", nil)
}

func TestA05CarryoverRestoresOnlyLedgerDetail(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 15, 16, 0, 0, 0, time.UTC)
	f := newFin(t, func(c *Config) { c.Now = func() time.Time { return now } })
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/firm.time_zone", map[string]any{"value": "America/Chicago"})
	matter, client := f.matter("Restored receipt", "receipt@client.example", nil)
	entry, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Pool.Exec(`INSERT INTO trust_ledger (id,created_at,updated_at,created_by,trust_account_id,client_id,matter_id,entry_type,amount_cents,method,description)
VALUES ($1,$2,$2,$3,$4,$5,$6,'deposit',40000,'ach','Receipt without details')`, entry, now.UnixMicro(), f.adminID, f.account, client, matter); err != nil {
		t.Fatal(err)
	}
	if err := f.app.Trust.RebuildBalances(ctx); err != nil {
		t.Fatal(err)
	}
	checkCache := func(want int) {
		t.Helper()
		if got := f.count(`SELECT balance_cents FROM trust_balance_cache WHERE matter_id=$1 AND balance_day='2026-06-15'`, matter); got != want {
			t.Errorf("June 15 cache %d, want %d", got, want)
		}
	}
	checkAPI := func(want int64) {
		t.Helper()
		// The API omits groups with no spendable entries.
		var got int64
		for _, row := range items(t, f.atty.must(http.StatusOK, "GET", "/api/v1/trust/balances?matter_id="+matter, nil)) {
			if row["matter_id"] == matter {
				got = num(t, row, "balance_cents")
			}
		}
		if got != want {
			t.Errorf("trust API balance %d, want %d", got, want)
		}
	}
	checkCache(40000)
	checkAPI(40000)
	restartWithPreparedCarry(t, f, `INSERT INTO trust_ledger_details (id,created_at,created_by,ledger_id,check_number,effective_on,invoice_id)
VALUES ($1,$2,$3,$1,'','2026-06-16','')`, entry, now.UnixMicro(), f.adminID)

	checkCache(0)
	v, err := f.app.Practice.GetMatter(ctx, domain.SystemPrincipal(), domain.ID(matter))
	if err != nil || v.Glance.TrustCents != 0 {
		t.Errorf("At a Glance %v, want zero trust: %v", v.Glance, err)
	}
	preview := f.atty.must(http.StatusOK, "GET", "/api/v1/matters/"+matter+"/close-preview", nil)
	if strings.Contains(preview.body, "nonzero_trust") {
		t.Errorf("unexpected trust warning: %s", preview.body)
	}
	checkAPI(0)
	if err := f.app.Trust.VerifyBalances(ctx); err != nil {
		t.Error(err)
	}
}

// Older supervisors prepare the restored row without marking its owner's cache.
func restartWithPreparedCarry(t *testing.T, f *fin, statement string, args ...any) {
	t.Helper()
	if err := f.app.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	side, err := db.OpenPostgres(f.cfg.DatabaseURL, "core")
	if err != nil {
		t.Fatal(err)
	}
	defer side.Close()
	const gid = "togavsu-carry-test-w1-1"
	conn, err := side.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, statement, args...); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `PREPARE TRANSACTION '`+gid+`'`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = side.ExecContext(context.Background(), `ROLLBACK PREPARED '`+gid+`'`) }()

	// The real startup path asks the supervisor to confirm ownership of a
	// matching prepared transaction. Exercise that contract with a synthetic
	// supervisor rather than relying on an unconfigured production endpoint.
	seen := make(chan struct{})
	var once sync.Once
	inner := (&fakeSupervisor{dests: map[string]map[string]any{}}).handler(t)
	sup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/carryover-write-status" || r.Method != http.MethodGet {
			inner.ServeHTTP(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+supSecret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"active":true}`))
		once.Do(func() { close(seen) })
	}))
	t.Cleanup(sup.Close)
	f.cfg.SupervisorURL, f.cfg.SupervisorSecret = sup.URL, supSecret

	type opened struct {
		app *App
		err error
	}
	done := make(chan opened, 1)
	go func() {
		app, err := Open(ctx, f.cfg)
		done <- opened{app, err}
	}()
	select {
	case <-seen:
	case o := <-done:
		if o.app != nil {
			_ = o.app.Close()
		}
		t.Fatalf("core did not verify the active bring-back: %v", o.err)
	case <-time.After(45 * time.Second):
		t.Fatal("core did not ask the supervisor about the active bring-back")
	}
	select {
	case o := <-done:
		if o.app != nil {
			_ = o.app.Close()
		}
		t.Fatalf("the core started while the bring-back was still writing: %v", o.err)
	case <-time.After(3 * time.Second):
	}
	if _, err := side.ExecContext(ctx, `COMMIT PREPARED '`+gid+`'`); err != nil {
		t.Fatal(err)
	}
	o := <-done
	if o.err != nil {
		t.Fatal(o.err)
	}
	f.app = o.app
	h := o.app.Handler()
	f.handler.Store(&h)
}
