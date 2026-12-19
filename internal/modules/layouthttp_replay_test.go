package modules

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// flakyPages commits a panel change and then fails the arrangement read.
type flakyPages struct {
	ops int
}

func (f *flakyPages) AddModulePages(string, []pagelayout.Page) error { return nil }
func (f *flakyPages) RemoveModulePages(string)                       {}
func (f *flakyPages) ModuleArrange(context.Context, domain.Principal, string, string) (dashboard.ModuleArrangement, error) {
	return dashboard.ModuleArrangement{}, errors.New("arrangement unavailable")
}
func (f *flakyPages) ModulePanelOp(context.Context, domain.Principal, string, string, string, string, string) error {
	f.ops++
	return nil
}
func (f *flakyPages) ModuleSaveSetup(context.Context, domain.Principal, string, string, string, bool) (dashboard.Layout, error) {
	return dashboard.Layout{}, nil
}
func (f *flakyPages) ModuleApplySetup(context.Context, domain.Principal, string, string, domain.ID) (dashboard.Layout, error) {
	return dashboard.Layout{}, nil
}
func (f *flakyPages) ModuleDefaultSetup(context.Context, domain.Principal, string, string, domain.ID) (dashboard.Layout, error) {
	return dashboard.Layout{}, nil
}
func (f *flakyPages) ModuleDeleteSetup(context.Context, domain.Principal, string, string, domain.ID) error {
	return nil
}
func (f *flakyPages) ModuleReset(context.Context, domain.Principal, string, string, domain.ID) (dashboard.Layout, error) {
	return dashboard.Layout{}, nil
}
func (f *flakyPages) ModuleRenameSetup(context.Context, domain.Principal, string, string, string, domain.ID) (dashboard.Layout, error) {
	return dashboard.Layout{}, nil
}
func (f *flakyPages) ModuleOverwriteSetup(context.Context, domain.Principal, string, string, domain.ID) (dashboard.Layout, error) {
	return dashboard.Layout{}, nil
}
func (f *flakyPages) ModuleSetRoleLayout(context.Context, domain.Principal, string, string, string) (dashboard.RoleLayout, error) {
	return dashboard.RoleLayout{}, nil
}

// A committed layout change stays replayable when the following arrangement read fails.
// The retry returns the acknowledgement and does not change the page again.
func TestLayoutWriteReplaysWhenTheReadFails(t *testing.T) {
	pages := &flakyPages{}
	h := NewHandler(&Service{d: Deps{Pages: pages}}, func(*http.Request) (Caller, error) {
		return Caller{Principal: domain.Principal{UserID: "u-staff", Source: domain.SourceModule, ModuleID: "mod-a", Roles: []domain.Role{domain.RoleStaff}},
			Scopes: []string{"layouts:read", "layouts:write"}, Bearer: true}, nil
	})
	mux := http.NewServeMux()
	h.layoutRoutes(mux)
	post := func() *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/modules/mod-a/layout-pages/review/panels/intro/hide", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "layout-read-fail")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	first := post()
	if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), `"acknowledged":true`) || pages.ops != 1 {
		t.Fatalf("first %d %s ops %d", first.Code, first.Body.String(), pages.ops)
	}
	again := post()
	if again.Code != http.StatusOK || again.Body.String() != first.Body.String() || pages.ops != 1 {
		t.Fatalf("replay %d %s ops %d", again.Code, again.Body.String(), pages.ops)
	}
}
