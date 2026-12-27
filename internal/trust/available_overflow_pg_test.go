package trust

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

const (
	maxInt64Cents   = "9223372036854775807"
	maxInt64PlusTwo = "9223372036854775809"
	maxInt64PlusOne = "9223372036854775808"
)

// TestPGAvailableFundsRejectAggregateOverflow: a matter-level funds check is not
// enough. Depositing MaxInt64 cents on one matter and then 2 cents on a second
// matter of the same client and trust account would overflow the client and
// account aggregates. That second deposit must be refused with no ledger row and
// no below-zero flag.
func TestPGAvailableFundsRejectAggregateOverflow(t *testing.T) {
	e := newEnv(t)
	m2 := e.newMatter("2026-0002", "Second Synthetic", "hourly", 0, e.clientID)
	srv := e.server(t)
	staff := e.as(t, srv, "staff")

	code, body, _ := staff.do("POST", "/api/v1/trust-ledger", e.in(TypeDeposit, math.MaxInt64))
	if code != http.StatusCreated {
		t.Fatalf("MaxInt64 deposit: HTTP %d %s", code, body)
	}

	onM2 := e.in(TypeDeposit, 2)
	onM2.MatterID = m2.ID
	before := e.count("trust_ledger")
	flagsBefore := e.count("trust_flags")
	code, body, _ = staff.do("POST", "/api/v1/trust-ledger", onM2)
	if code != http.StatusConflict && code != http.StatusBadRequest {
		t.Fatalf("2-cent deposit after MaxInt64: HTTP %d %s, want 400 or 409", code, body)
	}
	if n := e.count("trust_ledger"); n != before {
		t.Fatalf("overflow deposit inserted ledger rows: %d, want %d", n, before)
	}
	if n := e.count("trust_flags"); n != flagsBefore {
		t.Fatalf("overflow deposit inserted %d flags, want %d", n, flagsBefore)
	}
	assertSQLSum(t, e, e.clientID, "", maxInt64Cents)
	assertSQLSum(t, e, e.clientID, m2.ID, "0")
}

// TestPGAvailableFundsRejectRestoredAggregateOverflow: restored rows already
// summing to MaxInt64+2 must not wrap to MinInt64 or persist false below-zero
// flags when a 1-cent withdrawal is posted on the second matter.
func TestPGAvailableFundsRejectRestoredAggregateOverflow(t *testing.T) {
	e := newEnv(t)
	m2 := e.newMatter("2026-0002", "Second Synthetic", "hourly", 0, e.clientID)
	e.carriedOver(e.matter.ID, TypeDeposit, math.MaxInt64)
	e.carriedOver(m2.ID, TypeDeposit, 2)
	e.rebuild()
	assertSQLSum(t, e, e.clientID, "", maxInt64PlusTwo)

	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")
	wd := e.in(TypeWithdrawal, 1)
	wd.MatterID = m2.ID
	before := e.count("trust_ledger")
	flagsBefore := e.count("trust_flags")
	code, body, _ := attorney.do("POST", "/api/v1/trust-ledger", wd)
	if code == http.StatusCreated {
		var posted PostResult
		if err := json.Unmarshal(body, &posted); err != nil {
			t.Fatalf("legacy overflow withdrawal body %s", body)
		}
		if posted.Balances.ClientCents == math.MinInt64 || posted.Balances.AccountCents == math.MinInt64 {
			t.Fatalf("legacy overflow withdrawal wrapped aggregate balances to MinInt64: %+v", posted.Balances)
		}
		if posted.Balances.ClientCents < 0 || posted.Balances.AccountCents < 0 {
			t.Fatalf("legacy overflow withdrawal reported negative aggregates: %+v", posted.Balances)
		}
		assertSQLSum(t, e, e.clientID, "", maxInt64PlusOne)
	} else if code != http.StatusConflict && code != http.StatusBadRequest {
		t.Fatalf("legacy overflow withdrawal: HTTP %d %s, want refusal or a non-wrapping post", code, body)
	} else {
		if n := e.count("trust_ledger"); n != before {
			t.Fatalf("refused legacy overflow withdrawal inserted ledger rows: %d, want %d", n, before)
		}
		assertSQLSum(t, e, e.clientID, "", maxInt64PlusTwo)
	}
	if n := e.count("trust_flags"); n != flagsBefore {
		t.Fatalf("legacy overflow withdrawal persisted %d flags, want %d", n-flagsBefore, 0)
	}
	var wrapped int
	if err := e.db.QueryRowContext(e.ctx, `SELECT COUNT(*) FROM trust_flags WHERE balance_cents = $1`, int64(math.MinInt64)).Scan(&wrapped); err != nil {
		t.Fatal(err)
	}
	if wrapped != 0 {
		t.Fatalf("legacy overflow withdrawal persisted %d MinInt64 flags", wrapped)
	}
}

// TestPGAvailableFundsRestoredCancelingPartsAllowWithdrawal: restored matter
// balances MaxInt64, +2 and -1 sum to MaxInt64+1. A 1-cent withdrawal brings the
// client and account totals back to MaxInt64 and must post on every map order.
func TestPGAvailableFundsRestoredCancelingPartsAllowWithdrawal(t *testing.T) {
	for i := 0; i < 8; i++ {
		t.Run(fmt.Sprintf("map-order-%d", i), func(t *testing.T) {
			e := newEnv(t)
			m2 := e.newMatter("2026-0002", "Second Synthetic", "hourly", 0, e.clientID)
			m3 := e.newMatter("2026-0003", "Third Synthetic", "hourly", 0, e.clientID)
			e.carriedOver(e.matter.ID, TypeDeposit, math.MaxInt64)
			e.carriedOver(m2.ID, TypeDeposit, 2)
			e.carriedOver(m3.ID, TypeWithdrawal, -1)
			e.rebuild()
			assertSQLSum(t, e, e.clientID, "", maxInt64PlusOne)

			for n := 0; n < 16; n++ {
				if _, err := e.svc.balances(e.ctx, e.account, e.clientID, m2.ID); err == nil {
					t.Fatalf("balances %d: restored MaxInt64+1 client total must not fit in int64", n)
				}
			}

			srv := e.server(t)
			attorney := e.as(t, srv, "attorney")
			wd := e.in(TypeWithdrawal, 1)
			wd.MatterID = m2.ID
			code, body, _ := attorney.do("POST", "/api/v1/trust-ledger", wd)
			if code != http.StatusCreated {
				t.Fatalf("1-cent withdrawal after MaxInt64,+2,-1: HTTP %d %s", code, body)
			}
			var posted PostResult
			if err := json.Unmarshal(body, &posted); err != nil {
				t.Fatalf("withdrawal body %s", body)
			}
			if posted.Balances.ClientCents != math.MaxInt64 || posted.Balances.AccountCents != math.MaxInt64 {
				t.Fatalf("withdrawal balances %+v, want client and account MaxInt64", posted.Balances)
			}
			assertSQLSum(t, e, e.clientID, "", maxInt64Cents)
			assertSQLSum(t, e, e.clientID, m2.ID, "1")
		})
	}
}

// TestPGRebuildFlagsOverdrawnMatterWhenAggregateOverflows: restored matter
// balances MaxInt64, +3 and -1 overflow the client and account totals, but the
// -1 matter is still below zero. Rebuild must flag that matter and must not
// raise false below-zero flags for the positive overflowing aggregates.
func TestPGRebuildFlagsOverdrawnMatterWhenAggregateOverflows(t *testing.T) {
	e := newEnv(t)
	m2 := e.newMatter("2026-0002", "Second Synthetic", "hourly", 0, e.clientID)
	m3 := e.newMatter("2026-0003", "Third Synthetic", "hourly", 0, e.clientID)
	e.carriedOver(e.matter.ID, TypeDeposit, math.MaxInt64)
	e.carriedOver(m2.ID, TypeDeposit, 3)
	overdrawn := e.carriedOver(m3.ID, TypeWithdrawal, -1)
	e.rebuild()
	assertSQLSum(t, e, e.clientID, "", maxInt64PlusTwo)
	assertSQLSum(t, e, e.clientID, m3.ID, "-1")

	if n := e.count("trust_balance_checks"); n != 0 {
		t.Fatalf("%d checks left after rebuild flags", n)
	}
	flags := e.openFlags()
	if len(flags) != 1 || flags[0].Scope != ScopeMatter || flags[0].MatterID != m3.ID || flags[0].TrustEntryID != overdrawn || flags[0].BalanceCents != -1 {
		t.Fatalf("rebuild flags %+v, want one matter flag on the -1 matter", flags)
	}
	for _, f := range flags {
		if f.Scope == ScopeClient || f.Scope == ScopeAccount {
			t.Fatalf("positive overflowing aggregate got a below-zero flag: %+v", f)
		}
		if f.BalanceCents >= 0 {
			t.Fatalf("below-zero flag with non-negative balance: %+v", f)
		}
	}
}

func assertSQLSum(t *testing.T, e *env, client domain.ID, matter domain.ID, want string) {
	t.Helper()
	q := `SELECT COALESCE(SUM(amount_cents), 0)::text FROM trust_ledger WHERE client_id = $1`
	args := []any{string(client)}
	if !matter.IsZero() {
		q += ` AND matter_id = $2`
		args = append(args, string(matter))
	}
	var got string
	if err := e.db.QueryRowContext(e.ctx, q, args...).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("SQL sum %s, want %s", got, want)
	}
}
