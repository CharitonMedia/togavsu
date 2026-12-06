package modules_test

import (
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"testing"
	"time"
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
	if _, err := e.app.Settings.Set(e.ctx, "modules.egress_listen", ":3128", domain.Principal{UserID: e.admin.UserID, Roles: e.admin.Roles, Source: domain.SourceUI}); err != nil {
		t.Fatal(err)
	}
}
