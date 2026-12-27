package trust

import (
	"strings"
	"testing"
)

func TestSpendableSQLNamesTheLedgerID(t *testing.T) {
	if got := asOfSQL("", "$1"); got != `NOT EXISTS (SELECT 1 FROM trust_ledger_details d WHERE d.ledger_id = trust_ledger.id AND d.effective_on > $1)` {
		t.Fatalf("bare as-of SQL %q", got)
	}
	if got := asOfSQL("l", "$1"); got != `NOT EXISTS (SELECT 1 FROM trust_ledger_details d WHERE d.ledger_id = l.id AND d.effective_on > $1)` {
		t.Fatalf("aliased as-of SQL %q", got)
	}
	if got := liveSpendableSQL("", "$1"); !strings.Contains(got, "trust_ledger.id") || !strings.Contains(got, "amount_cents < 0") || !strings.Contains(got, "orig.amount_cents < 0") {
		t.Fatalf("bare live spendable SQL %q", got)
	}
	if got := liveSpendableSQL("l", "$1"); !strings.Contains(got, "l.id") || !strings.Contains(got, "l.amount_cents < 0") || !strings.Contains(got, "orig.amount_cents < 0") {
		t.Fatalf("aliased live spendable SQL %q", got)
	}
}
