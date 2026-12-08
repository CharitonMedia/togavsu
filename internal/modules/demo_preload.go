//go:build demo

package modules

import (
	"context"

	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// PreloadDemo installs one signed module package for the public demo, approves the
// permissions it asks for as the given admin and turns it on. Only the host's reset
// command reaches it (demo.WithSetup); no visitor route does. The package must pass
// the normal signature and package checks and be a module the demo build runs
// (demo.PreloadedModule). Network permissions are declined: the demo reaches nothing
// outside its own stack.
func (s *Service) PreloadDemo(ctx context.Context, p domain.Principal, file []byte) (View, error) {
	if !demo.Enabled || !demo.IsSetup(ctx) {
		return View{}, domain.Forbidden(demo.Unavailable)
	}
	if err := requireAdmin(p); err != nil {
		return View{}, err
	}
	v, err := s.checkFile(ctx, p, file)
	if err != nil {
		return View{}, err
	}
	if !demo.PreloadedModule(v.ModuleID) {
		return View{}, domain.Forbidden("module " + v.ModuleID + " isn't one the public demo runs")
	}
	installed, err := s.install(ctx, p, v)
	if err != nil {
		return View{}, err
	}
	decisions := make([]Decision, 0, len(installed.Permissions))
	for _, pv := range installed.Permissions {
		d := "approve"
		if isNetworkScope(pv.Scope) {
			d = "decline"
		}
		decisions = append(decisions, Decision{Scope: pv.Scope, Decision: d})
	}
	out, err := s.decidePermissions(ctx, p, installed.ID, decisions)
	if err != nil {
		return View{}, err
	}
	if !out.Enabled || out.Status != StatusInstalled {
		return out, domain.Conflict("module " + out.ID + " didn't turn on (status " + out.Status + ")")
	}
	if out.LastError != "" {
		return out, domain.Conflict("module " + out.ID + " installed but didn't start: " + out.LastError)
	}
	return out, nil
}
