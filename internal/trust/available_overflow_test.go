package trust

import (
	"math"
	"math/big"
	"testing"
)

func TestDebitExceedsAvailableMinInt64(t *testing.T) {
	if !debitExceedsAvailable(42550, math.MinInt64) {
		t.Fatal("MinInt64 debit against 42550 must exceed available funds")
	}
	if debitExceedsAvailable(42550, -42550) {
		t.Fatal("exact available debit must post")
	}
	if !debitExceedsAvailable(42550, -42551) {
		t.Fatal("one cent over must exceed available funds")
	}
	if debitExceedsAvailable(0, 100) {
		t.Fatal("a credit is not an overdraft")
	}
	if !debitExceedsAvailable(0, math.MinInt64) {
		t.Fatal("MinInt64 debit against a zero balance must exceed available funds")
	}
	if !addOverflows(math.MaxInt64, 1) {
		t.Fatal("MaxInt64+1 must overflow")
	}
	if addOverflows(42550, math.MinInt64) {
		t.Fatal("42550+MinInt64 fits in int64")
	}
	if !addOverflows(math.MinInt64, -1) {
		t.Fatal("MinInt64-1 must overflow")
	}
}

func TestScopePartsTotalOverflow(t *testing.T) {
	parts := scopeParts{"m1": math.MaxInt64, "m2": 2}
	if _, err := parts.total(); err == nil {
		t.Fatal("MaxInt64+2 client parts must not wrap to a negative total")
	}
	ok := scopeParts{"m1": math.MaxInt64, "m2": 0}
	got, err := ok.total()
	if err != nil || got != math.MaxInt64 {
		t.Fatalf("MaxInt64 parts total %d %v", got, err)
	}
}

func TestScopePartsTotalOrderIndependent(t *testing.T) {
	parts := scopeParts{"m1": math.MaxInt64, "m2": 2, "m3": -2}
	for i := 0; i < 64; i++ {
		got, err := parts.total()
		if err != nil || got != math.MaxInt64 {
			t.Fatalf("run %d: {MaxInt64,+2,-2} total %d %v, want MaxInt64", i, got, err)
		}
	}
	restored := scopeParts{"m1": math.MaxInt64, "m2": 2, "m3": -1}
	for i := 0; i < 64; i++ {
		got, err := restored.total()
		if err == nil {
			t.Fatalf("run %d: {MaxInt64,+2,-1} fitted in int64 as %d", i, got)
		}
	}
}

func TestRefuseAggregateOverflow(t *testing.T) {
	max := new(big.Int).SetInt64(math.MaxInt64)
	if err := refuseAggregateOverflow("client", max, 2); err == nil {
		t.Fatal("MaxInt64+2 must overflow the client aggregate")
	}
	if err := refuseAggregateOverflow("account", max, 0); err != nil {
		t.Fatal(err)
	}
	over := new(big.Int).Add(max, big.NewInt(2))
	if err := refuseMatterPost(over, -1); err == nil {
		t.Fatal("withdrawing 1 from MaxInt64+2 must still overflow")
	}
	if err := refuseMatterPost(over, -3); err != nil {
		t.Fatalf("withdrawing 3 from MaxInt64+2 should fit: %v", err)
	}
}
