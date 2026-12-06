package modules_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

func TestPGEgressNotificationDedupDaily(t *testing.T) {
	e := newEnv(t)
	now := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	users := e.app.Users.(marketplace.Users)
	makeService := func() *marketplace.Service {
		svc, err := marketplace.New(marketplace.Deps{DB: e.app.Pool, Audit: e.app.Audit, Settings: e.app.Settings, Users: users, Now: func() time.Time { return now }})
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	notify := func(s *marketplace.Service, host string) {
		t.Helper()
		if err := e.svc.AuditEgressDenied(e.ctx, "matter-clock", host); err != nil {
			t.Fatal(err)
		}
		if err := s.NotifyEgressDenied(e.ctx, "matter-clock", "Matter Clock", host); err != nil {
			t.Fatal(err)
		}
	}
	svc := makeService()
	notify(svc, "blocked.example.com")
	notify(svc, "blocked.example.com")
	notify(makeService(), "blocked.example.com")
	if n := e.count(`SELECT COUNT(*) FROM core.notifications WHERE kind='module_egress_denied'`); n != 1 {
		t.Fatalf("same day notifications: %d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM core.audit_log WHERE entity='module:matter-clock' AND field='egress_denied'`); n != 3 {
		t.Fatalf("audits: %d", n)
	}
	now = now.AddDate(0, 0, 1)
	notify(makeService(), "blocked.example.com")
	if n := e.count(`SELECT COUNT(*) FROM core.notifications WHERE kind='module_egress_denied'`); n != 2 {
		t.Fatalf("next day notifications: %d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM core.mail_outbox WHERE kind='module_egress_denied'`); n != 2 {
		t.Fatalf("mail: %d", n)
	}
	if err := e.svc.AuditEgressDenied(e.ctx, "", "blocked.example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.app.Settings.Set(e.ctx, "modules.egress_listen", ":9999", domain.Principal{UserID: e.admin.UserID, Roles: e.admin.Roles, Source: domain.SourceUI}); !errors.Is(err, settings.ErrUnknown) {
		t.Fatal(err)
	}
}

func TestPGEgressModuleDailyDigest(t *testing.T) {
	e := newEnv(t)
	now := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	makeService := func() *marketplace.Service {
		s, err := marketplace.New(marketplace.Deps{DB: e.app.Pool, Audit: e.app.Audit, Settings: e.app.Settings, Users: e.app.Users.(marketplace.Users), Now: func() time.Time { return now }})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	notify := func(module, host string) {
		t.Helper()
		if err := e.svc.AuditEgressDenied(e.ctx, module, host); err != nil {
			t.Fatal(err)
		}
		if err := makeService().NotifyEgressDenied(e.ctx, module, "Review Module", host); err != nil {
			t.Fatal(err)
		}
	}
	// Eight unique hosts including text that cannot be copied into notices or email.
	for _, host := range []string{"a<script>.example:443", "b.example", "c.example", "d.example", "e.example", "f.example", "g.example", strings.Repeat("h", 300) + "\r\nINJECT"} {
		notify("digest-module", host)
	}
	notify("digest-module", "b.example")
	if n := e.count(`SELECT COUNT(*) FROM core.notifications WHERE kind='module_egress_denied'`); n != 1 {
		t.Fatalf("notifications per module/day: %d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM core.mail_outbox WHERE kind='module_egress_denied'`); n != 1 {
		t.Fatalf("emails per module/day: %d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM core.audit_log WHERE entity='module:digest-module' AND field='egress_denied'`); n != 9 {
		t.Fatalf("refusal audits: %d", n)
	}
	var title, body string
	if err := e.app.Pool.QueryRowContext(e.ctx, `SELECT title FROM core.notifications WHERE kind='module_egress_denied'`).Scan(&title); err != nil {
		t.Fatal(err)
	}
	if err := e.app.Pool.QueryRowContext(e.ctx, `SELECT body FROM core.mail_outbox WHERE kind='module_egress_denied'`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{title, body} {
		if !strings.Contains(text, "and 3 more") || !strings.Contains(text, "ascript.example:443") || strings.ContainsAny(text, "<>\r\n") || strings.Contains(text, "f.example") {
			t.Fatalf("unsafe or unbounded digest: %q", text)
		}
	}
	// A sent email is never requeued; the in-app record can keep collecting hosts.
	if _, err := e.app.Pool.ExecContext(e.ctx, `UPDATE core.mail_outbox SET sent_at=1 WHERE kind='module_egress_denied'`); err != nil {
		t.Fatal(err)
	}
	notify("digest-module", "i.example")
	if n := e.count(`SELECT COUNT(*) FROM core.mail_outbox WHERE kind='module_egress_denied' AND sent_at=0`); n != 0 {
		t.Fatal("sent daily mail was requeued")
	}
	notify("other-module", "other.example")
	now = now.AddDate(0, 0, 1)
	notify("digest-module", "a.example")
	if n := e.count(`SELECT COUNT(*) FROM core.notifications WHERE kind='module_egress_denied'`); n != 3 {
		t.Fatalf("separate modules and days: %d", n)
	}
}
