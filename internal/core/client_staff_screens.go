package core

import (
	"net/http"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/modules"
)

// clientStaffScreenGate hides staff HTML screens from a client-only user (A07).
// The portal, APIs, module frames under /m/, a linked invoice, a shared file and
// the matter Files tab stay open. passwordChangeGate runs first so a client who
// must change a password still lands on /portal/security.
func (a *App) clientStaffScreenGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.refuseClientStaffScreen(w, r) {
			return
		}
		next.ServeHTTP(w, r)
	})
}

// refuseClientStaffScreen writes 404 and reports true when a client-only user asked
// for a staff HTML screen. Callers use it before a replacement module sees a core URL.
func (a *App) refuseClientStaffScreen(w http.ResponseWriter, r *http.Request) bool {
	if !clientStaffScreenPath(r.URL.Path) {
		return false
	}
	c, err := a.caller(r)
	if err != nil || !modules.ClientOnly(c.Principal) {
		return false
	}
	http.NotFound(w, r)
	return true
}

// clientStaffScreenPath reports a staff HTML screen a client-only user must not open.
func clientStaffScreenPath(path string) bool {
	if clientSharedScreenPath(path) {
		return false
	}
	// The Pasu notice archive already refuses a client with 403; keep that status.
	if path == "/pasu/notices" {
		return false
	}
	// Linked navigation is a JSON authorization check for the frame bridge, not a
	// staff HTML screen; keep the handler's 403 for a non-staff viewer.
	if moduleNavigateJSON(path) {
		return false
	}
	if isScreen(path) {
		return true
	}
	if strings.HasPrefix(path, "/modules/") {
		return true
	}
	if path == "/admin" || strings.HasPrefix(path, "/admin/") {
		return true
	}
	if strings.HasPrefix(path, "/matters/") || strings.HasPrefix(path, "/doc-tender") {
		return true
	}
	return false
}

// clientSharedScreenPath is a page a client may open: portal, shared files, a linked
// invoice, the matter Files tab, and public assets.
func clientSharedScreenPath(path string) bool {
	if path == "/portal" || strings.HasPrefix(path, "/portal/") {
		return true
	}
	if strings.HasPrefix(path, "/m/") || strings.HasPrefix(path, "/p/") || strings.HasPrefix(path, "/hooks/") {
		return true
	}
	if strings.HasPrefix(path, "/api/") || path == "/mcp" {
		return true
	}
	if passwordChangeStatic(path) || uiOpenPath(path) {
		return true
	}
	for _, p := range staticPrefixes {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	if matterFilesTab(path) {
		return true
	}
	if clientInvoiceScreen(path) {
		return true
	}
	if strings.HasPrefix(path, "/files/") && !strings.HasPrefix(path, "/files/admin") {
		return true
	}
	return false
}

func moduleNavigateJSON(path string) bool {
	rest, ok := strings.CutPrefix(path, "/modules/")
	if !ok {
		return false
	}
	id, tail, found := strings.Cut(rest, "/")
	return found && id != "" && tail == "navigate"
}

func matterFilesTab(path string) bool {
	rest, ok := strings.CutPrefix(path, "/practice/matters/")
	if !ok {
		return false
	}
	id, tail, found := strings.Cut(rest, "/")
	return found && id != "" && tail == "files"
}

func clientInvoiceScreen(path string) bool {
	rest, ok := strings.CutPrefix(path, "/billing/invoices/")
	if !ok || rest == "" {
		return false
	}
	id, tail, found := strings.Cut(rest, "/")
	if id == "" {
		return false
	}
	return !found || tail == "pdf"
}
