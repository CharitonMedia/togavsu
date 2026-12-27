package access

import (
	"context"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestClientStaffAdminMatterReads(t *testing.T) {
	g, _ := newGate(t)
	ctx := context.Background()
	own := domain.ResourceRef{Resource: domain.ResMatter, Action: domain.ActionRead, MatterID: openMatter, SharedWithClient: true}
	other := domain.ResourceRef{Resource: domain.ResMatter, Action: domain.ActionRead, MatterID: otherMatter, SharedWithClient: true}

	if err := g.Allow(ctx, client(), own); err != nil {
		t.Fatalf("client own matter: %v", err)
	}
	if err := g.Allow(ctx, client(), other); !IsNotFound(err) {
		t.Fatalf("client other matter: %v", err)
	}
	if err := g.Allow(ctx, staff(), other); err != nil {
		t.Fatalf("staff other matter: %v", err)
	}
	if err := g.Allow(ctx, admin(), other); err != nil {
		t.Fatalf("admin other matter: %v", err)
	}
}
