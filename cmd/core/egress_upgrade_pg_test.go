package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/core"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

func TestMKT08UpgradeWithoutModulesNetwork(t *testing.T) {
	ctx := context.Background()
	dsn := testkit.NewDatabase(t, "eu", "cmd/core/"+t.Name())
	cfg := core.Config{DatabaseURL: dsn, Key: bytes.Repeat([]byte{8}, 32), Domain: "firm.example", SetupLog: testkit.SetupLog(t), DataDir: t.TempDir(), NoBackground: true, MailEvery: -1}
	app, err := core.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { app.Close() }()
	srv := httptest.NewServer(app.Handler())
	testkit.NewClient(t, srv.URL).Must(http.StatusCreated, "POST", "/api/v1/setup", map[string]string{
		"setup_code": testkit.SetupCode(t), "firm_name": "Synthetic Firm", "time_zone": "UTC", "admin_name": "Synthetic Admin", "admin_email": "admin@example.test", "password": testkit.AdminPassword, "backup_passphrase": "synthetic-backup-passphrase",
	})
	srv.Close()
	missing := func(ctx context.Context) (net.Listener, error) {
		_, err := moduleProxyNetwork(ctx, moduleNetworkResolver(func(context.Context, string) ([]net.IPAddr, error) {
			return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
		}), nil)
		return nil, err
	}
	var out bytes.Buffer
	listener, err := initializeModuleEgress(ctx, app, missing, &out)
	if err != nil || listener != nil || !strings.Contains(out.String(), "module_egress=disabled") {
		t.Fatalf("listener=%v err=%v out=%s", listener, err, out.String())
	}
	// This is the same handler served after initialization in serve. A missing
	// alias must leave the core healthy rather than cause the supervisor to roll back.
	srv = httptest.NewServer(app.Handler())
	if exit := healthcheck(srv.URL+"/api/v1/health", io.Discard); exit != 0 {
		t.Fatalf("upgrade core health=%d", exit)
	}
	srv.Close()
	checkWarning := func(want int) {
		t.Helper()
		var count int
		if err := app.Pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM core.notifications WHERE kind='module_network_limits_off'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != want {
			t.Fatalf("warnings=%d want=%d", count, want)
		}
	}
	checkWarning(1)
	var title string
	if err := app.Pool.QueryRowContext(ctx, `SELECT title FROM core.notifications WHERE kind='module_network_limits_off'`).Scan(&title); err != nil {
		t.Fatal(err)
	}
	if title != core.ModuleNetworkLimitsWarning || !strings.Contains(title, "docs/release/INSTALL.md#module-network-limits-on-existing-installs") {
		t.Fatal(title)
	}
	// Restarting the core preserves the warning and does not duplicate it.
	app.Close()
	app, err = core.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	checkWarning(1)
	if _, err := initializeModuleEgress(ctx, app, missing, &out); err != nil {
		t.Fatal(err)
	}
	checkWarning(1)
	// When the modules network is available the existing proxy is served, and
	// routed peers are still rejected before the proxy handles their request.
	probe := httptest.NewUnstartedServer(app.EgressProxy())
	probe.Listener = restrictModulePeers(probe.Listener, &net.IPNet{IP: net.ParseIP("10.1.0.0"), Mask: net.CIDRMask(16, 32)})
	out.Reset()
	listener, err = initializeModuleEgress(ctx, app, func(context.Context) (net.Listener, error) { return probe.Listener, nil }, &out)
	if err != nil || listener == nil || !strings.Contains(out.String(), "module_egress=enabled") {
		t.Fatalf("listener=%v err=%v out=%s", listener, err, out.String())
	}
	checkWarning(0)
	probe.Start()
	res, err := probe.Client().Get(probe.URL)
	if res != nil {
		res.Body.Close()
	}
	probe.Close()
	if err == nil {
		t.Fatal("proxy accepted a routed peer")
	}
	// Identified-network binding errors must not silently turn enforcement off.
	if _, err := initializeModuleEgress(ctx, app, func(context.Context) (net.Listener, error) { return nil, errors.New("bind failed") }, &out); err == nil {
		t.Fatal("bind error ignored")
	}
}
