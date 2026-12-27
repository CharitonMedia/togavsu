package trust

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

func TestPGA05RolloverRetriesFailedOwner(t *testing.T) {
	for _, failAt := range []int{1, 2} {
		t.Run([]string{"first", "second"}[failAt-1], func(t *testing.T) {
			e := newEnv(t)
			a05FreezeChicago(t, e)
			original := e.matter
			a05InsertLedger(t, e, TypeDeposit, 40000, "2026-06-16", "June 16", nil)
			if failAt == 2 {
				e.matter = e.newMatter("2026-0002", "Second", "hourly", 0, e.clientID)
				a05InsertLedger(t, e, TypeDeposit, 40000, "2026-06-16", "June 16", nil)
				e.matter = original
			}
			e.rebuild()
			_, yesterday := a05CacheCents(t, e, e.matter.ID)
			e.svc.now = func() time.Time { return time.Date(2026, 6, 16, 5, 0, 0, 0, time.UTC) }
			outage := errors.New("practice unavailable")
			var attempts []domain.ID
			sink := e.svc.sink
			e.svc.sink = func(ctx context.Context, row domain.TrustBalance) error {
				attempts = append(attempts, row.MatterID)
				if len(attempts) == failAt {
					return outage
				}
				return sink(ctx, row)
			}
			refresh := func() error {
				if failAt == 1 {
					return e.svc.VerifyBalances(e.ctx)
				}
				_, err := e.svc.Balances(e.ctx, e.attorney, EntryFilter{})
				return err
			}
			check := func(id domain.ID, want int64) {
				t.Helper()
				got, at := a05CacheCents(t, e, id)
				if got != want || want == 0 && !at.Equal(yesterday) {
					t.Fatalf("cache %s: %d at %v, want %d", id, got, at, want)
				}
				var last *domain.TrustBalance
				for i := range e.sunk {
					if e.sunk[i].MatterID == id {
						last = &e.sunk[i]
					}
				}
				if last == nil || int64(last.BalanceCents) != want {
					t.Fatalf("practice %s: %+v, want %d", id, last, want)
				}
			}
			if err := refresh(); !errors.Is(err, outage) {
				t.Fatalf("first attempt: %v", err)
			}
			failed := attempts[failAt-1]
			check(failed, 0)
			if failAt == 2 {
				check(attempts[0], 40000)
			}
			if err := refresh(); err != nil {
				t.Fatal(err)
			}
			if len(attempts) != failAt+1 || attempts[failAt] != failed {
				t.Fatalf("attempts %v", attempts)
			}
			for _, id := range attempts {
				check(id, 40000)
			}
		})
	}
}

func TestPGA05LiveRolloverPreservesCorruptCache(t *testing.T) {
	e := newEnv(t)
	a05FreezeChicago(t, e)
	a05InsertLedger(t, e, TypeDeposit, 40000, "2026-06-16", "June 16", nil)
	e.rebuild()
	_, stamp := a05CacheCents(t, e, e.matter.ID)
	if _, err := e.db.Exec("UPDATE trust_balance_cache SET balance_cents=40000"); err != nil {
		t.Fatal(err)
	}
	e.svc.now = func() time.Time { return time.Date(2026, 6, 16, 5, 0, 0, 0, time.UTC) }
	_, err := e.svc.Balances(e.ctx, e.attorney, EntryFilter{})
	for _, err := range []error{err, e.svc.VerifyBalances(e.ctx)} {
		if err == nil || !strings.Contains(err.Error(), "does not match") {
			t.Fatalf("corruption missed: %v", err)
		}
	}
	if cents, updated := a05CacheCents(t, e, e.matter.ID); cents != 40000 || !updated.Equal(stamp) {
		t.Fatalf("overwrote corrupt cache %d at %v", cents, updated)
	}
	if got, _ := e.lastSunk(); got != 0 {
		t.Fatalf("published corrupt row %v", got)
	}
}

func TestPGA05HTMLAndSignedReportCutoffs(t *testing.T) {
	e := newEnv(t)
	today, yesterday, _ := a05FreezeChicago(t, e)
	in := e.in(TypeDeposit, 40000)
	in.Description, in.Method, in.EffectiveOn = "Cutoff receipt", "ach", today
	e.post(e.staff, in)
	attorney := e.as(t, e.server(t), "attorney")
	get := func(path string, want int) string {
		t.Helper()
		code, body := a05HTTPStatus(t, attorney, path)
		if code != want {
			t.Fatalf("%s: got %d, want %d: %.300s", path, code, want, body)
		}
		return string(body)
	}
	bad := func(path string) {
		t.Helper()
		for _, query := range []string{"to_date=bogus", "as_of=bogus", "to_date=" + today + "&as_of=" + yesterday, "as_of=" + today + "&as_of=bogus"} {
			get(path+"?"+query, 400)
		}
	}
	worksheet := "/trust/bank/" + string(e.account) + "/worksheet"
	for _, path := range []string{"/trust/ledger", "/trust/matters/" + string(e.matter.ID), worksheet} {
		for _, key := range []string{"as_of", "to_date"} {
			for _, day := range []string{yesterday, today} {
				body := get(path+"?"+key+"="+day, 200)
				if strings.HasPrefix(path, "/trust/matters/") {
					if !strings.Contains(body, "to_date="+day) || !strings.Contains(body, "Trust balance as of "+day) || strings.Contains(body, ">400.00<") != (day == today) {
						t.Fatalf("wrong matter balance or CSV cutoff on %s", day)
					}
				}
				if strings.Contains(body, "Cutoff receipt") != (day == today) {
					t.Fatalf("%s %s=%s wrong entries", path, key, day)
				}
			}
		}
		bad(path)
	}
	bad("/trust/balances")
	apiWorksheet := "/api/v1/trust/accounts/" + string(e.account) + "/worksheet"
	get(apiWorksheet+"?end="+today+"&as_of="+today, 200)
	get(apiWorksheet+"?end="+today+"&to_date="+yesterday, 400)
	get(apiWorksheet+"?as_of="+today, 400)
	for _, path := range []string{"trust-balances?", "trust-client-ledger?client_id=" + string(e.clientID) + "&", "trust-account-ledger?trust_account_id=" + string(e.account) + "&", "reconciliations?"} {
		for _, format := range []string{"html", "pdf"} {
			get("/api/v1/reports/"+path+"format="+format, 400)
		}
	}
	get(worksheet+"?end="+today+"&to_date="+yesterday, 400)
	get(worksheet+"?end=bogus", 400)
	zero := int64(0)
	rec, err := e.svc.Reconcile(e.ctx, e.attorney, ReconcileInput{TrustAccountID: e.account, StatementOn: today, StatementBalanceCents: &zero}, "")
	if err != nil {
		t.Fatal(err)
	}
	e.withReports()
	if _, err := e.sign(e.attorney, rec.ID, "synthetic"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/trust/reconciliation", "/api/v1/reports/reconciliations"} {
		bad(path)
		if strings.Contains(get(path+"?to_date="+yesterday, 200), string(rec.ID)) || !strings.Contains(get(path+"?as_of="+today, 200), string(rec.ID)) {
			t.Fatalf("%s incorrect history", path)
		}
	}
	detail := "/trust/reconciliations/" + string(rec.ID)
	bad(detail)
	get(detail+"?to_date="+yesterday, 400)
	get(detail+"?as_of="+today, 200)
	for _, path := range []string{detail + "/report", "/api/v1" + detail + "/report"} {
		bad(path)
		for _, format := range []string{"pdf", "csv"} {
			get(path+"?format="+format+"&to_date="+yesterday, 400)
			get(path+"?format="+format+"&as_of="+today, 200)
		}
	}
}

// The first reader runs rollover. Concurrent readers must wait for its sink,
// and subsequent checks on the same firm day must not acquire a connection.
func TestPGA05ConcurrentRolloverAndSameDayFastPath(t *testing.T) {
	e := newEnv(t)
	a05FreezeChicago(t, e)
	a05InsertLedger(t, e, TypeDeposit, 40000, "2026-06-16", "June 16", nil)
	e.rebuild()
	if err := e.svc.RefreshBalances(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.svc.now = func() time.Time { return time.Date(2026, 6, 16, 5, 0, 0, 0, time.UTC) }
	e.svc.db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(e.ctx, 5*time.Second)
	defer cancel()
	errs := make(chan error, 16)
	for range cap(errs) {
		go func() {
			if err := e.svc.RefreshBalances(ctx); err != nil {
				errs <- err
				return
			}
			if last, n := e.lastSunk(); last != 40000 || n != 2 {
				errs <- errors.New("expected exactly one delivery after rebuild")
				return
			}
			errs <- nil
		}()
	}
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	conn, err := e.svc.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	before := e.svc.db.Stats().WaitCount
	for range 1000 {
		if err := e.svc.RefreshBalances(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.svc.db.Stats().WaitCount - before; n != 0 {
		t.Fatalf("same-day checks requested a connection %d times", n)
	}
}

// A practice writer owns its mutex and needs the only connection. Rollover
// has to give it back before waiting for that writer to finish.
func TestPGA05RolloverYieldsToPracticeWriter(t *testing.T) {
	e := newEnv(t)
	a05FreezeChicago(t, e)
	a05InsertLedger(t, e, TypeDeposit, 40000, "2026-06-16", "June 16", nil)
	store, err := practice.OpenDurable(e.ctx, e.db, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.svc.sink = store.PutTrust
	e.rebuild()
	e.svc.now = func() time.Time { return time.Date(2026, 6, 16, 5, 0, 0, 0, time.UTC) }
	e.db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(e.ctx, 5*time.Second)
	defer cancel()
	busy := make(chan struct{}, 1)
	e.svc.sink = func(ctx context.Context, row domain.TrustBalance) error {
		err := store.PutTrust(ctx, row)
		if errors.Is(err, practice.ErrTrustSinkBusy) {
			busy <- struct{}{}
		}
		return err
	}
	_, finish := store.Begin(ctx)
	result := make(chan error, 1)
	go func() { result <- e.svc.RefreshBalances(ctx) }()
	select {
	case <-busy:
		err = e.db.PingContext(ctx)
	case <-ctx.Done():
		err = ctx.Err()
	}
	if err := finish(err); err != nil {
		t.Fatalf("practice writer blocked: %v", err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if rows := store.TrustBalances(); len(rows) != 1 || rows[0].BalanceCents != 40000 {
		t.Fatalf("practice copy %+v", rows)
	}
}

func BenchmarkA05SameDayRefresh(b *testing.B) {
	now := time.Now()
	s := &Service{now: time.Now, checkedFrom: now, checkedUntil: now.Add(time.Hour)}
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		if err := s.RefreshBalances(ctx); err != nil {
			b.Fatal(err)
		}
	}
}
