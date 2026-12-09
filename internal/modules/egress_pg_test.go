package modules_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/egress"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/repository"
	"github.com/CharitonMedia/togavsu/internal/settings"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

func TestPGEgressNotificationDedupDaily(t *testing.T) {
	e := newEnv(t)
	now := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	e.svc = e.service(t, func() time.Time { return now })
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
	if n := e.count(`SELECT COUNT(*) FROM core.audit_log WHERE entity='module:matter-clock' AND field='egress_denied'`); n != 1 {
		t.Fatalf("audits: %d", n)
	}
	var count int
	if err := e.app.Pool.QueryRowContext(e.ctx, `SELECT refusals FROM core.module_egress_notices WHERE module_id='matter-clock' AND host='blocked.example.com'`).Scan(&count); err != nil || count != 3 {
		t.Fatalf("refusal count=%d err=%v", count, err)
	}
	now = now.AddDate(0, 0, 1)
	notify(makeService(), "blocked.example.com")
	if n := e.count(`SELECT COUNT(*) FROM core.audit_log WHERE entity='module:matter-clock' AND field='egress_denied'`); n != 2 {
		t.Fatalf("next day audits: %d", n)
	}

	if n := e.count(`SELECT COUNT(*) FROM core.notifications WHERE kind='module_egress_denied'`); n != 2 {
		t.Fatalf("next day notifications: %d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM core.mail_outbox WHERE kind='module_egress_denied'`); n != 2 {
		t.Fatalf("mail: %d", n)
	}
	if err := e.svc.AuditEgressDenied(e.ctx, "", "blocked.example.com"); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT COUNT(*) FROM core.audit_log WHERE entity='module:unknown' AND field='egress_denied'`); n != 0 {
		t.Fatalf("unknown caller audits: %d", n)
	}
	if _, err := e.app.Settings.Set(e.ctx, "modules.egress_listen", ":9999", domain.Principal{UserID: e.admin.UserID, Roles: e.admin.Roles, Source: domain.SourceUI}); !errors.Is(err, settings.ErrUnknown) {
		t.Fatal(err)
	}
}

func TestPGEgressNoticeRefusalCountText(t *testing.T) {
	e := newEnv(t)
	for _, tc := range []struct {
		host string
		want string
	}{
		{
			host: "first.example.com",
			want: "Module Count Module tried to reach first.example.com, which it did not list. The connection was blocked.",
		},
		{
			host: "second.example.com",
			want: "Module Count Module tried to reach first.example.com, second.example.com, which it did not list. The connection was blocked. 2 connections blocked today.",
		},
	} {
		if err := e.app.Market.NotifyEgressDenied(e.ctx, "count-module", "Count Module", tc.host); err != nil {
			t.Fatal(err)
		}
		var title, body string
		if err := e.app.Pool.QueryRowContext(e.ctx, `SELECT title FROM core.notifications WHERE kind='module_egress_denied'`).Scan(&title); err != nil {
			t.Fatal(err)
		}
		if err := e.app.Pool.QueryRowContext(e.ctx, `SELECT body FROM core.mail_outbox WHERE kind='module_egress_denied' AND record_id='count-module'`).Scan(&body); err != nil {
			t.Fatal(err)
		}
		for _, text := range []string{title, body} {
			if text != tc.want {
				t.Fatalf("notice after %s = %q, want %q", tc.host, text, tc.want)
			}
		}
	}
}

func TestPGEgressModuleDailyDigest(t *testing.T) {
	e := newEnv(t)
	now := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	e.svc = e.service(t, func() time.Time { return now })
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
	if n := e.count(`SELECT COUNT(*) FROM core.audit_log WHERE entity='module:digest-module' AND field='egress_denied'`); n != 8 {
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
		if !strings.Contains(text, "8 connections blocked today.") || !strings.Contains(text, "and 3 more") || !strings.Contains(text, "ascript.example:443") || strings.ContainsAny(text, "<>\r\n") || strings.Contains(text, "f.example") {
			t.Fatalf("unsafe or unbounded digest: %q", text)
		}
	}
	// A sent email stays immutable; new hosts start a separate pending batch.
	if _, err := e.app.Pool.ExecContext(e.ctx, `UPDATE core.mail_outbox SET sent_at=1 WHERE kind='module_egress_denied'`); err != nil {
		t.Fatal(err)
	}
	notify("digest-module", "i.example")
	if n := e.count(`SELECT COUNT(*) FROM core.mail_outbox WHERE kind='module_egress_denied' AND sent_at=1`); n != 1 {
		t.Fatal("sent daily mail was changed")
	}
	if n := e.count(`SELECT COUNT(*) FROM core.mail_outbox WHERE kind='module_egress_denied' AND sent_at=0`); n != 1 {
		t.Fatal("newly refused host has no pending email")
	}
	var followup string
	if err := e.app.Pool.QueryRowContext(e.ctx, `SELECT body FROM core.mail_outbox WHERE kind='module_egress_denied' AND sent_at=0`).Scan(&followup); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(followup, "i.example") || strings.Contains(followup, "b.example") {
		t.Fatal(followup)
	}
	notify("other-module", "other.example")
	now = now.AddDate(0, 0, 1)
	notify("digest-module", "a.example")
	if n := e.count(`SELECT COUNT(*) FROM core.notifications WHERE kind='module_egress_denied'`); n != 3 {
		t.Fatalf("separate modules and days: %d", n)
	}
}

func TestPGEgressProxyRefusalsAreAggregatedAndUnknownPeersDropped(t *testing.T) {
	e := newEnv(t)
	raw := e.build(nil)
	if r := e.do("POST", "/api/v1/modules", raw, e.as("admin")...); r.code != 202 {
		t.Fatal(r.body)
	}
	if r := e.approveAll("matter-clock"); r.code != 200 {
		t.Fatal(r.body)
	}
	proxy := e.app.EgressProxy().(*egress.Proxy)
	proxy.Resolver = egressResolver(func(_ context.Context, host string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("10.1.0.2")}}, nil
	})
	proxy.DialContext = func(context.Context, string, string) (net.Conn, error) {
		t.Error("unexpected dial")
		return nil, errors.New("unexpected dial")
	}
	request := func(peer string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "http://blocked.example.com/", nil)
		req.RemoteAddr = peer
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatal(rec.Code)
		}
	}
	for i := 0; i < 25; i++ {
		request("10.1.0.2:12345")
	}
	if n := e.count(`SELECT COUNT(*) FROM core.audit_log WHERE field='egress_denied'`); n != 1 {
		t.Fatalf("refusal audits=%d", n)
	}
	var refusals int
	if err := e.app.Pool.QueryRowContext(e.ctx, `SELECT refusals FROM core.module_egress_notices WHERE module_id='matter-clock'`).Scan(&refusals); err != nil || refusals != 25 {
		t.Fatalf("refusals=%d err=%v", refusals, err)
	}
	for i := 0; i < 25; i++ {
		request("10.1.0.3:12345")
	}
	if n := e.count(`SELECT COUNT(*) FROM core.audit_log WHERE field='egress_denied'`); n != 1 {
		t.Fatalf("unknown caller added audit: %d", n)
	}
	if err := e.app.Pool.QueryRowContext(e.ctx, `SELECT SUM(refusals) FROM core.module_egress_notices`).Scan(&refusals); err != nil || refusals != 25 {
		t.Fatalf("unknown caller added digest counts: %d err=%v", refusals, err)
	}
}

type egressResolver func(context.Context, string) ([]net.IPAddr, error)

func (f egressResolver) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	return f(ctx, host)
}

func TestPGEgressSetReadsCurrentApprovalsAndDisabledModules(t *testing.T) {
	e := newEnv(t)
	raw := e.build(func(f map[string][]byte) { setNetwork(f, clockNetwork) })
	if r := e.do("POST", "/api/v1/modules", raw, e.as("admin")...); r.code != 202 {
		t.Fatal(r.body)
	}
	if r := e.approveAll("matter-clock"); r.code != 200 {
		t.Fatal(r.body)
	}
	all, err := e.svc.EgressModules(e.ctx)
	if err != nil || len(all) != 1 || !all[0].Enabled || len(all[0].ApprovedNetwork) != 1 {
		t.Fatalf("egress set=%+v err=%v", all, err)
	}
	if _, err = e.app.Pool.ExecContext(e.ctx, `UPDATE core.module_permissions SET decision='declined' WHERE module_id='matter-clock' AND scope LIKE 'network:%'`); err != nil {
		t.Fatal(err)
	}
	if _, err = e.app.Pool.ExecContext(e.ctx, `UPDATE core.modules SET status='disabled', enabled=0 WHERE id='matter-clock'`); err != nil {
		t.Fatal(err)
	}
	all, err = e.svc.EgressModules(e.ctx)
	if err != nil || len(all) != 1 || all[0].Enabled || len(all[0].ApprovedNetwork) != 0 {
		t.Fatalf("stale egress set=%+v err=%v", all, err)
	}
}

func TestPGEgressAuditSurvivesNotificationFailureAndRepeatsOnlyCount(t *testing.T) {
	e := newEnv(t)
	e.user("Second admin", "second-admin@example.test", domain.RoleAdmin)
	users := &egressCountingUsers{Users: e.app.Users.(marketplace.Users)}
	market, err := marketplace.New(marketplace.Deps{DB: e.app.Pool, Audit: e.app.Audit, Settings: e.app.Settings, Users: users})
	if err != nil {
		t.Fatal(err)
	}
	e.app.Market = market
	proxy := e.app.EgressProxy().(*egress.Proxy)
	m := egress.Module{ID: "audit-module", Name: "Audit Module"}
	// Fail an actual notification insert, after the audit transaction commits.
	if _, err := e.app.Pool.ExecContext(e.ctx, `ALTER TABLE core.notifications ADD CONSTRAINT test_refuse_egress CHECK (kind <> 'module_egress_denied') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	if err := proxy.Denied(e.ctx, m, "blocked.example.com"); err == nil {
		t.Fatal("injected notification failure was hidden")
	}
	if n := e.count(`SELECT COUNT(*) FROM core.audit_log WHERE entity='module:audit-module' AND field='egress_denied'`); n != 1 {
		t.Fatalf("notification failure lost audit: %d", n)
	}
	if n := e.count(`SELECT COALESCE(SUM(refusals),0) FROM core.module_egress_notices WHERE module_id='audit-module'`); n != 1 {
		t.Fatalf("notification failure lost refusal count: %d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM core.module_egress_notices WHERE module_id='audit-module' AND notified`); n != 0 {
		t.Fatal("failed notification marked delivered")
	}
	if n := e.count(`SELECT COUNT(*) FROM core.mail_outbox WHERE kind='module_egress_denied'`); n != 0 {
		t.Fatal("failed notification transaction left mail")
	}
	if _, err := e.app.Pool.ExecContext(e.ctx, `ALTER TABLE core.notifications DROP CONSTRAINT test_refuse_egress`); err != nil {
		t.Fatal(err)
	}
	if err := proxy.Denied(e.ctx, m, "blocked.example.com"); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT COUNT(*) FROM core.notifications WHERE kind='module_egress_denied'`); n != 2 {
		t.Fatalf("admin notifications: %d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM core.mail_outbox WHERE kind='module_egress_denied'`); n != 2 {
		t.Fatalf("admin pending mail: %d", n)
	}
	// xmin changes on every physical rewrite, even an UPDATE with identical values.
	snapshot := func() string {
		t.Helper()
		var rows string
		if err := e.app.Pool.QueryRowContext(e.ctx, `SELECT string_agg(id || ':' || version, ',' ORDER BY id) FROM (
 SELECT id,xmin::text AS version FROM core.notifications WHERE kind='module_egress_denied'
 UNION ALL SELECT id,xmin::text AS version FROM core.mail_outbox WHERE kind='module_egress_denied') AS records`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	before := snapshot()
	adminLookups := users.lists.Load()
	var group sync.WaitGroup
	for i := 0; i < 20; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			// Fresh proxy/service composition models another core handling the burst.
			if err := e.app.EgressProxy().(*egress.Proxy).Denied(e.ctx, m, "blocked.example.com"); err != nil {
				t.Error(err)
			}
		}()
	}
	group.Wait()
	if after := snapshot(); after != before {
		t.Fatalf("repeat rewrote notification or pending mail: before=%s after=%s", before, after)
	}
	if users.lists.Load() != adminLookups {
		t.Fatal("repeats listed admins again")
	}
	if n := e.count(`SELECT SUM(refusals) FROM core.module_egress_notices WHERE module_id='audit-module'`); n != 22 {
		t.Fatalf("concurrent refusal count=%d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM core.audit_log WHERE entity='module:audit-module' AND field='egress_denied'`); n != 1 {
		t.Fatalf("repeat added audit: %d", n)
	}
	// A new host refreshes the digest once even when refusals overlap across cores.
	for i := 0; i < 10; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			if err := e.app.EgressProxy().(*egress.Proxy).Denied(e.ctx, m, "second.example.com"); err != nil {
				t.Error(err)
			}
		}()
	}
	group.Wait()
	if after := snapshot(); after == before {
		t.Fatal("new host did not refresh digest")
	}
	before = snapshot()
	if users.lists.Load() != adminLookups+1 {
		t.Fatal("new host burst listed admins more than once")
	}
	if err := proxy.Denied(e.ctx, m, "second.example.com"); err != nil {
		t.Fatal(err)
	}
	if after := snapshot(); after != before {
		t.Fatal("new host repeat rewrote digest")
	}
	if n := e.count(`SELECT COUNT(*) FROM core.audit_log WHERE entity='module:audit-module' AND field='egress_denied'`); n != 2 {
		t.Fatalf("host audits=%d", n)
	}
	if n := e.count(`SELECT SUM(refusals) FROM core.module_egress_notices WHERE module_id='audit-module'`); n != 33 {
		t.Fatalf("total refusals=%d", n)
	}
}

type egressCountingUsers struct {
	marketplace.Users
	lists atomic.Int64
}

func (u *egressCountingUsers) List(ctx context.Context, f repository.Filter) (repository.Page[domain.User], error) {
	u.lists.Add(1)
	return u.Users.List(ctx, f)
}

func TestPGEgressNotificationMarkerMigration(t *testing.T) {
	pool, err := db.OpenPostgres(testkit.NewDatabase(t, "egress", "notification-marker"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	base, err := db.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	mods, err := modules.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	var before, after []db.Migration
	for _, migration := range append(base, mods...) {
		if migration.Version < 1903 {
			before = append(before, migration)
		} else {
			after = append(after, migration)
		}
	}
	ctx := context.Background()
	apply := func(migrations []db.Migration) {
		t.Helper()
		if err := db.Apply(ctx, pool, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: migrations}); err != nil {
			t.Fatal(err)
		}
	}
	apply(before)
	if _, err := pool.ExecContext(ctx, `INSERT INTO core.module_egress_notices (module_id,host,day,audited,refusals)
 VALUES ('old','already.example','2026-12-06',TRUE,5), ('old','pending.example','2026-12-06',TRUE,0)`); err != nil {
		t.Fatal(err)
	}
	apply(after)
	apply(after) // upgrades are repeatable
	for _, tc := range []struct {
		host     string
		notified bool
		count    int
	}{{"already.example", true, 5}, {"pending.example", false, 0}} {
		var notified, audited bool
		var count int
		if err := pool.QueryRowContext(ctx, `SELECT notified,audited,refusals FROM core.module_egress_notices WHERE module_id='old' AND host=$1`, tc.host).Scan(&notified, &audited, &count); err != nil {
			t.Fatal(err)
		}
		if notified != tc.notified || !audited || count != tc.count {
			t.Fatalf("migration changed existing refusal: notified=%v audited=%v count=%d", notified, audited, count)
		}
	}
}

func TestPGEgressStandaloneNotifierKeepsLaterAudit(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if err := e.app.Market.NotifyEgressDenied(ctx, "standalone-module", "Standalone Module", "blocked.example.com"); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT COUNT(*) FROM core.mail_outbox WHERE kind='module_egress_denied' AND record_id='standalone-module'`); n != 1 {
		t.Fatalf("standalone notification mail=%d", n)
	}
	if err := e.app.Modules.AuditEgressDenied(ctx, "standalone-module", "blocked.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := e.app.Market.NotifyEgressDenied(ctx, "standalone-module", "Standalone Module", "blocked.example.com"); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT COUNT(*) FROM core.audit_log WHERE entity='module:standalone-module' AND field='egress_denied'`); n != 1 {
		t.Fatalf("standalone notice suppressed later audit: %d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM core.mail_outbox WHERE kind='module_egress_denied' AND record_id='standalone-module'`); n != 1 {
		t.Fatalf("standalone notice duplicated mail: %d", n)
	}
}
