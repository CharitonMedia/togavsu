package trust

import (
	"context"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// clientWalls is memWalls with every matter counted as the client's own.
type clientWalls struct{ memWalls }

func (w clientWalls) View(ctx context.Context, p domain.Principal, matter domain.ID) (domain.WallView, error) {
	v, err := w.memWalls.View(ctx, p, matter)
	v.ClientMatter = true
	return v, err
}

// The client portal's trust ledger dates an entry by the firm's calendar day.
func TestPGClientLedgerDatesInFirmZone(t *testing.T) {
	e := newEnv(t)
	at := time.Date(2026, 1, 15, 3, 30, 0, 0, time.UTC)
	e.svc.now = func() time.Time { return at }
	e.svc.policy = domain.Policy{Walls: clientWalls{memWalls{e.practice}}}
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
