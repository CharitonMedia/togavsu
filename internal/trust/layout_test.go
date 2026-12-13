package trust

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// fakeLayouts records the page a screen asks to arrange and hands back its declared
// arrangement with the given changes, the way the dashboard does.
type fakeLayouts struct {
	got  pagelayout.Page
	back string
	edit bool
	side map[string]bool
	hide map[string]bool
}

func (f *fakeLayouts) Arrange(r *http.Request, p domain.Principal, pg pagelayout.Page, back string) (pagelayout.Arrangement, error) {
	f.got, f.back = pg, back
	a := pagelayout.Default(pg, back)
	for i := range a.Panels {
		a.Panels[i].Side, a.Panels[i].Hidden = f.side[a.Panels[i].ID], f.hide[a.Panels[i].ID]
	}
	a.Editing, a.Base, a.Tools = f.edit, "/pages/"+pg.ID, `<div class="page-setups" id="page-setups"></div>`
	return a, nil
}

func templatesForTest(t *testing.T) *Handler {
	t.Helper()
	h, err := NewHandler(nil, os.DirFS("../../web/templates/trust"), nil)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func sampleView() *view {
	id := domain.ID("entry-1")
	return &view{
		Title: "Trust", CSRF: "tok", Path: "/trust/ledger", CanDeposit: true, CanWithdraw: true,
		Accounts: []Account{{ID: "acct-1", Name: "IOLTA", LastFour: "4242"}},
		Matter:   matterOption{ID: "m-1", Label: "2026-0001 Estate of Example", Client: "c-1"},
		Entries: []Entry{{ID: id, CreatedAt: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), MatterID: "m-1", ClientID: "c-1",
			EntryType: TypeDeposit, Signed: 125_00, Method: "check", Description: "Sample retainer"}},
		Balances: []map[string]string{{"client": "Pat Example", "matter": "2026-0001", "matter_id": "m-1", "balance": "125.00"}},
		Fee:      FlatFee{Status: FeeReadyToApply, FlatFeeCents: 900_00},
		Flag:     Flag{ID: "f-1", Status: "open", Scope: "client"},
		Labels:   map[string]string{"m-1": "2026-0001 Estate of Example", "c-1": "Pat Example"},
	}
}

// Each trust screen draws its panels in the declared order, and in Customize mode each
// panel carries the same move, hide and show forms as the matter page.
func TestTrustScreensDrawPanels(t *testing.T) {
	h := templatesForTest(t)
	screens := []struct {
		file string
		page pagelayout.Page
		text string
	}{
		{"ledger.html", pagelayout.TrustLedger(), "Sample retainer"},
		{"balances.html", pagelayout.TrustBalances(), "Pat Example"},
		{"replenishment.html", pagelayout.TrustReplenishment(), "No replenishment requests."},
		{"flags.html", pagelayout.TrustFlags(), "No trust flags."},
		{"flag.html", pagelayout.TrustFlag(), "Resolve flag"},
		{"reconciliation.html", pagelayout.TrustReconciliation(), "Statement balance"},
		{"matter.html", pagelayout.TrustMatter(), "Apply flat fee"},
	}
	for _, s := range screens {
		for _, edit := range []bool{false, true} {
			v := sampleView()
			f := &fakeLayouts{edit: edit, hide: map[string]bool{}}
			last := s.page.Panels[len(s.page.Panels)-1].ID
			if edit {
				f.hide[last] = true
			}
			h.Layouts = f
			r := httptest.NewRequest("GET", "/trust/x?status=open&edit=1&notice=Saved", nil)
			if !h.arrange(httptest.NewRecorder(), r, domain.Principal{UserID: "u-1"}, v, s.page) {
				t.Fatal("arrange failed")
			}
			if f.back != "/trust/x?status=open" {
				t.Fatalf("back %q", f.back)
			}
			var b strings.Builder
			if err := h.Templates.ExecuteTemplate(&b, s.file, v); err != nil {
				t.Fatalf("%s: %v", s.file, err)
			}
			body := b.String()
			if !strings.Contains(body, `id="page-setups"`) || !strings.Contains(body, `aria-label="Trust"`) || (!edit && !strings.Contains(body, s.text)) {
				t.Fatalf("%s edit=%v:\n%s", s.file, edit, body)
			}
			at := -1
			for _, p := range s.page.Panels {
				i := strings.Index(body, `data-panel="`+p.ID+`"`)
				if edit && p.ID == last {
					if i >= 0 {
						t.Fatalf("%s: hidden panel %s drawn", s.file, p.ID)
					}
					if !strings.Contains(body, `action="/pages/`+s.page.ID+`/panels/`+p.ID+`/show"`) {
						t.Fatalf("%s: no Show for %s:\n%s", s.file, p.ID, body)
					}
					continue
				}
				if i <= at {
					t.Fatalf("%s: panel %s out of order", s.file, p.ID)
				}
				at = i
				if hide := `action="/pages/` + s.page.ID + `/panels/` + p.ID + `/hide"`; strings.Contains(body, hide) != edit {
					t.Fatalf("%s edit=%v: hide form for %s", s.file, edit, p.ID)
				}
			}
			if strings.Contains(body, `id="customize-hint"`) != edit || strings.Contains(body, `id="hidden-panels"`) != edit {
				t.Fatalf("%s edit=%v: customize hint or hidden list", s.file, edit)
			}
			// Every drawn panel's body scrolls on its own, so a wide table never widens
			// the page on a phone, in either mode.
			if got, want := strings.Count(body, `<div class="panel-body">`), strings.Count(body, `data-panel="`); got != want {
				t.Fatalf("%s edit=%v: %d panel bodies for %d panels", s.file, edit, got, want)
			}
			if edit && !strings.Contains(body, `name="back" value="/trust/x?status=open"`) {
				t.Fatalf("%s: panel forms do not return to the screen", s.file)
			}
		}
	}
}

// The trust area's stylesheet keeps panels inside a phone screen: grid children may
// shrink, a panel body scrolls sideways, and the setup bar wraps.
func TestTrustPanelsFitPhoneWidth(t *testing.T) {
	raw, err := os.ReadFile("../../web/static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(raw)
	for _, rule := range []string{
		".area-trust .matter-grid>*,", ".area-trust .panel-body{min-width:0;max-width:100%;overflow-x:auto}",
		".area-trust .panel-head{flex-wrap:wrap", ".area-trust .page-setups .setup-picker{flex-wrap:wrap",
	} {
		if !strings.Contains(css, rule) {
			t.Fatalf("app.css lacks %q", rule)
		}
	}
}

// A form the viewer may not use is not offered as a panel; a moved panel sits in the
// side column; with no layout store, or for a client, the declared arrangement shows
// with no setup bar.
func TestTrustScreensDropAndSideColumn(t *testing.T) {
	h := templatesForTest(t)
	f := &fakeLayouts{side: map[string]bool{pagelayout.PanelTrustSummary: true}}
	h.Layouts = f
	v := sampleView()
	r := httptest.NewRequest("GET", "/trust/matters/m-1", nil)
	drop := dropUnless(false, pagelayout.PanelTrustEvergreen, pagelayout.PanelTrustPost)
	if !h.arrange(httptest.NewRecorder(), r, domain.Principal{UserID: "u-1"}, v, pagelayout.TrustMatter(), drop...) {
		t.Fatal("arrange failed")
	}
	for _, p := range f.got.Panels {
		if p.ID == pagelayout.PanelTrustEvergreen || p.ID == pagelayout.PanelTrustPost {
			t.Fatalf("dropped panel offered: %+v", f.got.Panels)
		}
	}
	var b strings.Builder
	if err := h.Templates.ExecuteTemplate(&b, "matter.html", v); err != nil {
		t.Fatal(err)
	}
	body := b.String()
	side := strings.Index(body, `<aside class="matter-side"`)
	if side < 0 || strings.Index(body, `data-panel="summary"`) < side || strings.Contains(body, `data-panel="evergreen"`) {
		t.Fatalf("side column:\n%s", body)
	}
	if dropUnless(true, "x") != nil {
		t.Fatal("dropUnless dropped an allowed panel")
	}

	for _, p := range []domain.Principal{{UserID: "u-1"}, {UserID: "c-9", Roles: []domain.Role{domain.RoleClient}}} {
		h.Layouts = nil
		if p.HasRole(domain.RoleClient) {
			h.Layouts = &fakeLayouts{}
		}
		v = sampleView()
		if !h.arrange(httptest.NewRecorder(), r, p, v, pagelayout.TrustLedger()) {
			t.Fatal("arrange failed")
		}
		b.Reset()
		if err := h.Templates.ExecuteTemplate(&b, "ledger.html", v); err != nil {
			t.Fatal(err)
		}
		if body := b.String(); strings.Contains(body, "page-setups") || !strings.Contains(body, `data-panel="entries"`) || !strings.Contains(body, `<div class="matter-grid one">`) {
			t.Fatalf("default ledger for %v:\n%s", p.Roles, body)
		}
	}
}
