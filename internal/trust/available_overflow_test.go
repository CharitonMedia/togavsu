package trust

import (
	"math"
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
