package courtcal

import (
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// Both court dates pages are declared with valid ids and unique panels that start
// shown in the main column, in the order the pages drew before they had panels.
func TestCourtLayoutsDeclareBothPages(t *testing.T) {
	want := map[string]string{
		PageQueue:  "rules,drop,proposals",
		PageReview: "document,passage,checks,decide",
	}
	for _, pg := range Layouts() {
		if !pagelayout.ValidPageID(pg.ID) || pg.Title == "" {
			t.Fatalf("page %+v", pg)
		}
		var ids []string
		for _, p := range pg.Panels {
			if p.Title == "" || p.Side || p.Hidden || p.Tab != "" {
				t.Fatalf("%s panel %+v", pg.ID, p)
			}
			ids = append(ids, p.ID)
		}
		if strings.Join(ids, ",") != want[pg.ID] {
			t.Fatalf("%s panels %v", pg.ID, ids)
		}
		delete(want, pg.ID)
	}
	if len(want) != 0 {
		t.Fatalf("pages not declared: %v", want)
	}
}

// sideLayouts puts one panel in the side column and hides another.
type sideLayouts struct{ side, hidden string }

func (l sideLayouts) Arrange(r *http.Request, _ domain.Principal, pg pagelayout.Page, back string) (pagelayout.Arrangement, error) {
	a := pagelayout.Default(pg, back)
	var main, side []pagelayout.Placed
	for _, p := range a.Panels {
		p.Side, p.Hidden = p.ID == l.side, p.ID == l.hidden
		if p.Side {
			side = append(side, p)
		} else {
			main = append(main, p)
		}
	}
	a.Panels = append(main, side...)
	a.Editing = r.URL.Query().Get("edit") == "1"
	a.Base = "/pages/" + pg.ID
	a.Tools = template.HTML(`<div id="page-setups" data-page="` + pg.ID + `"></div>`)
	return a, nil
}

// The queue and the review page draw the viewer's arrangement; the review page leaves
// out Overlaps and open questions when there is nothing to check, except in Customize.
func TestCourtPagesDrawTheViewersArrangement(t *testing.T) {
	l := newLab(t)
	file := tid(31)
	l.permit(l.attorney, file)
	if _, err := l.svc.Ingest(l.ctx, l.src(file, l.order())); err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(l.svc, func(*http.Request) (domain.Principal, error) { return l.attorney, nil })
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()
	body := readAll(t, get(t, srv, "/calendar/court-proposals"))
	if !strings.Contains(body, `data-panel="rules"`) || !strings.Contains(body, `class="matter-grid cal-grid one"`) {
		t.Fatalf("default queue: %.600s", body)
	}
	id := proposalID(t, body, "2026-03-03")
	review := readAll(t, get(t, srv, "/calendar/court-proposals/"+id))
	if strings.Contains(review, `data-panel="checks"`) || !strings.Contains(review, `data-panel="decide"`) {
		t.Fatalf("default review: %.600s", review)
	}

	h.Layouts = sideLayouts{side: PanelProposals, hidden: PanelRules}
	body = readAll(t, get(t, srv, "/calendar/court-proposals?waiting=1"))
	side := body[strings.Index(body, `<aside class="matter-side"`):]
	if strings.Contains(body, `data-panel="rules"`) || !strings.Contains(side, `data-panel="proposals"`) || !strings.Contains(body, `data-page="calendar-court-proposals"`) {
		t.Fatalf("arranged queue: %.2000s", body)
	}
	edit := readAll(t, get(t, srv, "/calendar/court-proposals?edit=1&waiting=1"))
	for _, want := range []string{`id="hidden-panels"`, `action="/pages/calendar-court-proposals/panels/rules/show"`, `name="back" value="/calendar/court-proposals"`, `id="court-drop"`} {
		if !strings.Contains(edit, want) {
			t.Fatalf("Customize queue lacks %s", want)
		}
	}
	h.Layouts = sideLayouts{}
	edit = readAll(t, get(t, srv, "/calendar/court-proposals/"+id+"?edit=1"))
	if !strings.Contains(edit, `data-panel="checks"`) || !strings.Contains(edit, `action="/pages/calendar-court-proposal/panels/decide/side"`) {
		t.Fatalf("Customize review: %.2000s", edit)
	}
}
