package trust

import (
	"context"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// clientMatters counts every matter as the client's own.
type clientMatters struct{}

func (clientMatters) View(context.Context, domain.Principal, domain.ID) (domain.MatterView, error) {
	return domain.MatterView{ClientMatter: true}, nil
}

// The client portal's trust ledger dates an entry by the day on the check or deposit
// slip, as the firm's own ledger does, however long afterward it was posted.
func TestPGClientLedgerDatesByEffectiveDay(t *testing.T) {
	e := newEnv(t)
	e.svc.now = func() time.Time { return time.Date(2026, 3, 2, 18, 0, 0, 0, time.UTC) }
	e.svc.policy = domain.Policy{Matters: clientMatters{}}
	in := e.in(TypeDeposit, 100)
	in.EffectiveOn = "2026-01-05"
	e.post(e.staff, in)
	u, err := e.users.Get(e.ctx, e.client.UserID)
	if err != nil {
		t.Fatal(err)
	}
	u.ContactID = e.clientID
	if err := e.users.Update(e.ctx, u); err != nil {
		t.Fatal(err)
	}
	rows, err := e.svc.ClientTrustLedger(e.ctx, e.client, e.matter.ID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("client ledger %v %v", rows, err)
	}
	if rows[0].Date != "2026-01-05" {
		t.Fatalf("date %s, want the deposit slip's 2026-01-05", rows[0].Date)
	}
}

// An entry with no such day is dated by the firm's calendar day it was posted.
func TestPGClientLedgerDatesInFirmZone(t *testing.T) {
	e := newEnv(t)
	at := time.Date(2026, 1, 15, 3, 30, 0, 0, time.UTC)
	e.svc.now = func() time.Time { return at }
	e.svc.policy = domain.Policy{Matters: clientMatters{}}
	e.post(e.staff, e.in(TypeDeposit, 100))
	u, err := e.users.Get(e.ctx, e.client.UserID)
	if err != nil {
		t.Fatal(err)
	}
	u.ContactID = e.clientID
	if err := e.users.Update(e.ctx, u); err != nil {
		t.Fatal(err)
	}
	date := func() string {
		t.Helper()
		rows, err := e.svc.ClientTrustLedger(e.ctx, e.client, e.matter.ID)
		if err != nil || len(rows) != 1 {
			t.Fatalf("client ledger %v %v", rows, err)
		}
		return rows[0].Date
	}
	if got := date(); got != "2026-01-15" {
		t.Fatalf("no zone: %s, want the UTC date", got)
	}
	if _, err := e.reg.Set(e.ctx, "firm.time_zone", "America/Chicago", e.admin); err != nil {
		t.Fatal(err)
	}
	if got := date(); got != "2026-01-14" {
		t.Fatalf("Chicago: %s, want 2026-01-14", got)
	}
}
