package modules

import (
	"context"
	"net/http"
	"net/url"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// staffLinkAllowed reports whether p may open a role-gated module entry (a
// quick-create item or a widget): a signed-in staff-portal user, and one of the
// entry's roles when it names any. The dashboard hides such entries from a role
// they don't name; the page that opens them refuses the same way.
func staffLinkAllowed(p domain.Principal, roles []domain.Role) bool {
	if p.UserID.IsZero() || (!p.HasRole(domain.RoleAdmin) && !p.HasRole(domain.RoleAttorney) && !p.HasRole(domain.RoleStaff) && !p.HasRole(domain.RoleAccountant)) {
		return false
	}
	if len(roles) == 0 {
		return true
	}
	for _, role := range roles {
		if p.HasRole(role) {
			return true
		}
	}
	return false
}

func quickAllowed(p domain.Principal, link Link) bool { return staffLinkAllowed(p, link.Roles) }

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
	id := r.PathValue("module_id")
	in, err := h.Svc.Installed(r.Context(), id)
	if err != nil || !in.Enabled {
		writeScreenRefusal(w, r, c.Principal, screenModule, id, domain.NotFound("module"))
		return
	}
	for _, link := range in.Manifest.QuickCreate {
		if link.ID != r.PathValue("item") {
			continue
		}
		if !quickAllowed(c.Principal, link) {
			writeScreenRefusal(w, r, c.Principal, screenPermission, id, domain.Forbidden("this role cannot open this page"))
			return
		}
		token, err := h.Svc.IssueContext(r.Context(), c.Principal, in.ID, "")
		if err != nil {
			writeScreenRefusal(w, r, c.Principal, screenErrKind(err), in.ID, err)
			return
		}
		writeFrame(w, r, true, link.Title, FramePath(in.ID, link.Path, token.Token, url.Values{}), in.ID)
		return
	}
	writeScreenRefusal(w, r, c.Principal, screenNotFound, id, domain.NotFound("quick create"))
}
