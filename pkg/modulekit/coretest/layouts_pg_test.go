package coretest_test

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// layoutManifest is a module with one arrangeable screen, framed as a home tab.
func layoutManifest(id, version, extraPanel string) []byte {
	return []byte(fmt.Sprintf(`id: %[1]s
name: Layout %[1]s
version: "%[2]s"
author: Synthetic author
network: []
container:
  image: ghcr.io/example/%[1]s
  digest: sha256:2222222222222222222222222222222222222222222222222222222222222222
  port: 8080
permissions:
  - scope: matters:read
    reason: Read matters named on the screen.
  - scope: layouts:read
    reason: Read the viewer's arrangement of this module's screens.
  - scope: layouts:write
    reason: Change the viewer's arrangement of this module's screens.
tabs:
  - id: review
    title: Review
    placement: home
    path: /review
layout_pages:
  - id: review
    title: Review queue
    panels:
      - id: intro
        title: Intro
      - id: list
        title: Waiting list
      - id: notes
        title: Notes
      - id: help
        title: Help
        side: true
%[3]s
  - id: secrets
    title: Secrets
    panels:
      - id: queue
        title: Queue
`, id, version, extraPanel))
}

// layoutScreen is the module side, as a module author writes it with the kit: the
// screen draws its panels in the viewer's order with the setup bar and Customize
// buttons, and the form handler makes the changes.
func layoutScreen(id string) func(coretest.Module) http.Handler {
	return func(m coretest.Module) http.Handler {
		lc := modulekit.LayoutClient{Core: m.CoreURL, Token: m.Token, Module: id}
		mux := http.NewServeMux()
		mux.Handle("/layout/", modulekit.LayoutFormHandler(lc))
		mux.HandleFunc("GET /review", func(w http.ResponseWriter, r *http.Request) {
			v, err := modulekit.LayoutViewFor(r, lc, "review", "/m/"+id+"/layout")
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			var b strings.Builder
			b.WriteString(`<link rel="stylesheet" href="` + modulekit.CoreStylesheet + `">` + string(v.Bar()) + `<main>`)
			for _, side := range []bool{false, true} {
				if side {
					b.WriteString(`</main><aside>`)
				}
				for _, p := range v.Column("", side) {
					b.WriteString(`<section class="card panel" data-panel="` + p.ID + `"><div class="panel-head"><h2>` + p.Title + `</h2>` + string(v.Buttons(p.ID)) + `</div></section>`)
				}
			}
			b.WriteString(`</aside>` + string(v.HiddenPanels("")))
			_, _ = w.Write([]byte(b.String()))
		})
		return mux
	}
}

var (
	panelRe  = regexp.MustCompile(`data-panel="([a-z-]+)"`)
	backRe   = regexp.MustCompile(`name="back" value="([^"]*)"`)
	noticeRe = regexp.MustCompile(`id="layout-notice">([^<]*)<`)
)

// drawn is the screen's panel order: main column, "|", side column.
func drawn(body string) string {
	main, side, _ := strings.Cut(body, "<aside>")
	ids := func(s string) string {
		var out []string
		for _, m := range panelRe.FindAllStringSubmatch(s, -1) {
			out = append(out, m[1])
		}
		return strings.Join(out, " ")
	}
	return ids(main) + "|" + ids(side)
}

func TestModuleScreenLayoutsRoundTrip(t *testing.T) {
	c := coretest.New(t)
	const modA, modB = "layout-a", "layout-b"
	c.Serve(modA, layoutScreen(modA))
	c.Serve(modB, layoutScreen(modB))
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	c.TrustKey("Layout sample key", pub)
	build := func(id, version, extra string) []byte {
		signed, err := modulekit.Build(priv, map[string][]byte{modulekit.ManifestFile: layoutManifest(id, version, extra)})
		if err != nil {
			t.Fatal(err)
		}
		return signed
	}
	for _, id := range []string{modA, modB} {
		c.Install(build(id, "1.0.0", ""))
		c.ApproveAll(id)
	}
	// A module approved only for matters:read cannot read or change layouts, including
	// a role's starting layout.
	c.Serve("layout-c", layoutScreen("layout-c"))
	refusedSrc := strings.ReplaceAll(string(layoutManifest("layout-c", "1.0.0", "")), "  - scope: layouts:read\n    reason: Read the viewer's arrangement of this module's screens.\n  - scope: layouts:write\n    reason: Change the viewer's arrangement of this module's screens.\n", "")
	refused, err := modulekit.Build(priv, map[string][]byte{modulekit.ManifestFile: []byte(refusedSrc)})
	if err != nil {
		t.Fatal(err)
	}
	c.Install(refused)
	c.ApproveAll("layout-c")
	refusedTok := c.ContextFor(coretest.Staff, "layout-c", "")
	refusedBot := c.ModuleClient("layout-c")
	for _, call := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/modules/layout-c/layout-pages/review"},
		{http.MethodPost, "/api/v1/modules/layout-c/layout-pages/review/panels/intro/hide"},
		{http.MethodPost, "/api/v1/modules/layout-c/layout-pages/review/role-layout"},
	} {
		r := refusedBot.Do(call.method, call.path, map[string]any{}, coretest.ContextHeader, refusedTok)
		if r.Code != http.StatusForbidden || !strings.Contains(r.Body, "layouts:") {
			t.Fatalf("unapproved layout call %s %s: %d %s", call.method, call.path, r.Code, r.Body)
		}
	}
	// layouts:read can read and cannot write. layouts:write can change the page and
	// its answer does not include the arrangement or a setup name. Both scopes, used
	// by layout-a below, return the arrangement.
	installScope := func(id, drop string) {
		t.Helper()
		src := strings.ReplaceAll(string(layoutManifest(id, "1.0.0", "")), drop, "")
		signed, err := modulekit.Build(priv, map[string][]byte{modulekit.ManifestFile: []byte(src)})
		if err != nil {
			t.Fatal(err)
		}
		c.Serve(id, layoutScreen(id))
		c.Install(signed)
		c.ApproveAll(id)
	}
	installScope("layout-r", "  - scope: layouts:write\n    reason: Change the viewer's arrangement of this module's screens.\n")
	installScope("layout-w", "  - scope: layouts:read\n    reason: Read the viewer's arrangement of this module's screens.\n")
	readTok := c.ContextFor(coretest.Staff, "layout-r", "")
	readBot := c.ModuleClient("layout-r")
	if got := readBot.Do(http.MethodGet, "/api/v1/modules/layout-r/layout-pages/review", nil, coretest.ContextHeader, readTok); got.Code != http.StatusOK || !strings.Contains(got.Body, "intro") {
		t.Fatalf("read-only arrangement: %d %s", got.Code, got.Body)
	}
	if denied := readBot.Do(http.MethodPost, "/api/v1/modules/layout-r/layout-pages/review/panels/intro/hide", map[string]any{}, coretest.ContextHeader, readTok); denied.Code != http.StatusForbidden {
		t.Fatalf("read-only write: %d %s", denied.Code, denied.Body)
	}
	writeTok := c.ContextFor(coretest.Staff, "layout-w", "")
	writeBot := c.ModuleClient("layout-w")
	if denied := writeBot.Do(http.MethodGet, "/api/v1/modules/layout-w/layout-pages/review", nil, coretest.ContextHeader, writeTok); denied.Code != http.StatusForbidden {
		t.Fatalf("write-only read: %d %s", denied.Code, denied.Body)
	}
	ack := writeBot.Do(http.MethodPost, "/api/v1/modules/layout-w/layout-pages/review/panels/intro/hide", map[string]any{}, coretest.ContextHeader, writeTok)
	if ack.Code != http.StatusOK || !strings.Contains(ack.Body, `"acknowledged":true`) || strings.Contains(ack.Body, "intro") || strings.Contains(ack.Body, "setups") {
		t.Fatalf("write-only acknowledgement: %d %s", ack.Code, ack.Body)
	}
	if working := c.As(coretest.Staff).Must(http.StatusOK, "GET", "/api/v1/me/layout?page=m.layout-w.review", nil); !strings.Contains(working.Body, `"hidden":true`) {
		t.Fatalf("write-only hide did not stick: %s", working.Body)
	}
	quiet := writeBot.Do(http.MethodPost, "/api/v1/modules/layout-w/layout-pages/review/setups", map[string]any{"name": "Quiet name", "default": false}, coretest.ContextHeader, writeTok)
	if quiet.Code != http.StatusOK || strings.Contains(quiet.Body, "Quiet name") || strings.Contains(quiet.Body, "panels") {
		t.Fatalf("write-only save: %d %s", quiet.Code, quiet.Body)
	}
	if c.Count(`SELECT count(*) FROM home_layouts WHERE name = 'Quiet name'`) != 1 {
		t.Fatal("write-only save did not store the setup")
	}
	if c.Count(`SELECT count(*) FROM events WHERE summary LIKE '%Quiet name%'`) != 0 {
		t.Fatal("write-only save published the setup name")
	}
	// A layout move is replayed from the durable store: the same key does not move or
	// publish again, a different body conflicts, a refusal is replayed, and a key past
	// the retention window runs again.
	hidePath := "/api/v1/modules/layout-w/layout-pages/review/panels/list/hide"
	beforeMoves := c.Count(`SELECT count(*) FROM events WHERE action = 'layout.updated' AND summary LIKE '%m.layout-w.review'`)
	moved := writeBot.Do(http.MethodPost, hidePath, map[string]any{}, coretest.ContextHeader, writeTok, "Idempotency-Key", "panel-keep-1")
	if moved.Code != http.StatusOK || strings.Contains(moved.Body, "panels") {
		t.Fatalf("write-only move: %d %s", moved.Code, moved.Body)
	}
	if n := c.Count(`SELECT count(*) FROM events WHERE action = 'layout.updated' AND summary LIKE '%m.layout-w.review'`); n != beforeMoves+1 {
		t.Fatalf("move events %d, before %d", n, beforeMoves)
	}
	if n := c.Count(`SELECT count(*) FROM core_idempotency WHERE idem_key = 'panel-keep-1'`); n != 1 {
		t.Fatalf("durable replay rows %d", n)
	}
	replayed := writeBot.Do(http.MethodPost, hidePath, map[string]any{}, coretest.ContextHeader, writeTok, "Idempotency-Key", "panel-keep-1")
	if replayed.Code != moved.Code || strings.TrimSpace(replayed.Body) != strings.TrimSpace(moved.Body) {
		t.Fatalf("replay %d %s", replayed.Code, replayed.Body)
	}
	if n := c.Count(`SELECT count(*) FROM events WHERE action = 'layout.updated' AND summary LIKE '%m.layout-w.review'`); n != beforeMoves+1 {
		t.Fatalf("replay published again: %d", n)
	}
	if conflict := writeBot.Do(http.MethodPost, hidePath, map[string]any{"past": "intro"}, coretest.ContextHeader, writeTok, "Idempotency-Key", "panel-keep-1"); conflict.Code != http.StatusConflict {
		t.Fatalf("changed replay: %d %s", conflict.Code, conflict.Body)
	}
	nope := "/api/v1/modules/layout-w/layout-pages/review/panels/missing/hide"
	missing := writeBot.Do(http.MethodPost, nope, map[string]any{}, coretest.ContextHeader, writeTok, "Idempotency-Key", "panel-nope")
	if missing.Code < 400 || missing.Code >= 500 {
		t.Fatalf("missing panel: %d %s", missing.Code, missing.Body)
	}
	againMissing := writeBot.Do(http.MethodPost, nope, map[string]any{}, coretest.ContextHeader, writeTok, "Idempotency-Key", "panel-nope")
	if againMissing.Code != missing.Code || strings.TrimSpace(againMissing.Body) != strings.TrimSpace(missing.Body) {
		t.Fatalf("refused replay %d %s", againMissing.Code, againMissing.Body)
	}
	if n := c.Count(`SELECT count(*) FROM events WHERE action = 'layout.updated' AND summary LIKE '%missing%'`); n != 0 {
		t.Fatal("a refused move was published")
	}
	dbKeep, err := sql.Open("pgx", c.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dbKeep.Close() })
	keepCtx := context.Background()
	if _, err := dbKeep.ExecContext(keepCtx, `SET search_path TO core`); err != nil {
		t.Fatal(err)
	}
	if _, err := dbKeep.ExecContext(keepCtx, `UPDATE core_idempotency SET created_at = 1 WHERE idem_key = 'panel-keep-1'`); err != nil {
		t.Fatal(err)
	}
	expired := writeBot.Do(http.MethodPost, hidePath, map[string]any{}, coretest.ContextHeader, writeTok, "Idempotency-Key", "panel-keep-1")
	if expired.Code != http.StatusOK {
		t.Fatalf("expired key: %d %s", expired.Code, expired.Body)
	}
	if n := c.Count(`SELECT count(*) FROM events WHERE action = 'layout.updated' AND summary LIKE '%m.layout-w.review'`); n != beforeMoves+2 {
		t.Fatalf("expired key did not run again: %d", n)
	}
	pageA := modulekit.LayoutPageID(modA, "review")
	pagesListed := func(who string) string {
		t.Helper()
		var all string
		path := "/api/v1/layout-pages"
		seen := map[string]bool{}
		for n := 0; n < 30; n++ {
			r := c.As(who).Must(http.StatusOK, "GET", path, nil)
			all += r.Body
			var env struct {
				Page struct {
					Next *string `json:"next_cursor"`
				} `json:"page"`
			}
			if err := json.Unmarshal([]byte(r.Body), &env); err != nil {
				t.Fatal(err)
			}
			if env.Page.Next == nil || *env.Page.Next == "" {
				return all
			}
			if seen[*env.Page.Next] {
				t.Fatalf("layout pages repeated cursor %s", *env.Page.Next)
			}
			seen[*env.Page.Next] = true
			path = "/api/v1/layout-pages?cursor=" + url.QueryEscape(*env.Page.Next)
		}
		t.Fatal("layout pages did not end")
		return ""
	}
	if body := pagesListed(coretest.Staff); !strings.Contains(body, `"id":"`+pageA+`"`) || !strings.Contains(body, `"id":"m.layout-b.review"`) {
		t.Fatalf("installed modules' pages are not listed: %s", body)
	}

	frame := c.NewClient() // a frame is an opaque origin: no session cookie
	open := func(who, query string) (string, string) {
		t.Helper()
		tok := c.ContextFor(who, modA, "")
		r := frame.Do("GET", "/m/"+modA+"/review?context="+url.QueryEscape(tok)+query, nil)
		if r.Code != http.StatusOK {
			t.Fatalf("screen as %s: %d %s", who, r.Code, r.Body)
		}
		return r.Body, tok
	}
	post := func(body, tok, action string, form url.Values) string {
		t.Helper()
		m := backRe.FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("no back field: %s", body)
		}
		form.Set("context", tok)
		form.Set("page", "review")
		form.Set("back", html.UnescapeString(m[1]))
		r := frame.Do("POST", "/m/"+modA+"/layout/"+action, form)
		if r.Code != http.StatusSeeOther || !strings.HasPrefix(r.Loc, "/m/"+modA+"/review?") {
			t.Fatalf("%s: %d %s %s", action, r.Code, r.Loc, r.Body)
		}
		return r.Loc
	}

	// Staff open the screen as the module ships it, then Customize it in the frame.
	body, tok := open(coretest.Staff, "")
	if strings.Contains(body, `name="csrf"`) {
		t.Fatal("a cookie-free frame included a csrf field")
	}
	// A browser that sends the session cookie gets the frame CSRF in every layout form,
	// and the core's cookie-write gate accepts that token and refuses a form without it.
	sessTok := c.ContextFor(coretest.Staff, modA, "")
	sess := c.Staff.Do("GET", "/m/"+modA+"/review?context="+url.QueryEscape(sessTok)+"&edit=1", nil)
	if sess.Code != http.StatusOK {
		t.Fatalf("session screen: %d %s", sess.Code, sess.Body)
	}
	csrfMatch := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(sess.Body)
	backMatch := backRe.FindStringSubmatch(sess.Body)
	if csrfMatch == nil || backMatch == nil {
		t.Fatalf("session form: %s", sess.Body)
	}
	sessionPost := func(csrf string) coretest.Resp {
		t.Helper()
		form := url.Values{"context": {sessTok}, "page": {"review"}, "back": {html.UnescapeString(backMatch[1])}, "panel": {"help"}, "op": {"hide"}, "edit": {"1"}}
		if csrf != "" {
			form.Set("csrf", csrf)
		}
		return c.Staff.Do("POST", "/m/"+modA+"/layout/panel", form, "X-CSRF-Token", "")
	}
	if denied := sessionPost(""); denied.Code != http.StatusForbidden {
		t.Fatalf("session post without csrf: %d %s", denied.Code, denied.Body)
	}
	if moved := sessionPost(csrfMatch[1]); moved.Code != http.StatusSeeOther {
		t.Fatalf("session post with the frame csrf: %d %s", moved.Code, moved.Body)
	}
	if body, _ = open(coretest.Staff, ""); drawn(body) != "intro list notes|" {
		t.Fatalf("session hide did not stick: %q", drawn(body))
	}
	shown := url.Values{"context": {sessTok}, "page": {"review"}, "back": {html.UnescapeString(backMatch[1])}, "panel": {"help"}, "op": {"show"}, "edit": {"1"}, "csrf": {csrfMatch[1]}}
	if back := c.Staff.Do("POST", "/m/"+modA+"/layout/panel", shown, "X-CSRF-Token", ""); back.Code != http.StatusSeeOther {
		t.Fatalf("session show: %d %s", back.Code, back.Body)
	}
	body, tok = open(coretest.Staff, "")
	if got := drawn(body); got != "intro list notes|help" || !strings.Contains(body, `class="page-setups"`) || !strings.Contains(body, "Showing Standard layout") {
		t.Fatalf("standard screen: %q %s", got, body)
	}
	body, tok = open(coretest.Staff, "&edit=1")
	if !strings.Contains(body, `aria-label="Hide: Intro"`) || !strings.Contains(body, `id="hidden-panels"`) {
		t.Fatalf("customize buttons missing: %s", body)
	}
	loc := post(body, tok, "panel", url.Values{"panel": {"intro"}, "op": {"hide"}, "edit": {"1"}})
	if !strings.Contains(loc, "edit=1") || !strings.Contains(loc, "layout_notice=Panel+hidden.") {
		t.Fatalf("panel change return address: %s", loc)
	}
	post(body, tok, "panel", url.Values{"panel": {"notes"}, "op": {"up"}, "past": {"list"}, "edit": {"1"}})
	body, tok = open(coretest.Staff, "")
	if got := drawn(body); got != "notes list|help" || !strings.Contains(body, "Unsaved changes") {
		t.Fatalf("staff after moves: %q", got)
	}
	// Staff's arrangement is theirs: the attorney still sees the standard screen.
	if attyBody, _ := open(coretest.Attorney, ""); drawn(attyBody) != "intro list notes|help" {
		t.Fatalf("attorney sees staff's arrangement: %q", drawn(attyBody))
	}
	// Agents read and write the same layout through the layout API.
	if r := c.Staff.Must(http.StatusOK, "GET", "/api/v1/me/layout?page="+pageA, nil); !strings.Contains(r.Body, `"widget_id":"intro"`) || !strings.Contains(r.Body, `"hidden":true`) {
		t.Fatalf("agent read: %s", r.Body)
	}
	c.Attorney.Must(http.StatusOK, "PUT", "/api/v1/me/layout?page="+pageA, map[string]any{"widgets": []map[string]any{
		{"widget_id": "help", "x": 0, "y": 0, "w": 8, "h": 1}, {"widget_id": "list", "x": 0, "y": 1, "w": 8, "h": 1, "hidden": true}}})
	if attyBody, _ := open(coretest.Attorney, ""); drawn(attyBody) != "help intro notes|" {
		t.Fatalf("attorney after agent write: %q", drawn(attyBody))
	}
	if body, _ = open(coretest.Staff, ""); drawn(body) != "notes list|help" {
		t.Fatalf("staff changed by the attorney's write: %q", drawn(body))
	}

	// Setups through the forms: save as default, reset to standard, reset to default.
	post(body, tok, "save", url.Values{"name": {"My queue"}, "default": {"on"}})
	body, tok = open(coretest.Staff, "")
	if !strings.Contains(body, "Showing My queue") || !strings.Contains(body, "My queue (default)") {
		t.Fatalf("saved setup: %s", body)
	}
	loc = post(body, tok, "reset", url.Values{"setup_id": {string(modulekit.LayoutStandard)}})
	if !strings.Contains(loc, "layout_notice=Opened+the+setup.") {
		t.Fatalf("reset notice: %s", loc)
	}
	if body, tok = open(coretest.Staff, ""); drawn(body) != "intro list notes|help" {
		t.Fatalf("reset to standard: %q", drawn(body))
	}
	post(body, tok, "reset", url.Values{})
	if body, tok = open(coretest.Staff, ""); drawn(body) != "notes list|help" {
		t.Fatalf("reset to the default setup: %q", drawn(body))
	}
	// A refused change comes back as a notice on the screen.
	loc = post(body, tok, "save", url.Values{"name": {"My queue"}})
	if body, _ = open(coretest.Staff, "&"+strings.SplitN(loc, "?", 2)[1]); !noticeRe.MatchString(body) || !strings.Contains(body, "already has that name") {
		t.Fatalf("refusal notice: %s", body)
	}

	// The typed client: module b can't read or change module a's page, a context token
	// for module b doesn't open module a's page, and a call needs a viewer.
	ctx := context.Background()
	tokB := c.ContextFor(coretest.Staff, modB, "")
	clientB := modulekit.LayoutClient{Core: c.URL, Token: c.Last(modB).Secrets["togavsu_api_token"], Module: modA}
	if _, err := clientB.Arrangement(ctx, tokB, "review"); modulekit.Code(err) != domain.CodeForbidden {
		t.Fatalf("module b read module a's page: %v", err)
	}
	if _, err := clientB.PanelOp(ctx, tokB, "review", "list", modulekit.PanelHide, ""); modulekit.Code(err) != domain.CodeForbidden {
		t.Fatalf("module b changed module a's page: %v", err)
	}
	clientA := modulekit.LayoutClient{Core: c.URL, Token: c.Last(modA).Secrets["togavsu_api_token"], Module: modA}
	if _, err := clientA.Arrangement(ctx, tokB, "review"); modulekit.Code(err) != domain.CodeForbidden {
		t.Fatalf("module b's context opened module a's page: %v", err)
	}
	if r := c.ModuleClient(modA).Do("GET", "/api/v1/modules/"+modA+"/layout-pages/review", nil); r.Code != http.StatusBadRequest {
		t.Fatalf("a call with no viewer: %d %s", r.Code, r.Body)
	}
	if _, err := clientA.Arrangement(ctx, c.ContextFor(coretest.Staff, modA, ""), "missing"); modulekit.Code(err) != domain.CodeNotFound {
		t.Fatalf("an undeclared page: %v", err)
	}
	ownB := modulekit.LayoutClient{Core: c.URL, Token: clientB.Token, Module: modB}
	hidden := func(a modulekit.LayoutArrangement, id string) bool {
		for _, p := range a.Panels {
			if p.ID == id {
				return p.Hidden
			}
		}
		t.Fatalf("no panel %s in %+v", id, a)
		return false
	}
	// A layout page named secrets keeps the viewer's context. The secrets exception is
	// only the module secret route, so this page's panel write sticks.
	secretPage, err := clientA.PanelOp(ctx, c.ContextFor(coretest.Staff, modA, ""), "secrets", "queue", modulekit.PanelHide, "")
	if err != nil || !hidden(secretPage, "queue") {
		t.Fatalf("secrets page: %+v %v", secretPage, err)
	}
	a, err := ownB.PanelOp(ctx, tokB, "review", "list", modulekit.PanelHide, "")
	if err != nil || len(a.Panels) != 4 || !hidden(a, "list") || a.Page != "m.layout-b.review" {
		t.Fatalf("module b's own page: %+v %v", a, err)
	}
	if a, _ := clientA.Arrangement(ctx, c.ContextFor(coretest.Staff, modA, ""), "review"); a.Current != "My queue" || hidden(a, "list") {
		t.Fatalf("module a's page changed with module b's: %+v", a)
	}
	// A named-setup write publishes one event. The same Idempotency-Key returns that
	// answer again and does not save or publish a second time. A different body conflicts.
	staffTok := c.ContextFor(coretest.Staff, modA, "")
	savePath := "/api/v1/modules/" + modA + "/layout-pages/review/setups"
	botA := c.ModuleClient(modA)
	beforeRead := c.Count(`SELECT count(*) FROM audit_log WHERE entity = 'module:` + modA + `' AND field = 'layout.read'`)
	if _, err := clientA.Arrangement(ctx, staffTok, "review"); err != nil {
		t.Fatal(err)
	}
	if n := c.Count(`SELECT count(*) FROM audit_log WHERE entity = 'module:` + modA + `' AND field = 'layout.read'`); n != beforeRead+1 {
		t.Fatalf("layout read audit rows %d, before %d", n, beforeRead)
	}
	beforeShared := c.Count(`SELECT count(*) FROM audit_log WHERE entity = 'service_call' AND field = 'operation' AND new_value = 'getCurrentLayout'`)
	shared := botA.Do(http.MethodGet, "/api/v1/me/layout?page="+pageA, nil, coretest.ContextHeader, staffTok)
	if shared.Code != http.StatusOK {
		t.Fatalf("shared layout read: %d %s", shared.Code, shared.Body)
	}
	if n := c.Count(`SELECT count(*) FROM audit_log WHERE entity = 'service_call' AND field = 'operation' AND new_value = 'getCurrentLayout'`); n != beforeShared+1 {
		t.Fatalf("shared layout read audit rows %d, before %d", n, beforeShared)
	}
	if n := c.Count(`SELECT count(*) FROM audit_log WHERE entity = 'module:` + modA + `' AND field = 'layout.read'`); n != beforeRead+1 {
		t.Fatalf("shared read duplicated the dedicated audit: %d", n)
	}
	beforePages := c.Count(`SELECT count(*) FROM audit_log WHERE entity = 'service_call' AND field = 'operation' AND new_value = 'listLayoutPages'`)
	pages := botA.Do(http.MethodGet, "/api/v1/layout-pages", nil, coretest.ContextHeader, staffTok)
	if pages.Code != http.StatusOK {
		t.Fatalf("layout pages: %d %s", pages.Code, pages.Body)
	}
	if n := c.Count(`SELECT count(*) FROM audit_log WHERE entity = 'service_call' AND field = 'operation' AND new_value = 'listLayoutPages'`); n != beforePages+1 {
		t.Fatalf("layout pages audit rows %d, before %d", n, beforePages)
	}
	beforeRole := c.Count(`SELECT count(*) FROM audit_log WHERE entity = 'service_call' AND field = 'operation' AND new_value = 'getRoleLayout'`)
	role := botA.Do(http.MethodGet, "/api/v1/role-layouts/staff?page="+pageA, nil, coretest.ContextHeader, c.ContextFor(coretest.Admin, modA, ""))
	if role.Code != http.StatusOK {
		t.Fatalf("role layout: %d %s", role.Code, role.Body)
	}
	if n := c.Count(`SELECT count(*) FROM audit_log WHERE entity = 'service_call' AND field = 'operation' AND new_value = 'getRoleLayout'`); n != beforeRole+1 {
		t.Fatalf("role layout audit rows %d, before %d", n, beforeRole)
	}
	if n := c.Count(`SELECT count(*) FROM audit_log WHERE entity = 'module:` + modA + `' AND field = 'layout.read'`); n != beforeRead+1 {
		t.Fatalf("shared catalog reads duplicated the dedicated audit: %d", n)
	}
	beforeCreated := c.Count(`SELECT count(*) FROM events WHERE action = 'layout.created' AND summary = 'Saved a layout setup'`)
	saved := botA.Do(http.MethodPost, savePath, map[string]any{"name": "Replay queue", "default": false}, coretest.ContextHeader, staffTok, "Idempotency-Key", "layout-replay-1")
	if saved.Code != http.StatusOK || !strings.Contains(saved.Body, "Replay queue") {
		t.Fatalf("save setup: %d %s", saved.Code, saved.Body)
	}
	savedN := c.Count(`SELECT count(*) FROM events WHERE action = 'layout.created' AND summary = 'Saved a layout setup'`)
	rows := c.Count(`SELECT count(*) FROM home_layouts WHERE name = 'Replay queue'`)
	named := c.Count(`SELECT count(*) FROM events WHERE summary LIKE '%Replay queue%' OR summary LIKE '%My queue%'`)
	if savedN != beforeCreated+1 || rows != 1 || named != 0 {
		t.Fatalf("save published %d events (%d before), stored %d setups, and %d summaries named a setup", savedN, beforeCreated, rows, named)
	}
	replay := botA.Do(http.MethodPost, savePath, map[string]any{"name": "Replay queue", "default": false}, coretest.ContextHeader, staffTok, "Idempotency-Key", "layout-replay-1")
	if replay.Code != saved.Code || replay.Body != saved.Body {
		t.Fatalf("replay: %d %s", replay.Code, replay.Body)
	}
	if n, rows := c.Count(`SELECT count(*) FROM events WHERE action = 'layout.created' AND summary = 'Saved a layout setup'`), c.Count(`SELECT count(*) FROM home_layouts WHERE name = 'Replay queue'`); n != savedN || rows != 1 {
		t.Fatalf("replay published %d events and stored %d setups", n, rows)
	}
	if conflict := botA.Do(http.MethodPost, savePath, map[string]any{"name": "Other queue", "default": false}, coretest.ContextHeader, staffTok, "Idempotency-Key", "layout-replay-1"); conflict.Code != http.StatusConflict {
		t.Fatalf("changed replay: %d %s", conflict.Code, conflict.Body)
	}
	db, err := sql.Open("pgx", c.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.ExecContext(ctx, `SET search_path TO core`); err != nil {
		t.Fatal(err)
	}
	var setupID string
	if err := db.QueryRowContext(ctx, `SELECT id FROM home_layouts WHERE name = 'Replay queue'`).Scan(&setupID); err != nil {
		t.Fatal(err)
	}
	if n := c.Count(`SELECT count(*) FROM audit_log WHERE entity = 'layout' AND entity_id = $1 AND field = 'save' AND reason LIKE $2`, setupID, "%module="+modA+"%"); n != 1 {
		t.Fatalf("create audit rows for the setup %d", n)
	}
	if n := c.Count(`SELECT count(*) FROM events WHERE action = 'layout.created' AND record_id = $1 AND module_id = $2 AND summary = 'Saved a layout setup'`, setupID, modA); n != 1 {
		t.Fatalf("create events for the setup %d", n)
	}
	renamed := botA.Do(http.MethodPost, savePath+"/"+setupID+"/rename", map[string]any{"name": "Renamed privately"}, coretest.ContextHeader, staffTok)
	if renamed.Code != http.StatusOK {
		t.Fatalf("rename: %d %s", renamed.Code, renamed.Body)
	}
	var field, old, next, reason string
	if err := db.QueryRowContext(ctx, `SELECT field, old_value, new_value, reason FROM audit_log WHERE entity = 'layout' AND entity_id = $1 AND field = 'name'`, setupID).Scan(&field, &old, &next, &reason); err != nil {
		t.Fatal(err)
	}
	if field != "name" || old != "Replay queue" || next != "Renamed privately" || !strings.Contains(reason, "module="+modA) {
		t.Fatalf("rename audit %s %q -> %q (%s)", field, old, next, reason)
	}
	if n := c.Count(`SELECT count(*) FROM audit_log WHERE entity = 'layout' AND entity_id = $1 AND field = 'name'`, setupID); n != 1 {
		t.Fatalf("rename audit rows %d", n)
	}
	var summary, moduleID string
	if err := db.QueryRowContext(ctx, `SELECT summary, coalesce(module_id, '') FROM events WHERE action = 'layout.updated' AND record_id = $1`, setupID).Scan(&summary, &moduleID); err != nil {
		t.Fatal(err)
	}
	if summary != "Updated a saved layout" || strings.Contains(summary, "Replay") || strings.Contains(summary, "Renamed") || moduleID != modA {
		t.Fatalf("rename event %q module %q", summary, moduleID)
	}
	if _, err := clientA.PanelOp(ctx, staffTok, "review", "notes", modulekit.PanelHide, ""); err != nil {
		t.Fatal(err)
	}
	overwrote := botA.Do(http.MethodPost, savePath+"/"+setupID+"/overwrite", nil, coretest.ContextHeader, staffTok)
	if overwrote.Code != http.StatusOK {
		t.Fatalf("overwrite: %d %s", overwrote.Code, overwrote.Body)
	}
	if err := db.QueryRowContext(ctx, `SELECT old_value, new_value FROM audit_log WHERE entity = 'layout' AND entity_id = $1 AND field = 'widgets'`, setupID).Scan(&old, &next); err != nil {
		t.Fatal(err)
	}
	if old == next || !strings.Contains(next, "notes") || strings.Contains(old, "Renamed privately") {
		t.Fatalf("overwrite audit %q -> %q", old, next)
	}
	if _, err := clientA.PanelOp(ctx, staffTok, "review", "notes", modulekit.PanelShow, ""); err != nil {
		t.Fatal(err)
	}
	if n := c.Count(`SELECT count(*) FROM events WHERE action = 'layout.updated' AND record_id = $1 AND (summary LIKE '%Replay%' OR summary LIKE '%Renamed%')`, setupID); n != 0 {
		t.Fatalf("event summaries named the setup: %d", n)
	}
	deleted := botA.Do(http.MethodDelete, savePath+"/"+setupID, nil, coretest.ContextHeader, staffTok)
	if deleted.Code != http.StatusOK && deleted.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", deleted.Code, deleted.Body)
	}
	if err := db.QueryRowContext(ctx, `SELECT old_value, new_value, reason FROM audit_log WHERE entity = 'layout' AND entity_id = $1 AND field = 'delete'`, setupID).Scan(&old, &next, &reason); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(old, "notes") || next != "" || !strings.Contains(reason, "module="+modA) {
		t.Fatalf("delete audit %q -> %q (%s)", old, next, reason)
	}
	if err := db.QueryRowContext(ctx, `SELECT summary, coalesce(module_id, '') FROM events WHERE action = 'layout.deleted' AND record_id = $1`, setupID).Scan(&summary, &moduleID); err != nil || summary != "Deleted a saved layout" || strings.Contains(summary, "Renamed") || moduleID != modA {
		t.Fatalf("delete event %q module %q %v", summary, moduleID, err)
	}
	if _, err := clientA.SetRoleLayout(ctx, staffTok, "review", "staff"); modulekit.Code(err) != domain.CodeForbidden {
		t.Fatalf("staff set a role layout: %v", err)
	}
	if _, err := clientA.SetRoleLayout(ctx, c.ContextFor(coretest.Admin, modA, ""), "review", "staff"); err != nil {
		t.Fatalf("admin role layout: %v", err)
	}

	// Disable drops the page from the list; enable brings it back with staff's setup.
	c.Admin.Must(http.StatusOK, "POST", "/api/v1/modules/"+modA+"/disable", nil)
	if body := pagesListed(coretest.Staff); strings.Contains(body, pageA) {
		t.Fatalf("disabled module's page still listed: %s", body)
	}
	if r := c.Staff.Do("GET", "/api/v1/me/layout?page="+pageA, nil); r.Code != http.StatusNotFound {
		t.Fatalf("disabled module's page still readable: %d %s", r.Code, r.Body)
	}
	c.Admin.Must(http.StatusOK, "POST", "/api/v1/modules/"+modA+"/enable", nil)
	if body := pagesListed(coretest.Staff); !strings.Contains(body, pageA) {
		t.Fatalf("enabled module's page not listed: %s", body)
	}
	if body, _ = open(coretest.Staff, ""); drawn(body) != "notes list|help" {
		t.Fatalf("staff's arrangement after enable: %q", drawn(body))
	}

	// An update that adds a panel shows it after the ones the viewer placed.
	if r := c.TryUpdate(modA, build(modA, "1.0.1", "      - id: extra\n        title: Extra\n")); r.Code != http.StatusOK && r.Code != http.StatusAccepted {
		t.Fatalf("update: %d %s", r.Code, r.Body)
	}
	if body, _ = open(coretest.Staff, ""); drawn(body) != "notes list extra|help" {
		t.Fatalf("after update: %q", drawn(body))
	}
	var api *domain.APIError
	if _, err := clientA.Arrangement(ctx, "", "review"); err == nil || errors.As(err, &api) {
		t.Fatalf("a call with no context token reached the core: %v", err)
	}
}
