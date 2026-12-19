package core

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// Take consultation payment picks its matter by name and posts the matter id. A closed
// matter stays out, since a consultation fee goes on a matter that's open. The running
// core also gives the billing and trust screens the same pickers.
func TestConsultPaymentMatterPicker(t *testing.T) {
	f := newFin(t)
	open, _ := f.matter("Estate of Consult", "", nil)
	closed, _ := f.matter("Estate of Closed", "", nil)
	f.admin.must(http.StatusOK, "POST", "/api/v1/matters/"+closed+"/close", map[string]any{"reason": "done", "acknowledge": true})

	page := f.staff.must(http.StatusOK, "GET", "/billing/take-payment", nil).body
	field := regexp.MustCompile(`<select id="consult-matter".*?</select>`).FindString(page)
	if !strings.HasPrefix(field, `<select id="consult-matter" name="matter_id" required><option value="">Select matter</option>`) ||
		!strings.Contains(field, `<option value="`+open+`">`) || strings.Contains(field, closed) {
		t.Fatalf("consult picker: %q", field)
	}
	if !strings.Contains(page, `<input id="consult-contact" name="contact_id" required value="">`) {
		t.Fatal("the contact id box is gone")
	}

	time := f.staff.must(http.StatusOK, "GET", "/billing/time", nil).body
	if filter := regexp.MustCompile(`<select id="time-filter-matter".*?</select>`).FindString(time); !strings.Contains(filter, closed) || !strings.Contains(filter, open) {
		t.Fatalf("billing time filter: %q", filter)
	}
	ledger := f.admin.must(http.StatusOK, "GET", "/trust/ledger", nil).body
	if !strings.Contains(ledger, `<select id="trust-entry-matter" name="matter_id" required>`) {
		t.Fatal("trust New entry has no matter picker")
	}
}
