//go:build demo

package core

import (
	"context"
	"strings"
	"testing"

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
	if err := svc.Start(ctx); err != nil {
		t.Fatal("demo startup should not launch stored modules", err)
	}
	if _, err := svc.Deliver(ctx); err == nil || !strings.Contains(err.Error(), demo.Unavailable) {
		t.Fatal(err)
	}
	if _, err := (&marketplace.Client{}).Listings(ctx, ""); err == nil || !strings.Contains(err.Error(), demo.Unavailable) {
		t.Fatal(err)
	}
	for _, kind := range []string{storage.KindS3, storage.KindDropbox, storage.KindNetworkPath} {
		if _, err := storage.Open(kind, storage.Settings{}, storage.Options{}); err == nil || !strings.Contains(err.Error(), demo.Unavailable) {
			t.Fatal(kind, err)
		}
	}
	if _, err := (&backups{}).send(ctx, "POST", "/v1/updates", "", nil); err == nil || !strings.Contains(err.Error(), demo.Unavailable) {
		t.Fatal("supervisor escape", err)
	}
}
