package dashboard

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/pagelayout"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// The Opening invoices form picks the matter by name when the matter list loaded, takes a
// typed matter id beside the list when the list is full, and takes a typed matter id alone
// when the list didn't load.
func TestOpeningInvoiceMatterPickerFallsBackToTypedID(t *testing.T) {
	h, err := NewHandler(nil, nil, nil, nil, nil, os.DirFS("../../web/templates/shell"), os.DirFS("../../web/templates/dashboard"), os.DirFS("../../web/templates/admin"))
	if err != nil {
		t.Fatal(err)
	}
	draw := func(v adminView) string {
		t.Helper()
		var b bytes.Buffer
		cell := adminCell{P: pagelayout.Placed{ID: pagelayout.AdminPanelOpeningInvoice}, V: v}
		if err := h.tpl.ExecuteTemplate(&b, "admin-panel-body", cell); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	list := practice.MatterList{Cap: 5, Choices: []practice.MatterChoice{{ID: "m-1", Label: "2026-0001 · Estate of Example"}}}
	picked := draw(adminView{MigrationHasMatters: true, MigrationMatters: list})
	if !strings.Contains(picked, `<select id="oi-matter" name="matter_id" required>`) || !strings.Contains(picked, `<option value="m-1">2026-0001 · Estate of Example</option>`) || strings.Contains(picked, "Matter id") {
		t.Fatalf("picker: %s", picked)
	}
	list.Full = true
	full := draw(adminView{MigrationHasMatters: true, MigrationMatters: list})
	if !strings.Contains(full, `<input id="oi-matter" name="matter_id" required list="oi-matter-choices"`) || !strings.Contains(full, "The list stops at the API maximum page size, 5.") {
		t.Fatalf("full list: %s", full)
	}
	typed := draw(adminView{})
	if strings.Contains(typed, "<select id=\"oi-matter\"") || !strings.Contains(typed, `<input id="oi-matter" name="matter_id" required`) {
		t.Fatalf("typed fallback: %s", typed)
	}
}
