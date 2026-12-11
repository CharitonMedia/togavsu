package core

import (
	"fmt"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/db"
)

// The autopay lane's migrations (block 2240-2259) ship from internal/core/migrations, as
// the payment plans lane's 2220 and 2221 do, and not from internal/db/migrations:
// 2243 reads core.billing_records, which billing's migrations create, and every program
// and package test that applies db.Embedded() alone has no billing tables. This is the
// check TestRangesAndEmbedded makes for internal/db/migrations: each autopay version is
// in the autopay block, ships once from the core, and runs after the billing table it
// reads.
func TestAutopayMigrationsInCoreBlock(t *testing.T) {
	const task = "b3-pln-autopay"
	want := map[int]string{
		2240: "2240_invoice_autopay",
		2241: "2241_invoice_autopay_modules",
		2242: "2242_invoice_autopay_sync",
		2243: "2243_invoice_autopay_deposits",
		2244: "2244_invoice_autopay_settled",
		2245: "2245_invoice_autopay_sync_version",
	}
	lo, hi := 0, 0
	for _, r := range db.MigrationRanges() {
		if r.Task == task {
			lo, hi = r.Min, r.Max
		}
	}
	if lo != 2240 || hi != 2259 {
		t.Fatalf("autopay block is %d-%d", lo, hi)
	}
	inBlock := func(ms []db.Migration) map[int]string {
		out := map[int]string{}
		for _, m := range ms {
			if m.Version >= lo && m.Version <= hi {
				out[m.Version] = m.Name
			}
		}
		return out
	}

	own, err := coreMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ValidateMigrationVersions(own); err != nil {
		t.Fatal(err)
	}
	got := inBlock(own)
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("core autopay migrations %v, want %v", got, want)
	}
	for v, name := range got {
		if owner, ok := db.TaskForVersion(v); !ok || owner != task {
			t.Fatal(v, owner, name)
		}
	}

	base, err := db.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	if split := inBlock(base); len(split) != 0 {
		t.Fatalf("autopay migrations in internal/db/migrations too: %v", split)
	}

	all, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	if composed := inBlock(all); fmt.Sprint(composed) != fmt.Sprint(want) {
		t.Fatalf("composed core migrations hold %v in the autopay block, want %v", composed, want)
	}

	bill, err := billing.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	records := 0
	for _, m := range bill {
		if strings.Contains(m.SQL, "CREATE TABLE billing_records") {
			records = m.Version
		}
	}
	if records == 0 || records >= 2243 {
		t.Fatalf("billing_records is created by version %d, which must run before 2243 reads it", records)
	}
	for _, m := range own {
		if m.Version == 2243 && !strings.Contains(m.SQL, "core.billing_records") {
			t.Fatal("2243 no longer reads core.billing_records; recheck whether autopay's migrations can move to internal/db/migrations")
		}
	}
}
