package core

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

// waitingOn blocks until n sessions of the core wait for a lock another session holds.
func waitingOn(t *testing.T, f *fin, n int) {
	t.Helper()
	for range 200 {
		if f.count(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) >= n {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("nothing waited for the lock")
}

// Money saved while its client is being taken off the matter, or out of the client role:
// the save passed its own party check and waits to write when the removal comes. The
// removal waits for it and is refused, so the client never leaves with money behind.
func TestPartyRemovalWaitsForMoneyBeingSaved(t *testing.T) {
	f, _ := pmsCore(t)
	su := f.superuser()
	defer su.Close()
	leave := map[string]func(party string) resp{
		"remove": func(party string) resp { return f.staff.do("DELETE", "/api/v1/matter-parties/"+party, nil) },
		"to witness": func(party string) resp {
			return f.staff.do("PATCH", "/api/v1/matter-parties/"+party, map[string]any{"role": "witness"})
		},
	}
	for how, out := range leave {
		for _, c := range []struct {
			name, hold string
			// block is what the save waits for after its party check.
			block string
			save  func(matter, client string) resp
		}{
			{"trust entry", "a trust balance of $90.00", `SELECT id FROM core.trust_accounts FOR UPDATE`, func(matter, client string) resp {
				return f.atty.do("POST", "/api/v1/trust-ledger", map[string]any{"trust_account_id": f.account, "client_id": client, "matter_id": matter,
					"entry_type": "deposit", "amount_cents": 90_00, "method": "cash", "description": "Synthetic deposit"})
			}},
			{"trust payment", "a trust balance of $90.00", `LOCK TABLE core.billing_records IN SHARE ROW EXCLUSIVE MODE`, func(matter, client string) resp {
				return f.atty.do("POST", "/api/v1/payments", map[string]any{"contact_id": client, "matter_id": matter, "amount_cents": 90_00,
					"destination": "trust", "trust_account_id": f.account, "method": "cash"})
			}},
			{"pending payment", "a pending payment of $90.00", `LOCK TABLE core.billing_records IN SHARE ROW EXCLUSIVE MODE`, func(matter, client string) resp {
				return f.atty.do("POST", "/api/v1/payments", map[string]any{"contact_id": client, "matter_id": matter, "amount_cents": 90_00,
					"destination": "operating", "method": "check", "status": "pending"})
			}},
		} {
			t.Run(how+" during a "+c.name, func(t *testing.T) {
				matter, client := f.matter("Raced "+how+" "+c.name, "", nil)
				party := partyIDs(t, f, matter)
				tx, err := su.Begin()
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				if _, err := tx.Exec(c.block); err != nil {
					t.Fatal(err)
				}
				saved, left := make(chan resp, 1), make(chan resp, 1)
				go func() { saved <- c.save(matter, client) }()
				waitingOn(t, f, 1)
				go func() { left <- out(party) }()
				select {
				case r := <-left:
					t.Fatalf("the client left while money was being saved: %d %s", r.code, r.body)
				case <-time.After(500 * time.Millisecond):
				}
				if err := tx.Rollback(); err != nil {
					t.Fatal(err)
				}
				if r := <-saved; r.code != http.StatusCreated {
					t.Fatalf("save: %d %s", r.code, r.body)
				}
				if r := <-left; r.code != http.StatusConflict || !strings.Contains(r.body, c.hold) {
					t.Fatalf("the client left after money was saved: %d %s", r.code, r.body)
				}
			})
		}
	}
}

// The other order: the client leaves while a deposit that passed its party check waits.
// The deposit checks again once it has the lock and is refused.
func TestMoneyIsRefusedOnceItsClientLeft(t *testing.T) {
	f, _ := pmsCore(t)
	su := f.superuser()
	defer su.Close()
	matter, client := f.matter("Left first", "", nil)
	party := partyIDs(t, f, matter)
	tx, err := su.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// The removal takes the billing and trust locks, then waits to commit. The entry waits
	// for the trust lock.
	if _, err := tx.Exec(`SELECT id FROM core.trust_accounts FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	left, saved := make(chan resp, 1), make(chan resp, 1)
	go func() { left <- f.staff.do("DELETE", "/api/v1/matter-parties/"+party, nil) }()
	waitingOn(t, f, 1)
	go func() {
		saved <- f.atty.do("POST", "/api/v1/trust-ledger", map[string]any{"trust_account_id": f.account, "client_id": client, "matter_id": matter,
			"entry_type": "deposit", "amount_cents": 90_00, "method": "cash", "description": "Synthetic deposit"})
	}()
	waitingOn(t, f, 2)
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	gone, entry := <-left, <-saved
	money := f.count(`SELECT count(*) FROM core.trust_ledger WHERE matter_id = $1`, matter)
	if gone.code == http.StatusNoContent && (entry.code != http.StatusBadRequest || money != 0) || gone.code == http.StatusConflict && money != 1 ||
		gone.code != http.StatusNoContent && gone.code != http.StatusConflict {
		t.Fatalf("removal %d %s, deposit %d %s, %d ledger rows", gone.code, gone.body, entry.code, entry.body, money)
	}
}

// LawPay is charging the client's card, for a deposit or to set up a plan, when someone
// takes them off the matter. The removal is refused until the money is recorded.
func TestPartyStaysWhileTheirCardIsCharged(t *testing.T) {
	for _, what := range []string{"deposit", "plan"} {
		t.Run(what, func(t *testing.T) {
			f, g := pmsCore(t)
			matter, contact := f.matter("Charged", "charged@example.test", nil)
			c := pmsClient(t, f, contact, "charged@example.test")
			party := partyIDs(t, f, matter)
			var during resp
			f.app.openLawPay(func(string, string) adapters.LawPay {
				return checkpointCharge{LawPay: g, before: func() { during = f.staff.do("DELETE", "/api/v1/matter-parties/"+party, nil) }}
			}, testKey)
			hold := "a trust balance of $"
			if what == "deposit" {
				c.must(http.StatusOK, "POST", "/api/v1/portal/pay", map[string]any{"token_id": fake.CardToken, "session_token": portalInit(t, c, matter, map[string]any{"amount_cents": 25_00})})
			} else {
				authorized(t, f, c, matter, map[string]any{"down_payment_cents": 300_00})
				hold = "payment plan for"
			}
			if during.code != http.StatusConflict || !strings.Contains(during.body, "a payment being made right now") {
				t.Fatalf("removal during the charge: %d %s", during.code, during.body)
			}
			refusedParty(t, f, matter, party, hold)
		})
	}
}
