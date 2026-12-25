//go:build demo

package core

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/storage"
)

// Nil dependencies make any attempt to reach a remote service fail this test.
func TestPublicDemoServiceBoundaries(t *testing.T) {
	ctx := context.Background()
	router := &doctender.Router{}
	if err := router.Health(ctx, doctender.ProviderOpenAI); err == nil || !strings.Contains(err.Error(), demo.Unavailable) {
		t.Fatal(err)
	}
	if _, err := router.Call(ctx, doctender.Request{}); err == nil || !strings.Contains(err.Error(), demo.Unavailable) {
		t.Fatal(err)
	}
	if ready, err := router.Ready(ctx); err != nil || ready {
		t.Fatal("AI worker should hold", ready, err)
	}
	svc := &modules.Service{}
	if _, err := svc.Install(ctx, domain.SystemPrincipal(), []byte("untrusted")); err == nil || !strings.Contains(err.Error(), demo.Unavailable) {
		t.Fatal(err)
	}
	if _, err := svc.InstallFromMarketplace(ctx, domain.SystemPrincipal(), "x", "1"); err == nil {
		t.Fatal("marketplace install allowed")
	}
	if _, err := svc.Enable(ctx, domain.SystemPrincipal(), "x"); err == nil {
		t.Fatal("module enable allowed")
	}
	// The demo's preloaded module runs (TestPublicDemoClientPortalModule); nothing a
	// visitor can reach turns it off, removes it or changes it.
	if _, err := svc.Disable(ctx, domain.SystemPrincipal(), demo.ClientPortal); err == nil || !strings.Contains(err.Error(), demo.Unavailable) {
		t.Fatal("module disable allowed", err)
	}
	if _, err := svc.Uninstall(ctx, domain.SystemPrincipal(), demo.ClientPortal, modules.UninstallInput{Data: "delete"}); err == nil || !strings.Contains(err.Error(), demo.Unavailable) {
		t.Fatal("module uninstall allowed", err)
	}
	if _, err := svc.DecidePermissions(ctx, domain.SystemPrincipal(), demo.ClientPortal, nil); err == nil || !strings.Contains(err.Error(), demo.Unavailable) {
		t.Fatal("permission decision allowed", err)
	}
	if _, err := svc.SetModuleSettings(ctx, domain.SystemPrincipal(), demo.ClientPortal, map[string]string{"welcome_text": "x"}); err == nil || !strings.Contains(err.Error(), demo.Locked) {
		t.Fatal("module settings change allowed", err)
	}
	if _, err := svc.PreloadDemo(ctx, domain.SystemPrincipal(), []byte("{}")); err == nil || !strings.Contains(err.Error(), demo.Unavailable) {
		t.Fatal("preload outside the host's setup command", err)
	}
	if _, err := svc.Deliver(ctx); err == nil || !strings.Contains(err.Error(), demo.Unavailable) {
		t.Fatal(err)
	}
	// A demo build's marketplace is the host's catalog folder, never the network.
	t.Setenv("TOGAVSU_DEMO_CATALOG", "")
	if _, err := (&marketplace.Client{Address: func(context.Context) string { return "https://marketplace.example.test" }}).Listings(ctx, ""); !errors.Is(err, marketplace.ErrNotConfigured) {
		t.Fatal(err)
	}
	// Whatever the address holds, the public marketplace or a server that would answer,
	// no marketplace call leaves a demo build.
	asked := 0
	market := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked++ }))
	defer market.Close()
	for _, addr := range []string{market.URL, domain.MarketplaceAddress} {
		mc := &marketplace.Client{Address: func(context.Context) string { return addr }, HTTP: market.Client()}
		_, _ = mc.Listings(ctx, "")
		_, _ = mc.Listing(ctx, "matter-clock")
		_, _ = mc.Package(ctx, "matter-clock", "1.0.0")
		_, _ = mc.Alerts(ctx, []string{"matter-clock"}, time.Time{})
		_, _ = mc.SigningKeys(ctx)
		if _, err := mc.Report(ctx, "matter-clock", "1.0.0", "synthetic"); err == nil || !strings.Contains(err.Error(), demo.Unavailable) {
			t.Fatal("demo report:", err)
		}
	}
	if asked != 0 {
		t.Fatal("the demo build called the marketplace", asked)
	}
	if !demo.PreloadedModule("matter-wiki") || demo.PreloadedModule("email") || !demo.VisitorInstallable("quick-notes") || demo.VisitorInstallable(demo.ClientPortal) {
		t.Fatal("demo module lists")
	}
	for _, kind := range []string{storage.KindS3, storage.KindDropbox, storage.KindNetworkPath} {
		if _, err := storage.Open(kind, storage.Settings{}, storage.Options{}); err == nil || !strings.Contains(err.Error(), demo.Unavailable) {
			t.Fatal(kind, err)
		}
	}
	if _, err := (&backups{}).send(ctx, "POST", "/v1/updates", "", nil, nil); err == nil || !strings.Contains(err.Error(), demo.Unavailable) {
		t.Fatal("supervisor escape", err)
	}
}
