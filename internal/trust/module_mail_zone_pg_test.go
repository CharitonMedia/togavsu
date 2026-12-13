package trust

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// captureSender records each address and refuses the mail, so no mail.sent event is
// written for the memory-only matter.
type captureSender struct{ to []string }

func (c *captureSender) Send(_ context.Context, to, _, _ string) error {
	c.to = append(c.to, to)
	return errors.New("test sender keeps the mail")
}

// TestPGModuleMailPrimaryEmailUsesFirmDate: at 9:30 p.m. in Chicago it is already the
// next day in UTC. Staff change the client's email through practice then, and module
// mail sent the same minute goes to the new address. Practice stamps the change and
// module mail reads it by the same firm date.
func TestPGModuleMailPrimaryEmailUsesFirmDate(t *testing.T) {
	e := newEnv(t)
	at := time.Date(2026, 11, 18, 3, 30, 0, 0, time.UTC) // 2026-11-17 21:30 in Chicago
	e.svc.now = func() time.Time { return at }
	sender := &captureSender{}
	e.svc.MailSender = sender
	if _, err := e.reg.Set(e.ctx, "firm.time_zone", "America/Chicago", e.admin); err != nil {
		t.Fatal(err)
	}

	ps := practice.New(e.practice, e.reg)
	ps.SetClockForTest(func() time.Time { return at })
	old, err := ps.AddEmail(e.ctx, e.staff, e.clientID, "home", "old@client.example", "2026-01-01", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ps.EditEmail(e.ctx, e.staff, old.ID, "new@client.example", "home", true); err != nil {
		t.Fatal(err)
	}
	for _, row := range e.practice.Emails(e.clientID) {
		want := map[string]string{"old@client.example": "2026-11-17", "new@client.example": ""}[row.Email]
		if row.EffectiveTo != want || (row.Email == "new@client.example" && row.EffectiveFrom != "2026-11-17") {
			t.Fatalf("row %s runs %s to %s; want the firm date 2026-11-17", row.Email, row.EffectiveFrom, row.EffectiveTo)
		}
	}

	bot := domain.Principal{Source: domain.SourceService, ModuleID: "matter-clock"}
	out, err := e.svc.SendModuleMail(e.ctx, bot, ModuleMailWrite{
		Subject: "Signing invite", Text: "Please sign.", MatterID: e.matter.ID, ToContactIDs: []domain.ID{e.clientID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Results) != 1 || out.Results[0].Status != mailStatusFailed || len(sender.to) != 1 {
		t.Fatalf("results %+v, sent to %v", out.Results, sender.to)
	}
	if sender.to[0] != "new@client.example" {
		t.Fatalf("sent to %q, want new@client.example", sender.to[0])
	}
}

// TestPGModuleMailReadsPrimaryEmailOnFirmDate: the old address ends 2026-11-18 and the
// new one starts then. At 9:30 p.m. Chicago on Nov. 17 the firm date is still the 17th,
// so the mail goes to the old address. Reading by the UTC date would pick the new one.
func TestPGModuleMailReadsPrimaryEmailOnFirmDate(t *testing.T) {
	e := newEnv(t)
	at := time.Date(2026, 11, 18, 3, 30, 0, 0, time.UTC) // 2026-11-17 21:30 in Chicago
	e.svc.now = func() time.Time { return at }
	sender := &captureSender{}
	e.svc.MailSender = sender
	if _, err := e.reg.Set(e.ctx, "firm.time_zone", "America/Chicago", e.admin); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	for _, row := range []struct{ email, from, to string }{
		{"old@client.example", "2026-01-01", "2026-11-18"},
		{"new@client.example", "2026-11-18", ""},
	} {
		if err := e.practice.InsertEmail(e.ctx, domain.ContactEmail{
			Meta:      domain.Meta{ID: mustID(t), CreatedAt: now, UpdatedAt: now, CreatedBy: domain.SystemUserID},
			ContactID: e.clientID, Label: "home", Primary: true, Email: row.email,
			EffectiveFrom: row.from, EffectiveTo: row.to,
		}); err != nil {
			t.Fatal(err)
		}
	}

	bot := domain.Principal{Source: domain.SourceService, ModuleID: "matter-clock"}
	out, err := e.svc.SendModuleMail(e.ctx, bot, ModuleMailWrite{
		Subject: "Signing invite", Text: "Please sign.", MatterID: e.matter.ID, ToContactIDs: []domain.ID{e.clientID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Results) != 1 || out.Results[0].Status != mailStatusFailed || len(sender.to) != 1 {
		t.Fatalf("results %+v, sent to %v", out.Results, sender.to)
	}
	if sender.to[0] != "old@client.example" {
		t.Fatalf("sent to %q, want old@client.example (firm date 2026-11-17)", sender.to[0])
	}
}
