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

func TestPasuBotCallerEffectiveToolsHideUnusableICMGrants(t *testing.T) {
	pol := defaultPasuBotPolicy()
	worker := pasuBotRecord{
		Kind: "firm", Published: true, AllowedTools: []string{"icm.read", "icm.write"}, AllowedScopes: []string{"firm"},
	}
	app := &App{}
	staff := domain.Principal{UserID: "staff-user"}
	staffRead, staffWrite := app.pasuBotEffectiveNamespaces(t.Context(), staff, worker, pol)
	staffTools := pasuBotCallerEffectiveTools(worker, pol, staffRead, staffWrite)
	if len(staffWrite) != 0 {
		t.Fatalf("staff firm-only write namespaces = %v", staffWrite)
	}
	if slices.Contains(staffTools, "icm.write") {
		t.Fatalf("staff effective tools kept icm.write with write=%v tools=%v", staffWrite, staffTools)
	}
	if len(staffRead) == 0 && slices.Contains(staffTools, "icm.read") {
		t.Fatalf("staff effective tools kept icm.read with empty read namespaces: %v", staffTools)
	}
	admin := domain.Principal{UserID: "admin-user", Roles: []domain.Role{domain.RoleAdmin}}
	adminRead, adminWrite := app.pasuBotEffectiveNamespaces(t.Context(), admin, worker, pol)
	adminTools := pasuBotCallerEffectiveTools(worker, pol, adminRead, adminWrite)
	if !slices.Contains(adminTools, "icm.write") || !slices.Contains(adminWrite, "firm") {
		t.Fatalf("admin firm-only tools=%v write=%v", adminTools, adminWrite)
	}
}
