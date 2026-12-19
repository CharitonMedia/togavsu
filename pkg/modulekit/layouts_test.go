package modulekit_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

const layoutManifestBase = `id: layout-kit
name: Layout Kit
version: "%s"
author: Synthetic author
container:
  image: example/mod
  digest: sha256:0000000000000000000000000000000000000000000000000000000000000000
  port: 8080
permissions:
  - scope: matters:read
`

const layoutPagesYAML = `layout_pages:
  - id: review
    title: Review
    panels:
      - id: list
        title: List
`

// layout_pages passes the package checks, the marketplace listing read and the update
// check, both added in an update and kept across one.
func TestLayoutPagesPackageChecks(t *testing.T) {
	pkg := func(version, extra string) []byte {
		raw, err := modulekit.Archive(map[string][]byte{modulekit.ManifestFile: []byte(strings.Replace(layoutManifestBase, "%s", version, 1) + extra)})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	plain, with, next := pkg("1.0.0", ""), pkg("1.1.0", layoutPagesYAML), pkg("1.2.0", layoutPagesYAML)
	p, _, err := modulekit.CheckPackage(with)
	if err != nil || len(p.Manifest.LayoutPages) != 1 || p.Manifest.PageLayouts()[0].ID != "m.layout-kit.review" {
		t.Fatalf("check: %+v %v", p, err)
	}
	if m, err := modulekit.ReadManifest(with); err != nil || m.ID != "layout-kit" {
		t.Fatalf("listing read: %+v %v", m, err)
	}
	for _, c := range [][2][]byte{{plain, with}, {with, next}} {
		if err := modulekit.CheckUpgrade(c[0], c[1]); err != nil {
			t.Fatalf("upgrade: %v", err)
		}
		if err := modulekit.CheckUpdate(c[0], c[1]); err != nil {
			t.Fatalf("update: %v", err)
		}
	}
	if modulekit.LayoutPageID("layout-kit", "review") != "m.layout-kit.review" {
		t.Fatal("LayoutPageID")
	}
}

// fakeLayoutCore answers the module layout calls with a fixed arrangement and records
// what it was asked.
func fakeLayoutCore(t *testing.T, calls *[]string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		raw, _ := json.Marshal(body)
		*calls = append(*calls, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization")+" "+r.Header.Get(modulekit.ContextHeader)+" "+string(raw))
		if strings.Contains(r.URL.Path, "/setups") && r.Method == http.MethodPost && body["name"] == "Taken" {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"conflict","message":"a saved layout already has that name"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(modulekit.LayoutArrangement{Page: "m.layout-kit.review", Panels: []modulekit.LayoutPanel{
			{ID: "a", Title: "A <b>", Column: "main"}, {ID: "b", Title: "B", Column: "main", Hidden: true},
			{ID: "c", Title: "C", Column: "main", Order: 1}, {ID: "d", Title: "D", Column: "side", Side: true}},
			Setups:  []modulekit.LayoutSetup{{ID: "s-1", Name: "Mine"}},
			Options: []modulekit.LayoutSetup{{ID: modulekit.LayoutStandard, Name: "Standard layout", Current: true}},
			Roles:   []modulekit.LayoutRole{{Role: "staff", Label: "Staff"}},
			Current: "Standard layout", SetupLimit: 10, CanSave: true})
	}))
}

// The client sends the module token and the viewer's context; the view draws the
// controls with each panel's visible neighbor; the handler posts back, keeps the
// return address on this site and shows refusals as a notice.
func TestLayoutClientViewAndHandler(t *testing.T) {
	var calls []string
	core := fakeLayoutCore(t, &calls)
	defer core.Close()
	lc := modulekit.LayoutClient{Core: core.URL, Token: "mod-token", Module: "layout-kit"}

	screen := httptest.NewRequest(http.MethodGet, "/review?context=ctx-1&edit=1&layout_notice=Hi", nil)
	screen.Header.Set(modulekit.FrameSessionCSRFHeader, "frame-csrf")
	v, err := modulekit.LayoutViewFor(screen, lc, "review", "/m/layout-kit/layout")
	if err != nil {
		t.Fatal(err)
	}
	if v.Back != "/m/layout-kit/review?context=ctx-1" || !v.Editing || v.Notice != "Hi" || v.Context != "ctx-1" || v.CSRF != "frame-csrf" {
		t.Fatalf("view: %+v", v)
	}
	if want := "GET /api/v1/modules/layout-kit/layout-pages/review Bearer mod-token ctx-1 null"; calls[0] != want {
		t.Fatalf("arrangement call: %q", calls[0])
	}
	if got := v.Column("", false); len(got) != 2 || got[0].ID != "a" || got[1].ID != "c" {
		t.Fatalf("main column: %+v", got)
	}
	bar := string(v.Bar())
	for _, want := range []string{`class="page-setups"`, `action="/m/layout-kit/layout/reset"`, `name="context" value="ctx-1"`, `name="csrf" value="frame-csrf"`, "Showing Standard layout", `id="edit-done"`, `id="customize-hint"`, `id="layout-notice">Hi<`, `id="role-start"`, "Use as the starting layout for", ">Rename<", ">Overwrite<"} {
		if !strings.Contains(bar, want) {
			t.Fatalf("bar lacks %s: %s", want, bar)
		}
	}
	// a moves down past c (b is hidden between them); a can't move up.
	btns := string(v.Buttons("a"))
	if !strings.Contains(btns, `name="op" value="down"`) || !strings.Contains(btns, `name="past" value="c"`) || strings.Contains(btns, `value="up"`) || !strings.Contains(btns, "Hide: A &lt;b&gt;") {
		t.Fatalf("buttons for a: %s", btns)
	}
	if !strings.Contains(string(v.Buttons("d")), "Move to main column") || v.Buttons("b") != "" {
		t.Fatal("side panel or hidden panel buttons")
	}
	if h := string(v.HiddenPanels("")); !strings.Contains(h, "B ") || !strings.Contains(h, `value="show"`) {
		t.Fatalf("hidden panels: %s", h)
	}
	v.Editing = false
	closed := string(v.Bar())
	if v.Buttons("a") != "" || v.HiddenPanels("") != "" || !strings.Contains(closed, `id="edit-layout"`) || strings.Contains(closed, `id="role-start"`) {
		t.Fatal("controls outside Customize")
	}

	h := modulekit.LayoutFormHandler(lc)
	post := func(action string, form url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/layout/"+action, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	base := url.Values{"context": {"ctx-1"}, "page": {"review"}, "back": {"/m/layout-kit/review?context=ctx-1"}}
	with := func(kv ...string) url.Values {
		f := url.Values{}
		for k, v := range base {
			f[k] = v
		}
		for i := 0; i+1 < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return f
	}
	w := post("panel", with("panel", "a", "op", "down", "past", "c", "edit", "1"))
	if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || !strings.HasPrefix(loc, "/m/layout-kit/review?") || !strings.Contains(loc, "edit=1") || !strings.Contains(loc, "layout_notice=Panel+moved+down.") {
		t.Fatalf("panel post: %d %s", w.Code, loc)
	}
	if last := calls[len(calls)-1]; last != `POST /api/v1/modules/layout-kit/layout-pages/review/panels/a/down Bearer mod-token ctx-1 {"past":"c"}` {
		t.Fatalf("panel call: %s", last)
	}
	w = post("save", with("name", "Taken"))
	if loc := w.Header().Get("Location"); !strings.Contains(loc, "already+has+that+name") || strings.Contains(loc, "edit=1") {
		t.Fatalf("refused save: %s", loc)
	}
	post("rename", with("setup_id", "s-1", "name", "Queues"))
	if last := calls[len(calls)-1]; !strings.Contains(last, "/setups/s-1/rename") || !strings.Contains(last, `"name":"Queues"`) {
		t.Fatalf("rename call: %s", last)
	}
	post("overwrite", with("setup_id", "s-1"))
	if last := calls[len(calls)-1]; !strings.Contains(last, "/setups/s-1/overwrite") {
		t.Fatalf("overwrite call: %s", last)
	}
	post("role", with("role", "staff", "edit", "1"))
	if last := calls[len(calls)-1]; !strings.Contains(last, "/role-layout") || !strings.Contains(last, `"role":"staff"`) {
		t.Fatalf("role call: %s", last)
	}
	post("delete", with("setup_id", "s-1"))
	if last := calls[len(calls)-1]; !strings.HasPrefix(last, "DELETE /api/v1/modules/layout-kit/layout-pages/review/setups/s-1 ") {
		t.Fatalf("delete call: %s", last)
	}
	for _, bad := range []string{"//evil.example/x", "https://evil.example/", "/\\evil", ""} {
		if loc := post("reset", with("back", bad)).Header().Get("Location"); !strings.HasPrefix(loc, "/?") {
			t.Fatalf("back %q sent the frame to %s", bad, loc)
		}
	}
	if w := post("nope", base); w.Code != http.StatusNotFound {
		t.Fatalf("unknown action: %d", w.Code)
	}
	r := httptest.NewRequest(http.MethodGet, "/layout/panel", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", rec.Code)
	}
	if _, err := lc.Arrangement(t.Context(), "", "review"); err == nil {
		t.Fatal("a call with no context token was sent")
	}
	n := len(calls)
	if _, err := lc.SaveSetup(t.Context(), "ctx-1", "review", "Taken", false); modulekit.Code(err) != domain.CodeConflict || len(calls) != n+1 {
		t.Fatalf("refusal code: %v", err)
	}
}
