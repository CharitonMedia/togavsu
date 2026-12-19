package core

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// With no matter list to draw on, Take consultation payment takes a typed matter id and
// keeps the ids a link passed in.
func TestConsultFormFallsBackToTypedMatterID(t *testing.T) {
	r := httptest.NewRequest("GET", "/billing/take-payment?matter_id=m-1&contact_id=c-%22x", nil)
	got := string((&App{}).consultForm(r, domain.Principal{UserID: "u-1", Roles: []domain.Role{domain.RoleStaff}}))
	for _, part := range []string{`<input id="consult-matter" name="matter_id" required list="consult-matter-choices" value="m-1"`,
		"For a matter that isn't listed, type its id", `<input id="consult-contact" name="contact_id" required value="c-&#34;x">`} {
		if !strings.Contains(got, part) {
			t.Fatalf("missing %q in %s", part, got)
		}
	}
	if strings.Contains(got, "<select") {
		t.Fatalf("drew a select with no list: %s", got)
	}
}
