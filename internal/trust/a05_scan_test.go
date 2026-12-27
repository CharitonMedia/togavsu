package trust

import "testing"

func TestSpendableSQLNamesTheLedgerID(t *testing.T) {
	if got := spendableSQL(""); got != `NOT EXISTS (SELECT 1 FROM trust_ledger_details d WHERE d.ledger_id = trust_ledger.id AND d.effective_on > ` {
		t.Fatalf("bare spendable SQL %q", got)
	}
	if got := spendableSQL("l"); got != `NOT EXISTS (SELECT 1 FROM trust_ledger_details d WHERE d.ledger_id = l.id AND d.effective_on > ` {
		t.Fatalf("aliased spendable SQL %q", got)
	}
}
