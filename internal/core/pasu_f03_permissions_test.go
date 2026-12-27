package core

import (
	"slices"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestPasuBotEffectiveNamespacesDifferForPersonalAndWorker(t *testing.T) {
	pol := defaultPasuBotPolicy()
	personal := pasuBotRecord{
		Kind: "personal", AllowedTools: []string{"icm.read", "icm.write"}, AllowedScopes: []string{"user", "matter"},
	}
	worker := pasuBotRecord{
		Kind: "firm", Published: true, AllowedTools: []string{"icm.read", "icm.write"}, AllowedScopes: []string{"firm", "matter"},
	}
	app := &App{}
	staff := domain.Principal{UserID: "staff-user"}
	pRead, pWrite := app.pasuBotEffectiveNamespaces(t.Context(), staff, personal, pol)
	wRead, wWrite := app.pasuBotEffectiveNamespaces(t.Context(), staff, worker, pol)
	if !slices.Contains(pWrite, "user") || slices.Contains(wWrite, "user") {
		t.Fatalf("write namespaces personal=%v worker=%v", pWrite, wWrite)
	}
	if !slices.Contains(pRead, "user") || slices.Contains(wRead, "user") {
		t.Fatalf("read namespaces personal=%v worker=%v", pRead, wRead)
	}
	if !slices.Contains(wRead, "firm") {
		t.Fatalf("worker read omitted firm: %v", wRead)
	}
	if slices.Contains(wWrite, "firm") {
		t.Fatalf("staff gained firm write through a published worker: %v", wWrite)
	}
	admin := domain.Principal{UserID: "admin-user", Roles: []domain.Role{domain.RoleAdmin}}
	_, adminWrite := app.pasuBotEffectiveNamespaces(t.Context(), admin, worker, pol)
	if !slices.Contains(adminWrite, "firm") {
		t.Fatalf("admin worker write omitted firm: %v", adminWrite)
	}
}
