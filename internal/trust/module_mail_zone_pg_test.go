package trust

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// captureSender records each address and refuses the mail, so no mail.sent event is
// written for the memory-only matter.
type captureSender struct{ to []string }

func (c *captureSender) Send(_ context.Context, to, _, _ string) error {
	c.to = append(c.to, to)
	return errors.New("test sender keeps the mail")
}

// TestPGModuleMailPrimaryEmailUsesFirmDate: at 9:30 p.m. in Chicago it is already the
// next day in UTC. Module mail picks the client's primary email by the firm's date, so
// the address that ends at midnight Chicago time still gets the mail.
func TestPGModuleMailPrimaryEmailUsesFirmDate(t *testing.T) {
	e := newEnv(t)
	at := time.Date(2026, 11, 18, 3, 30, 0, 0, time.UTC) // 2026-11-17 21:30 in Chicago
	e.svc.now = func() time.Time { return at }
	sender := &captureSender{}
	e.svc.MailSender = sender
	for _, row := range []domain.ContactEmail{
		{Primary: true, Email: "old@client.example", EffectiveFrom: "2026-01-01", EffectiveTo: "2026-11-18"},
		{Primary: true, Email: "new@client.example", EffectiveFrom: "2026-11-18"},
	} {
		row.Meta = domain.Meta{ID: mustID(t), CreatedAt: at, UpdatedAt: at, CreatedBy: domain.SystemUserID}
		row.ContactID = e.clientID
		if err := e.practice.InsertEmail(e.ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	bot := domain.Principal{Source: domain.SourceService, ModuleID: "matter-clock"}
	send := func() string {
		t.Helper()
		sender.to = nil
		out, err := e.svc.SendModuleMail(e.ctx, bot, ModuleMailWrite{
			Subject: "Signing invite", Text: "Please sign.", MatterID: e.matter.ID, ToContactIDs: []domain.ID{e.clientID},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Results) != 1 || out.Results[0].Status != mailStatusFailed || len(sender.to) != 1 {
			t.Fatalf("results %+v, sent to %v", out.Results, sender.to)
		}
		return sender.to[0]
	}

	if _, err := e.reg.Set(e.ctx, "firm.time_zone", "America/Chicago", e.admin); err != nil {
		t.Fatal(err)
	}
	if got := send(); got != "old@client.example" {
		t.Fatalf("Chicago firm at 9:30 p.m. on Nov. 17: sent to %q, want old@client.example", got)
	}
	if _, err := e.reg.Set(e.ctx, "firm.time_zone", "UTC", e.admin); err != nil {
		t.Fatal(err)
	}
	if got := send(); got != "new@client.example" {
		t.Fatalf("UTC firm on Nov. 18: sent to %q, want new@client.example", got)
	}
}
