package core

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// TestA05UpgradeFromOriginMainAllowsReversalType applies origin/main through
// migration 2600, then the rest of this release. New reversals must be able to
// store entry_type reversal after that upgrade, not as an out-of-order 400-range
// version.
func TestA05UpgradeFromOriginMainAllowsReversalType(t *testing.T) {
	ctx := context.Background()
	adminDSN := testDSN(t)
	dsn := testkit.AppRole(t, adminDSN)
	plain, err := db.OpenPostgres(adminDSN, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = plain.Close() })
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	var reversal db.Migration
	var before []db.Migration
	for _, m := range ms {
		if strings.Contains(m.Name, "reversal_entry_type") {
			reversal = m
		}
		if m.Version <= 2600 {
			before = append(before, m)
		}
	}
	if reversal.Version == 0 {
		t.Fatal("this release has no reversal entry_type migration")
	}
	if reversal.Version <= 2600 {
		t.Fatalf("reversal migration version %d is not after origin/main 2600", reversal.Version)
	}
	if task, ok := db.TaskForVersion(reversal.Version); !ok || task != "a05-future-trust-reversals" {
		t.Fatalf("reversal version %d task %q", reversal.Version, task)
	}
	has2600 := false
	for _, m := range before {
		if m.Version == 2600 {
			has2600 = true
		}
		if m.Version > 2600 {
			t.Fatalf("origin/main baseline includes later migration %d %s", m.Version, m.Name)
		}
	}
	if !has2600 {
		t.Fatal("baseline must include origin/main through migration 2600")
	}
	pool, err := db.OpenPostgres(dsn, "core")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	var role string
	if err := pool.QueryRowContext(ctx, "SELECT current_user").Scan(&role); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ApplySealed(ctx, plain, role, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: before}); err != nil {
		t.Fatalf("origin/main through 2600: %v", err)
	}
	var beforeDef string
	if err := pool.QueryRowContext(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'trust_ledger_entry_type_check'`).Scan(&beforeDef); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(beforeDef, "reversal") {
		t.Fatalf("origin/main already allows reversal: %s", beforeDef)
	}
	// A cache carried through 2600 has no record of its cutoff day.
	for _, stmt := range []string{
		`INSERT INTO trust_accounts (id,created_at,updated_at,created_by,bank,name,iolta,last_four,active)
		 VALUES ('account',1,1,'actor','Bank','Trust',1,'4242',1)`,
		`INSERT INTO trust_ledger (id,created_at,updated_at,created_by,trust_account_id,client_id,matter_id,entry_type,amount_cents,method,description)
		 VALUES ('receipt',1,1,'actor','account','client','matter','deposit',40000,'ach','Legacy deposit')`,
		`INSERT INTO trust_balance_cache (id,created_at,updated_at,created_by,trust_account_id,client_id,matter_id,balance_cents)
		 VALUES ('balance',1,1,'actor','account','client','matter',40000)`,
	} {
		if _, err := pool.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	applied, err := db.ApplySealedVersions(ctx, plain, role, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms})
	if err != nil {
		t.Fatalf("upgrade from origin/main applied %v: %v", applied, err)
	}
	found := false
	for _, v := range applied {
		if v == reversal.Version {
			found = true
		}
		if v <= 2600 {
			t.Fatalf("upgrade reapplied origin/main version %d in %v", v, applied)
		}
	}
	if !found {
		t.Fatalf("upgrade applied %v, want reversal version %d", applied, reversal.Version)
	}
	var def string
	if err := pool.QueryRowContext(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'trust_ledger_entry_type_check'`).Scan(&def); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(def, "reversal") {
		t.Fatalf("entry type check after upgrade: %s", def)
	}
	var day string
	if err := pool.QueryRowContext(ctx, "SELECT balance_day FROM trust_balance_cache WHERE id='balance'").Scan(&day); err != nil || day != "" {
		t.Fatalf("legacy balance day %q: %v", day, err)
	}
	app, err := Open(ctx, Config{SetupLog: testkit.SetupLog(t), DatabaseURL: dsn, Key: testKey, Domain: "firm.example", MailEvery: -1, DataDir: t.TempDir(),
		Now: func() time.Time { return time.Date(2026, 6, 16, 17, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if err := pool.QueryRowContext(ctx, "SELECT balance_day FROM trust_balance_cache WHERE id='balance' AND balance_cents=40000").Scan(&day); err != nil || day != "2026-06-16" {
		t.Fatalf("backfilled balance day %q: %v", day, err)
	}
	if rows := app.Store.TrustBalances(); len(rows) != 1 || rows[0].BalanceCents != 40000 {
		t.Fatalf("upgraded practice balances: %v", rows)
	}
	if err := app.Trust.VerifyBalances(ctx); err != nil {
		t.Fatal(err)
	}
}

func a05OriginMainSchema(t *testing.T) (ctx context.Context, adminDSN, dsn string, pool *sql.DB, ms []db.Migration) {
	t.Helper()
	ctx = context.Background()
	adminDSN = testDSN(t)
	dsn = testkit.AppRole(t, adminDSN)
	plain, err := db.OpenPostgres(adminDSN, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = plain.Close() })
	ms, err = migrations()
	if err != nil {
		t.Fatal(err)
	}
	var before []db.Migration
	has2600 := false
	for _, m := range ms {
		if m.Version <= 2600 {
			before = append(before, m)
		}
		if m.Version == 2600 {
			has2600 = true
		}
	}
	if !has2600 {
		t.Fatal("baseline must include origin/main through migration 2600")
	}
	pool, err = db.OpenPostgres(dsn, "core")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	var role string
	if err := pool.QueryRowContext(ctx, "SELECT current_user").Scan(&role); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ApplySealed(ctx, plain, role, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: before}); err != nil {
		t.Fatalf("origin/main through 2600: %v", err)
	}
	return ctx, adminDSN, dsn, pool, ms
}

func a05SeedOriginMainOwner(t *testing.T, ctx context.Context, pool *sql.DB, cacheCents int64, rows [][6]string) {
	t.Helper()
	if _, err := pool.ExecContext(ctx, `INSERT INTO trust_accounts (id,created_at,updated_at,created_by,bank,name,iolta,last_four,active)
		 VALUES ('account',1,1,'actor','Bank','Trust',1,'4242',1)`); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		id, effective, typ, amount, desc, reverses := row[0], row[1], row[2], row[3], row[4], row[5]
		var rev any
		if reverses != "" {
			rev = reverses
		}
		if _, err := pool.ExecContext(ctx, `INSERT INTO trust_ledger (id,created_at,updated_at,created_by,trust_account_id,client_id,matter_id,entry_type,amount_cents,method,description,reverses_id)
			VALUES ($1,1,1,'actor','account','client','matter',$2,$3,'ach',$4,$5)`, id, typ, amount, desc, rev); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.ExecContext(ctx, `INSERT INTO trust_ledger_details (id,created_at,created_by,ledger_id,check_number,effective_on,invoice_id)
			VALUES ($1,1,'actor',$1,'',$2,'')`, id, effective); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.ExecContext(ctx, `INSERT INTO trust_balance_cache (id,created_at,updated_at,created_by,trust_account_id,client_id,matter_id,balance_cents)
		VALUES ('balance',1,1,'actor','account','client','matter',$1)`, cacheCents); err != nil {
		t.Fatal(err)
	}
}

func a05FinishUpgrade(t *testing.T, ctx context.Context, adminDSN string, pool *sql.DB, ms []db.Migration) {
	t.Helper()
	plain, err := db.OpenPostgres(adminDSN, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = plain.Close() })
	var role string
	if err := pool.QueryRowContext(ctx, "SELECT current_user").Scan(&role); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ApplySealedVersions(ctx, plain, role, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms}); err != nil {
		t.Fatalf("upgrade from origin/main: %v", err)
	}
	var day string
	if err := pool.QueryRowContext(ctx, "SELECT balance_day FROM trust_balance_cache WHERE id='balance'").Scan(&day); err != nil || day != "" {
		t.Fatalf("legacy balance day %q: %v", day, err)
	}
}

func a05OpenUpgraded(t *testing.T, dsn string, now time.Time) *App {
	t.Helper()
	app, err := Open(context.Background(), Config{SetupLog: testkit.SetupLog(t), DatabaseURL: dsn, Key: testKey, Domain: "firm.example", MailEvery: -1, DataDir: dataDir(t, dsn),
		Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	return app
}

func a05AssertUpgradedSpendable(t *testing.T, ctx context.Context, app *App, pool *sql.DB, want int64, day string) {
	t.Helper()
	var cents int64
	var gotDay string
	if err := pool.QueryRowContext(ctx, "SELECT balance_cents, balance_day FROM trust_balance_cache WHERE id='balance'").Scan(&cents, &gotDay); err != nil {
		t.Fatal(err)
	}
	if cents != want {
		t.Fatalf("SQL cache %d, want %d", cents, want)
	}
	if gotDay != day {
		t.Fatalf("balance day %q, want %q", gotDay, day)
	}
	if rows := app.Store.TrustBalances(); len(rows) != 1 || int64(rows[0].BalanceCents) != want {
		t.Fatalf("practice balances %v, want %d", rows, want)
	}
	if err := app.Trust.VerifyBalances(ctx); err != nil {
		t.Fatal(err)
	}
}

// Case A: origin/main counted a leftover June 16 withdrawal immediately, then
// counted its reversal. After 2600 -> 2620 -> 2621 the undated cache must
// restart at $200 on June 15 and stay $200 after midnight on June 16.
func TestA05UpgradeReversedFutureDebitSyncsSpendableFunds(t *testing.T) {
	ctx, adminDSN, dsn, pool, ms := a05OriginMainSchema(t)
	a05SeedOriginMainOwner(t, ctx, pool, 20000, [][6]string{
		{"deposit", "2026-06-15", "deposit", "20000", "June 15 receipt", ""},
		{"withdraw", "2026-06-16", "withdrawal", "-5000", "June 16 withdrawal", ""},
		{"reversal", "2026-06-15", "withdrawal", "5000", "June 15 reversal of June 16 withdrawal", "withdraw"},
	})
	a05FinishUpgrade(t, ctx, adminDSN, pool, ms)
	june15 := time.Date(2026, 6, 15, 17, 0, 0, 0, time.UTC)
	app := a05OpenUpgraded(t, dsn, june15)
	a05AssertUpgradedSpendable(t, ctx, app, pool, 20000, "2026-06-15")
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	app = a05OpenUpgraded(t, dsn, time.Date(2026, 6, 16, 17, 0, 0, 0, time.UTC))
	a05AssertUpgradedSpendable(t, ctx, app, pool, 20000, "2026-06-16")
}

// Case B: origin/main stored a June 15 linked -$400 reversal of a June 16
// receipt and kept $200 available. Startup must not rewrite that cache to -$200.
func TestA05UpgradeLegacyFutureReceiptReversalSyncsSpendableFunds(t *testing.T) {
	ctx, adminDSN, dsn, pool, ms := a05OriginMainSchema(t)
	a05SeedOriginMainOwner(t, ctx, pool, 20000, [][6]string{
		{"deposit", "2026-06-15", "deposit", "20000", "June 15 receipt", ""},
		{"future", "2026-06-16", "deposit", "40000", "June 16 receipt", ""},
		{"reversal", "2026-06-15", "deposit", "-40000", "June 15 reversal of June 16 receipt", "future"},
	})
	a05FinishUpgrade(t, ctx, adminDSN, pool, ms)
	app := a05OpenUpgraded(t, dsn, time.Date(2026, 6, 15, 17, 0, 0, 0, time.UTC))
	a05AssertUpgradedSpendable(t, ctx, app, pool, 20000, "2026-06-15")
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	app = a05OpenUpgraded(t, dsn, time.Date(2026, 6, 16, 17, 0, 0, 0, time.UTC))
	a05AssertUpgradedSpendable(t, ctx, app, pool, 20000, "2026-06-16")
}

// Case C: a dated cache mismatch after 2621 must survive restart and still fail
// VerifyBalances. Empty origin/main days are backfilled; stamped days are not.
func TestA05UpgradeTamperedDatedCacheStillFailsVerify(t *testing.T) {
	ctx, adminDSN, dsn, pool, ms := a05OriginMainSchema(t)
	a05SeedOriginMainOwner(t, ctx, pool, 0, [][6]string{
		{"future", "2026-06-16", "deposit", "40000", "June 16 receipt", ""},
	})
	a05FinishUpgrade(t, ctx, adminDSN, pool, ms)
	app := a05OpenUpgraded(t, dsn, time.Date(2026, 6, 15, 17, 0, 0, 0, time.UTC))
	a05AssertUpgradedSpendable(t, ctx, app, pool, 0, "2026-06-15")
	if _, err := pool.ExecContext(ctx, `UPDATE trust_balance_cache SET balance_cents=40000 WHERE id='balance' AND balance_day='2026-06-15'`); err != nil {
		t.Fatal(err)
	}
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	app = a05OpenUpgraded(t, dsn, time.Date(2026, 6, 15, 17, 0, 0, 0, time.UTC))
	var cents int64
	var day string
	if err := pool.QueryRowContext(ctx, "SELECT balance_cents, balance_day FROM trust_balance_cache WHERE id='balance'").Scan(&cents, &day); err != nil {
		t.Fatal(err)
	}
	if cents != 40000 || day != "2026-06-15" {
		t.Fatalf("restart overwrote tampered cache %d on %s", cents, day)
	}
	if err := app.Trust.VerifyBalances(ctx); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("VerifyBalances after tampered restart: %v", err)
	}
}

func TestA05LegacyJune15ReversalOfFutureReceiptKeepsGlance(t *testing.T) {
	june15 := time.Date(2026, 6, 16, 4, 59, 0, 0, time.UTC)
	var clock atomic.Int64
	clock.Store(june15.Unix())
	f := newFin(t, func(c *Config) { c.Now = func() time.Time { return time.Unix(clock.Load(), 0).UTC() } })
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/firm.time_zone", map[string]any{"value": "America/Chicago"})
	matter, client := f.matter("Legacy future receipt reversal", "legacy.receipt@client.example", nil)
	f.post(f.staff, matter, client, "deposit", 200_00)

	future, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	reversal, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	stamp := june15.UnixMicro()
	if _, err := f.app.Pool.Exec(`INSERT INTO trust_ledger (id,created_at,updated_at,created_by,trust_account_id,client_id,matter_id,entry_type,amount_cents,method,description)
 VALUES ($1,$2,$2,$3,$4,$5,$6,'deposit',40000,'ach','Leftover June 16 receipt')`, future, stamp, f.adminID, f.account, client, matter); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Pool.Exec(`INSERT INTO trust_ledger_details (id,created_at,created_by,ledger_id,check_number,effective_on,invoice_id)
 VALUES ($1,$2,$3,$1,'','2026-06-16','')`, future, stamp, f.adminID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Pool.Exec(`INSERT INTO trust_ledger (id,created_at,updated_at,created_by,trust_account_id,client_id,matter_id,entry_type,amount_cents,method,description,reverses_id)
 VALUES ($1,$2,$2,$3,$4,$5,$6,'deposit',-40000,'ach','Legacy June 15 reversal of June 16 receipt',$7)`, reversal, stamp, f.adminID, f.account, client, matter, future); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Pool.Exec(`INSERT INTO trust_ledger_details (id,created_at,created_by,ledger_id,check_number,effective_on,invoice_id)
 VALUES ($1,$2,$3,$1,'','2026-06-15','')`, reversal, stamp, f.adminID); err != nil {
		t.Fatal(err)
	}
	if err := f.app.Trust.RebuildBalances(ctx); err != nil {
		t.Fatal(err)
	}

	assert := func(want int64) {
		t.Helper()
		var got int64
		if err := f.app.Pool.QueryRow("SELECT balance_cents FROM trust_balance_cache WHERE matter_id=$1", matter).Scan(&got); err != nil || got != want {
			t.Fatalf("SQL cache %d, want %d: %v", got, want, err)
		}
		data := items(t, f.atty.must(http.StatusOK, "GET", "/api/v1/trust/balances?matter_id="+matter, nil))
		var api int64
		for _, r := range data {
			if r["matter_id"] == matter {
				api = int64(r["balance_cents"].(float64))
			}
		}
		if api != want {
			t.Fatalf("balances %v, want %d", data, want)
		}
		v, err := f.app.Practice.GetMatter(ctx, domain.SystemPrincipal(), domain.ID(matter))
		if err != nil || int64(v.Glance.TrustCents) != want {
			t.Fatalf("At a Glance %v, want %d: %v", v.Glance, want, err)
		}
		if err := f.app.Trust.VerifyBalances(ctx); err != nil {
			t.Fatal(err)
		}
	}

	assert(20000)
	clock.Store(time.Date(2026, 6, 16, 5, 0, 0, 0, time.UTC).Unix())
	assert(20000)
}
