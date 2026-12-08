package core

import (
	"net/http"
	"strings"
	"testing"
)

// TestSettingsAPIHelpCarriesNoteAndUnit checks that API clients get the
// longer note the settings page shows and the right unit for money settings.
func TestSettingsAPIHelpCarriesNoteAndUnit(t *testing.T) {
	f := newFin(t)
	fee := f.admin.must(http.StatusOK, "GET", "/api/v1/settings/lawpay.consult_fee_cents", nil)
	if help := str(t, fee.json, "help"); !strings.Contains(help, "in whole cents, so 17500 means $175.00") {
		t.Fatalf("consultation fee help names no unit: %s", fee.body)
	}
	// A money setting stored as dollars and cents must not be described as cents,
	// or an agent patching 25000 for $250 stores $25,000.
	rate := f.admin.must(http.StatusOK, "GET", "/api/v1/settings/billing.default_hourly_rate_cents", nil)
	if help := str(t, rate.json, "help"); !strings.Contains(help, "in dollars and cents, so 250.00 means $250.00") || strings.Contains(help, "whole cents") {
		t.Fatalf("hourly rate help names the wrong unit: %s", rate.body)
	}
	pw := f.admin.must(http.StatusOK, "GET", "/api/v1/settings/security.password_optional", nil)
	if help := str(t, pw.json, "help"); !strings.Contains(help, "Anyone who knows an account's email can sign in") {
		t.Fatalf("password_optional help lost its warning: %s", pw.body)
	}
	list := f.admin.must(http.StatusOK, "GET", "/api/v1/settings", nil)
	if !strings.Contains(list.body, "The value is in whole cents") || !strings.Contains(list.body, "The value is in dollars and cents") {
		t.Fatalf("settings list help names no cents unit")
	}
}
