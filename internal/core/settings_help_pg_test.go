package core

import (
	"net/http"
	"strings"
	"testing"
)

// TestSettingsAPIHelpCarriesNoteAndUnit checks that API clients get the
// longer note the settings page shows and the cents unit for money settings.
func TestSettingsAPIHelpCarriesNoteAndUnit(t *testing.T) {
	f := newFin(t)
	fee := f.admin.must(http.StatusOK, "GET", "/api/v1/settings/lawpay.consult_fee_cents", nil)
	if help := str(t, fee.json, "help"); !strings.Contains(help, "in cents") {
		t.Fatalf("consultation fee help names no unit: %s", fee.body)
	}
	pw := f.admin.must(http.StatusOK, "GET", "/api/v1/settings/security.password_optional", nil)
	if help := str(t, pw.json, "help"); !strings.Contains(help, "Anyone who knows an account's email can sign in") {
		t.Fatalf("password_optional help lost its warning: %s", pw.body)
	}
	list := f.admin.must(http.StatusOK, "GET", "/api/v1/settings", nil)
	if !strings.Contains(list.body, "The value is in cents.") {
		t.Fatalf("settings list help names no cents unit")
	}
}
