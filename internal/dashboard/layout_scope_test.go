package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

func TestWriteOnlyModuleLayoutAnswerHidesTheArrangement(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t, nil)
	if err := svc.AddModulePages("mod-a", []pagelayout.Page{reviewPage("mod-a")}); err != nil {
		t.Fatal(err)
	}
	page := pagelayout.ModulePageID("mod-a", "review")
	h := &Handler{Svc: svc}
	writeOnly := asModule(staffP, "mod-a")
	writeOnly.Scopes = []string{"layouts:write"}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/me/layout/panels/intro/hide?page="+page, strings.NewReader(`{}`))
	req.SetPathValue("panel", "intro")
	req.SetPathValue("op", "hide")
	rec := httptest.NewRecorder()
	h.movePanelJSON(rec, req, writeOnly)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"acknowledged":true`) || strings.Contains(rec.Body.String(), "intro") || strings.Contains(rec.Body.String(), "widgets") {
		t.Fatalf("write-only panel move: %d %s", rec.Code, rec.Body.String())
	}
	ws, err := svc.WorkingOn(ctx, staffP, page)
	if err != nil || !ws[0].Hidden {
		t.Fatalf("hide did not stick: %+v %v", ws, err)
	}
	both := asModule(staffP, "mod-a")
	both.Scopes = []string{"layouts:read", "layouts:write"}
	save := httptest.NewRequest(http.MethodPost, "/api/v1/me/layouts?page="+page, strings.NewReader(`{"name":"Secret setup","widgets":[]}`))
	saved := httptest.NewRecorder()
	h.createLayoutJSON(saved, save, both)
	if saved.Code != http.StatusCreated || !strings.Contains(saved.Body.String(), "Secret setup") {
		t.Fatalf("read+write save: %d %s", saved.Code, saved.Body.String())
	}
	quiet := httptest.NewRequest(http.MethodPost, "/api/v1/me/layouts?page="+page, strings.NewReader(`{"name":"Quiet setup","widgets":[]}`))
	hidden := httptest.NewRecorder()
	h.createLayoutJSON(hidden, quiet, writeOnly)
	if hidden.Code != http.StatusOK || strings.Contains(hidden.Body.String(), "Quiet setup") || strings.Contains(hidden.Body.String(), "widgets") {
		t.Fatalf("write-only save: %d %s", hidden.Code, hidden.Body.String())
	}
	// A stored replay still holds the arrangement. The current token has no read scope,
	// so the answer is the acknowledgement and the stored write is not run again.
	ran := 0
	h.Idem = func(context.Context, domain.Principal, string, string, []byte, func(context.Context) (int, any, error)) (int, any, bool, error) {
		return http.StatusCreated, json.RawMessage(`{"page":"` + page + `","name":"Secret setup","widgets":[{"widget_id":"intro"}]}`), true, nil
	}
	replay := httptest.NewRecorder()
	h.finishJSON(replay, quiet, writeOnly, "createLayout", []byte(`{}`), func(context.Context) (int, any, error) {
		ran++
		return http.StatusCreated, Layout{Name: "ran again"}, nil
	})
	if ran != 0 || strings.Contains(replay.Body.String(), "Secret setup") || !strings.Contains(replay.Body.String(), `"acknowledged":true`) {
		t.Fatalf("replay disclosed the arrangement: ran %d %s", ran, replay.Body.String())
	}
	readReplay := httptest.NewRecorder()
	h.finishJSON(readReplay, quiet, both, "createLayout", []byte(`{}`), func(context.Context) (int, any, error) {
		ran++
		return http.StatusCreated, Layout{Name: "ran again"}, nil
	})
	if ran != 0 || readReplay.Code != http.StatusCreated || !strings.Contains(readReplay.Body.String(), "Secret setup") {
		t.Fatalf("authorized module replay lost its arrangement: ran %d, %d %s", ran, readReplay.Code, readReplay.Body.String())
	}
}
