package billing

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// The billing screens' panel registry: valid, distinct page ids, distinct panels, a
// standard setup in the main column with nothing hidden, and a body for every panel.
func TestBillingLayoutRegistry(t *testing.T) {
	src, err := os.ReadFile("../../web/templates/billing/partials.html")
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(nil, os.DirFS("../../web/templates/billing"), nil)
	if err != nil {
		t.Fatal(err)
	}
	pages := Layouts()
	if len(pages) != len(screenDecls)+len(payScreens) {
		t.Fatalf("%d pages for %d screens", len(pages), len(screenDecls)+len(payScreens))
	}
	// The payment screens' bodies are the core's; TestPayLayoutRegistry checks them.
	pages = pages[:len(screenDecls)]
	seen := map[string]bool{}
	for _, pg := range pages {
		if !pagelayout.ValidPageID(pg.ID) || !strings.HasPrefix(pg.ID, "billing-") || seen[pg.ID] {
			t.Fatalf("page id %q", pg.ID)
		}
		seen[pg.ID] = true
		if pg.Title == "" || len(pg.Panels) == 0 {
			t.Fatalf("page %s has no title or panels", pg.ID)
		}
		panels := map[string]bool{}
		for _, p := range pg.Panels {
			if panels[p.ID] || p.Title == "" || p.Side || p.Hidden || p.Tab != "" || pagelayout.IsModulePanel(p.ID) {
				t.Fatalf("page %s panel %+v", pg.ID, p)
			}
			panels[p.ID] = true
			if !strings.Contains(string(src), `eq $k "`+pg.ID+"/"+p.ID+`"`) {
				t.Fatalf("no body for %s/%s in partials.html", pg.ID, p.ID)
			}
		}
	}
	for _, s := range screenDecls {
		if h.Templates.Lookup(s.tpl) == nil {
			t.Fatalf("no template %s for %s", s.tpl, s.Page.ID)
		}
		for id := range s.fold {
			if !strings.Contains(string(src), s.Page.ID+"/"+id) {
				t.Fatalf("fold names unknown panel %s/%s", s.Page.ID, id)
			}
		}
		for id, class := range s.class {
			if !strings.Contains(string(src), s.Page.ID+"/"+id) || class == "" {
				t.Fatalf("class names unknown panel %s/%s", s.Page.ID, id)
			}
		}
	}
	for _, tpl := range []string{"billing-panels", "billing-panel", "billing-panel-op", "bp-history"} {
		if h.Templates.Lookup(tpl) == nil {
			t.Fatalf("no template %s", tpl)
		}
	}
}

// The layout forms return to the screen with its filters, not its one-time notice or
// Customize flag.
func TestBillingScreenBack(t *testing.T) {
	r := httptest.NewRequest("GET", "/billing/reports/ar-aging?as_of=2026-01-31&edit=1&notice=Saved&error=x&new=1", nil)
	if got := screenBack(r); got != "/billing/reports/ar-aging?as_of=2026-01-31" {
		t.Fatalf("back %q", got)
	}
}

// Without a layout store a screen draws its declared panels, folded ones folded, and
// a panel the screen has nothing for is left out.
func TestBillingScreenDefaultArrangement(t *testing.T) {
	h, err := NewHandler(nil, os.DirFS("../../web/templates/billing"), nil)
	if err != nil {
		t.Fatal(err)
	}
	pg := &page{Path: "/billing/invoices/x", Staff: true, CanWrite: true, CanApprove: true, Invoice: Invoice{Invoice: domain.Invoice{Meta: domain.Meta{ID: "x"}, Status: StatusSent, Number: "INV-0007"}}}
	if err := h.arrange(httptest.NewRequest("GET", "/billing/invoices/x?notice=Hi", nil), domain.Principal{}, pg, "invoice.html"); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, p := range pg.Layout.Panels {
		ids = append(ids, p.ID)
	}
	if got := strings.Join(ids, ","); got != "summary,notes,void,history" {
		t.Fatalf("panels %s", got)
	}
	if pg.Layout.Tools != "" || pg.Layout.Back != "/billing/invoices/x" {
		t.Fatalf("layout %+v", pg.Layout)
	}
	var b strings.Builder
	if err := h.Templates.ExecuteTemplate(&b, "invoice.html", pg); err != nil {
		t.Fatal(err)
	}
	body := b.String()
	for _, want := range []string{`data-panel="summary"`, `<details class="card panel fold" id="panel-void" data-panel="void"><summary>Void this invoice</summary>`, "Balance due", `href="/billing/invoices/x/pdf"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("invoice lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, `data-panel="draft"`) || strings.Contains(body, "panel-ops") {
		t.Fatalf("sent invoice drew a draft panel or Customize buttons:\n%s", body)
	}
}

// The Overdue panel draws as the warning card the screen had before panels.
func TestBillingOverduePanelIsWarning(t *testing.T) {
	h, err := NewHandler(nil, os.DirFS("../../web/templates/billing"), nil)
	if err != nil {
		t.Fatal(err)
	}
	pg := &page{Path: "/billing/invoices", Staff: true, Overdue: []Invoice{{Invoice: domain.Invoice{Meta: domain.Meta{ID: "late"}, Status: StatusSent, Number: "INV-0009"}}}}
	if err := h.arrange(httptest.NewRequest("GET", "/billing/invoices", nil), domain.Principal{}, pg, "invoices.html"); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := h.Templates.ExecuteTemplate(&b, "invoices.html", pg); err != nil {
		t.Fatal(err)
	}
	body := b.String()
	if !strings.Contains(body, `<section class="card panel warn" id="panel-overdue" data-panel="overdue">`) || !strings.Contains(body, `<section class="card panel" id="panel-invoices"`) {
		t.Fatalf("overdue panel lost its warning card:\n%s", body)
	}
}
