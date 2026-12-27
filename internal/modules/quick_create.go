package modules

import (
	"context"
	"net/http"
	"net/url"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

func quickAllowed(p domain.Principal, link Link) bool {
	if p.UserID.IsZero() || (!p.HasRole(domain.RoleAdmin) && !p.HasRole(domain.RoleAttorney) && !p.HasRole(domain.RoleStaff) && !p.HasRole(domain.RoleAccountant)) {
		return false
	}
	if len(link.Roles) == 0 {
		return true
	}
	for _, role := range link.Roles {
		if p.HasRole(role) {
			return true
		}
	}
	return false
}

// QuickCreates reads current module state so disable and permission changes take
// effect on the next shell request.
func (s *Service) QuickCreates(ctx context.Context, p domain.Principal) []dashboard.QuickCreate {
	rows, err := s.InstalledModules(ctx)
	if err != nil {
		return nil
	}
	var out []dashboard.QuickCreate
	for _, row := range rows {
		in, err := s.Installed(ctx, row.ID)
		if err != nil || !in.Enabled {
			continue
		}
		for _, link := range in.Manifest.QuickCreate {
			if quickAllowed(p, link) {
				out = append(out, dashboard.QuickCreate{Title: link.Title, Path: "/modules/" + in.ID + "/quick/" + link.ID})
			}
		}
	}
	return out
}
func (h *Handler) quickPage(w http.ResponseWriter, r *http.Request, c Caller) {
	if ClientOnly(c.Principal) {
		writeErr(w, domain.NotFound("page"))
		return
	}
	in, err := h.Svc.Installed(r.Context(), r.PathValue("module_id"))
	if err != nil || !in.Enabled {
		writeErr(w, domain.NotFound("module"))
		return
	}
	for _, link := range in.Manifest.QuickCreate {
		if link.ID != r.PathValue("item") {
			continue
		}
		if !quickAllowed(c.Principal, link) {
			writeErr(w, domain.Forbidden("this role cannot open this page"))
			return
		}
		token, err := h.Svc.IssueContext(r.Context(), c.Principal, in.ID, "")
		if err != nil {
			writeErr(w, err)
			return
		}
		writeFrame(w, r, true, link.Title, FramePath(in.ID, link.Path, token.Token, url.Values{}), in.ID)
		return
	}
	writeErr(w, domain.NotFound("quick create"))
}
