package core

import (
	"net/http"
	"strings"
)

// lookupPhoneJSON is GET /api/v1/contacts/lookup-phone (CORE-43): every contact holding
// the E.164 number, with the open and on-hold matters the caller may read. The practice
// service applies role and client scope.
func (a *App) lookupPhoneJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	e164 := r.URL.Query().Get("e164")
	// An unencoded plus in a query string reads as a space.
	if strings.HasPrefix(e164, " ") {
		e164 = "+" + strings.TrimLeft(e164, " ")
	}
	matches, err := a.Practice.LookupPhone(r.Context(), p, e164)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": matches})
}
