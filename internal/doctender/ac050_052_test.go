package doctender

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
)

// AC-050 P1, P2, F1, F2 (phase 4 parts): the Markdown copy has the original's base
// name with .md, follows the original's access (every firm user reaches it), and is
// what Files search matches.
func TestAC050MarkdownNameAccessAndSearch(t *testing.T) {
	e := newEnv(t)
	e.dir.mu.Lock()
	m := e.dir.matters[e.second]
	m.ClientLast, m.Number = "Example", "2026-0002"
	e.dir.matters[e.second] = m
	e.dir.mu.Unlock()
	body := "MOTION TO WITHDRAW\nDated 2026-10-15.\nThe phrase quietly-unique-marmalade appears only in this body.\n"
	f := e.upload(e.staff, e.second, "Scan 77.txt", "text/plain", []byte(body))
	e.drain()
	got := e.get(e.attorney, f.ID)
	if got.Name != "example-2026-0002-motion-to-withdraw-2026-10-15.txt" {
		t.Fatalf("name %q", got.Name)
	}
	r, md := e.markdown(e.attorney, f.ID)
	if r.Name != "example-2026-0002-motion-to-withdraw-2026-10-15.md" || !strings.Contains(md, "quietly-unique-marmalade") {
		t.Fatalf("markdown %q", r.Name)
	}
	// Any firm user reads the copy and the Doc Tender result, and the search hit is
	// this file, under its pattern name, from the Markdown.
	if _, _, err := e.files.MarkdownCopy(e.ctx, e.attorney2, f.ID); err != nil {
		t.Fatalf("second attorney Markdown copy: %v", err)
	}
	if d, err := e.files.OpenRendition(e.ctx, e.attorney2, f.ID, r.ID, false); err != nil {
		t.Fatalf("second attorney download of the Markdown copy: %v", err)
	} else {
		d.Close()
	}
	if _, err := e.svc.FileResult(e.ctx, e.attorney2, f.ID); err != nil {
		t.Fatalf("second attorney result: %v", err)
	}
	if jobs, _, err := e.svc.Jobs(e.ctx, e.attorney2, JobQuery{}); err != nil || len(jobs) == 0 {
		t.Fatalf("second attorney sees %d jobs (%v)", len(jobs), err)
	}
	for _, who := range []domain.Principal{e.attorney, e.attorney2, e.staff} {
		hits, err := e.files.Search(e.ctx, who, "marmalade", 8)
		if err != nil || len(hits) != 1 || hits[0].ID != f.ID || hits[0].Name != got.Name {
			t.Fatalf("search %+v %v", hits, err)
		}
	}
	if hits, _ := e.files.Search(e.ctx, e.attorney, "Scan 77", 8); len(hits) != 0 {
		t.Fatalf("the arrival name matched as the file's name: %+v", hits)
	}
	// A rename carries the copy's name.
	if _, err := e.files.Rename(e.ctx, e.attorney, f.ID, "renamed.txt"); err != nil {
		t.Fatal(err)
	}
	if r, _ := e.markdown(e.attorney, f.ID); r.Name != "renamed.md" {
		t.Fatalf("copy name after rename %q", r.Name)
	}
}

// AC-051 P1, P2, F1, F2: the pattern edited on the Doc Tender tab names the next file;
// a status token or synonym is refused and the saved pattern stays; a category added
// there is used for the next file and its folder.
func TestAC051PatternAndCategoryFromTheTab(t *testing.T) {
	e := newEnv(t)
	h := e.handler(t)
	p := "<clientlast>-<matter#>-<what-it-is>-<received-date>.<ext>"
	res := e.call(h, e.admin, "PUT", "/api/v1/doc-tender/naming", `{"pattern": "`+p+`"}`)
	if res.Code != http.StatusOK {
		t.Fatalf("save pattern: %d %s", res.Code, res.Body)
	}
	for _, bad := range []string{"<status>-<what-it-is>.<ext>", "<draft>-<what-it-is>.<ext>", "<file-status>-<what-it-is>.<ext>", "<received>-<what-it-is>.<ext>"} {
		res := e.call(h, e.admin, "PUT", "/api/v1/doc-tender/naming", `{"pattern": "`+bad+`"}`)
		if res.Code != http.StatusUnprocessableEntity && res.Code != http.StatusBadRequest {
			t.Fatalf("%s saved: %d %s", bad, res.Code, res.Body)
		}
		// The tab form refuses it too and shows why.
		form := e.form(h, e.admin, "/admin/doc-tender/naming", "pattern="+bad)
		if form.Code != http.StatusUnprocessableEntity || !strings.Contains(form.Body.String(), "The pattern was not saved") {
			t.Fatalf("tab saved %s: %d", bad, form.Code)
		}
	}
	if v, _ := e.reg.Get(e.ctx, "doctender.naming_pattern"); v != p {
		t.Fatalf("stored pattern %q", v)
	}
	if res := e.call(h, e.staff, "PUT", "/api/v1/doc-tender/naming", `{"pattern": "<what-it-is>.<ext>"}`); res.Code != http.StatusForbidden {
		t.Fatalf("staff saved the pattern: %d", res.Code)
	}
	// Add a category on the tab.
	form := e.form(h, e.admin, "/admin/doc-tender/categories", "key=synthetic_widget&description=Synthetic+widget+paperwork&tier=standard&folder_name=Widgets")
	if form.Code != http.StatusSeeOther {
		t.Fatalf("add category: %d %s", form.Code, form.Body)
	}
	e.ai.set(func(f *fakeAI) { f.category["WIDGET"] = map[string]string{"*": "synthetic_widget"} })
	f := e.upload(e.staff, e.open, "w.txt", "text/plain", []byte("WIDGET INVENTORY\nCounted 2026-09-01.\n"))
	e.drain()
	got := e.get(e.attorney, f.ID)
	if got.Name != "example-2026-0001-widget-inventory-2026-11-10.txt" {
		t.Fatalf("name %q", got.Name)
	}
	if got.CategoryID == nil || *got.CategoryID != "synthetic_widget" {
		t.Fatalf("category %v", got.CategoryID)
	}
	if got.FolderID != nil {
		t.Fatalf("moved into folder %v; Doc Tender renames in place", *got.FolderID)
	}
	// Retiring keeps the category on the file.
	cats, _ := e.svc.Categories(e.ctx, e.admin)
	for _, c := range cats {
		if c.Key == "synthetic_widget" {
			off := false
			if _, err := e.svc.UpdateCategory(e.ctx, e.admin, c.ID, CategoryWrite{Active: &off}); err != nil {
				t.Fatal(err)
			}
			key := "renamed_widget"
			if _, err := e.svc.UpdateCategory(e.ctx, e.admin, c.ID, CategoryWrite{Key: &key}); !isCode(err, domain.CodeConflict) {
				t.Fatalf("renamed a category in use: %v", err)
			}
		}
	}
	if got := e.get(e.attorney, f.ID); got.CategoryID == nil || *got.CategoryID != "synthetic_widget" {
		t.Fatal("retiring removed the category from the file")
	}
}

// AC-052 P1, F1, F2: with an OpenAI test key set, the labeling call is logged with
// gpt-6.1-sol; the firm may pick any model for labeling and categorizing, local ones
// included (Patrick, Dec 8 2026).
func TestAC052LabelingModelAndLocalEndpoint(t *testing.T) {
	e := newEnv(t)
	f := e.upload(e.staff, e.open, "motion.txt", "text/plain", []byte(motion))
	e.drain()
	rows, err := e.pool.QueryContext(e.ctx, `SELECT task, provider, model FROM ai_call_log WHERE file_id = $1 AND task IN ('labeling', 'categorizing') ORDER BY created_at`, string(f.ID))
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	for rows.Next() {
		var task, provider, model string
		if err := rows.Scan(&task, &provider, &model); err != nil {
			t.Fatal(err)
		}
		seen = append(seen, task+" "+provider+" "+model)
	}
	rows.Close()
	if len(seen) == 0 || seen[0] != "labeling openai "+domain.LabelingModel {
		t.Fatalf("call log %v", seen)
	}
	for _, task := range []string{TaskLabeling, TaskCategorizing} {
		if !strings.Contains(strings.Join(ChoicesForTask(task), ","), ProviderLocal) {
			t.Fatalf("%s does not offer a local endpoint", task)
		}
	}
	h := e.handler(t)
	res := e.call(h, e.admin, "GET", "/api/v1/doc-tender/model-choices", "")
	var choices map[string][]string
	_ = json.Unmarshal(res.Body.Bytes(), &choices)
	for _, task := range []string{TaskLabeling, TaskCategorizing, TaskOCR} {
		if !strings.Contains(strings.Join(choices[task], ","), "local") {
			t.Fatalf("choices %v", choices)
		}
	}
	page := e.call(h, e.admin, "GET", "/admin/doc-tender", "")
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "openai, anthropic, compatible, local") || strings.Contains(page.Body.String(), "never a local endpoint") {
		t.Fatalf("tab: %d", page.Code)
	}
	// An override pointing labeling at a local endpoint is honored.
	e.set("ai.local_base_url", e.ai.srv.URL)
	e.set("ai.task_overrides", `{"labeling": {"provider": "local", "model": "llama-local"}}`)
	if rt, err := e.router.Route(e.ctx, TaskLabeling, false); err != nil || rt != (Route{ProviderLocal, "llama-local"}) {
		t.Fatalf("local labeling route: %v %v", rt, err)
	}
	// A local endpoint alone is enough to start Doc Tender, and labeling and
	// categorizing then run on its strong model.
	e.set("ai.task_overrides", `{}`)
	e.set("ai.openai_api_key", "")
	// A stale local address does not start Doc Tender while a cloud provider
	// with no key is still the primary one: jobs keep waiting for setup.
	if ok, err := e.router.Ready(e.ctx); err != nil || ok {
		t.Fatalf("ready with a local address but a keyless cloud primary: %v %v", ok, err)
	}
	e.set("ai.primary_provider", "local")
	if ok, err := e.router.Ready(e.ctx); err != nil || !ok {
		t.Fatalf("ready with only a local endpoint: %v %v", ok, err)
	}
	for _, task := range []string{TaskLabeling, TaskCategorizing} {
		if rt, err := e.router.Route(e.ctx, task, false); err != nil || rt.Provider != ProviderLocal {
			t.Fatalf("%s route with only a local endpoint: %v %v", task, rt, err)
		}
	}
	e.set("ai.local_base_url", "")
	if ok, _ := e.router.Ready(e.ctx); ok {
		t.Fatal("ready with no key and no local endpoint")
	}
	// Without an OpenAI key, labeling uses the primary provider's strong model.
	e.set("ai.task_overrides", `{}`)
	e.set("ai.openai_api_key", "")
	e.set("ai.anthropic_api_key", "test-anthropic-key")
	e.set("ai.primary_provider", "anthropic")
	if rt, err := e.router.Route(e.ctx, TaskLabeling, false); err != nil || rt != (Route{ProviderAnthropic, "gpt-test-strong"}) {
		t.Fatalf("route without an OpenAI key: %v %v", rt, err)
	}
}

// Before AI is set up, files are stored and listed and jobs hold; they start on their
// own once a key is set.
func TestHeldUntilAIIsSetUp(t *testing.T) {
	e := newEnv(t)
	e.set("ai.openai_api_key", "")
	f := e.upload(e.staff, e.open, "motion.txt", "text/plain", []byte(motion))
	e.drain()
	if j := e.jobFor(f.ID); j.Status != StatusHeldAISetup {
		t.Fatalf("job %s", j.Status)
	}
	if e.ai.callCount("") != 0 {
		t.Fatal("called a provider with no key")
	}
	e.set("ai.openai_api_key", "test-openai-key")
	e.drain()
	if j := e.jobFor(f.ID); j.Status != StatusPublished {
		t.Fatalf("job %s %s", j.Status, j.LastError)
	}
}

// While a provider is down no attempts are spent; after an hour it is a review item,
// and when it is back the job finishes and the item clears.
func TestProviderDownSpendsNoAttempts(t *testing.T) {
	e := newEnv(t)
	e.ai.set(func(f *fakeAI) { f.down = true })
	f := e.upload(e.staff, e.open, "motion.txt", "text/plain", []byte(motion))
	e.drain()
	j := e.jobFor(f.ID)
	if j.Status != StatusHeldProvider {
		t.Fatalf("job %s", j.Status)
	}
	for k := 0; k < 5; k++ {
		e.clock.advance(15 * minuteUnit)
		e.drain()
	}
	for _, u := range e.unitsFor(j.ID) {
		// Reading a text file calls no model; labeling and categorizing wait.
		if u.Name != "text" && u.Attempts != 0 {
			t.Fatalf("%s spent %d attempts while the provider was down", u.Name, u.Attempts)
		}
	}
	ex := e.openExceptions(f.ID)
	if len(ex) != 1 || ex[0].Kind != "provider_down" {
		t.Fatalf("exceptions %+v", ex)
	}
	e.ai.set(func(f *fakeAI) { f.down = false })
	e.clock.advance(15 * minuteUnit)
	e.drain()
	if j := e.jobFor(f.ID); j.Status != StatusPublished {
		t.Fatalf("job %s %s", j.Status, j.LastError)
	}
	if ex := e.openExceptions(f.ID); len(ex) != 0 {
		t.Fatalf("provider_down still open: %+v", ex)
	}
}

// A file whose content points to another matter keeps its matter and goes to review
// with the best match; one that arrives with no matter is not named until a person
// assigns the matter.
func TestMatterMatching(t *testing.T) {
	e := newEnv(t)
	other := e.upload(e.staff, e.open, "wrong matter.txt", "text/plain", []byte("NOTICE OF HEARING\nCase 24JE-DR01234 on 2026-12-01 for Morgan Testperson.\n"))
	loose, err := e.files.Create(e.ctx, e.staff, files.NewFile{Name: "loose.txt", MediaType: "text/plain", Source: "upload", ContactID: ""},
		strings.NewReader("LETTER ABOUT CASE 23AR-CV00825\nFrom Jordan Example.\n"), int64(len("LETTER ABOUT CASE 23AR-CV00825\nFrom Jordan Example.\n")))
	if err != nil {
		t.Skipf("files refuses a file with no matter or contact: %v", err)
	}
	e.drain()
	got := e.get(e.attorney, other.ID)
	if got.MatterID == nil || *got.MatterID != e.open {
		t.Fatal("Doc Tender moved a file between matters")
	}
	ex := e.openExceptions(other.ID)
	if len(ex) != 1 || ex[0].Kind != "unmatched_matter" || ex[0].BestAnswer["matter_id"] != string(e.other) {
		t.Fatalf("exceptions %+v", ex)
	}
	lex := e.openExceptions(loose.ID)
	if len(lex) != 1 || lex[0].BestAnswer["matter_id"] != string(e.open) {
		t.Fatalf("loose exceptions %+v", lex)
	}
	if g := e.get(e.attorney, loose.ID); g.Name != "loose.txt" {
		t.Fatalf("named before a matter was assigned: %q", g.Name)
	}
	// Assign matter: the matter is locked and the file is named and filed.
	m := e.open
	if _, err := e.svc.ResolveException(e.ctx, e.attorney, lex[0].ID, Resolve{Action: "assign_matter", MatterID: &m}); err != nil {
		t.Fatal(err)
	}
	e.drain()
	g := e.get(e.attorney, loose.ID)
	if g.MatterID == nil || *g.MatterID != e.open || !strings.HasPrefix(g.Name, "example-2026-0001-letter-about-case") {
		t.Fatalf("after assign: %q %v locked %v", g.Name, g.MatterID, g.LockedFields)
	}
}

// The review queue's actions: Accept applies and locks the best answer; Keep leaves the
// file as is with its flag; Retry requeues failed units only. Staff take these
// actions as an attorney does.
func TestReviewActions(t *testing.T) {
	e := newEnv(t)
	e.ai.set(func(f *fakeAI) { f.category["UNCLEAR"] = map[string]string{"*": "nonsense"} })
	a := e.upload(e.staff, e.open, "a.txt", "text/plain", []byte("UNCLEAR ONE\n"))
	b := e.upload(e.staff, e.open, "b.pdf", "application/pdf", damagedPDF())
	e.drain()
	for _, wait := range []time.Duration{minuteUnit, 10 * minuteUnit, hourUnit} {
		e.clock.advance(wait + secondUnit)
		e.drain()
	}
	ea, eb := e.openExceptions(a.ID)[0], e.openExceptions(b.ID)[0]
	if ea.Kind != "category_failed" {
		t.Fatalf("item %+v", ea)
	}
	var court domain.ID
	if err := e.pool.QueryRowContext(e.ctx, `SELECT id FROM doc_categories WHERE name = 'court_filing'`).Scan(&court); err != nil {
		t.Fatal(err)
	}
	// Staff review like an attorney; an accountant may not.
	if _, err := e.svc.ResolveException(e.ctx, e.accountant, ea.ID, Resolve{Action: "correct", CategoryID: &court}); !isCode(err, domain.CodeForbidden) {
		t.Fatalf("accountant resolved: %v", err)
	}
	if _, err := e.svc.ResolveException(e.ctx, e.staff, ea.ID, Resolve{Action: "correct", CategoryID: &court}); err != nil {
		t.Fatalf("staff could not resolve: %v", err)
	}
	got := e.get(e.attorney, a.ID)
	if got.CategoryID == nil || *got.CategoryID != "court_filing" || !contains(got.LockedFields, "category") {
		t.Fatalf("correct: %v locked %v", got.CategoryID, got.LockedFields)
	}
	if _, err := e.svc.ResolveException(e.ctx, e.attorney, eb.ID, Resolve{Action: "keep", Note: "client will resend"}); err != nil {
		t.Fatal(err)
	}
	st, _ := e.svc.Status(e.ctx, e.attorney, b.ID)
	if len(st.Flags) != 1 || st.Flags[0].Kind != "damaged" {
		t.Fatalf("kept file lost its flag: %+v", st)
	}
	if _, err := e.svc.ResolveException(e.ctx, e.attorney, eb.ID, Resolve{Action: "keep"}); !isCode(err, domain.CodeConflict) {
		t.Fatalf("resolved twice: %v", err)
	}
}

// The HTTP API and pages apply the same access as the service.
func TestHTTPRoutesAndPages(t *testing.T) {
	e := newEnv(t)
	h := e.handler(t)
	damaged := e.upload(e.staff, e.second, "w.pdf", "application/pdf", damagedPDF())
	e.drain()
	res := e.call(h, e.attorney, "GET", "/api/v1/doc-tender/exceptions?status=open", "")
	var page struct {
		Data []Exception    `json:"data"`
		Page map[string]any `json:"page"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil || res.Code != http.StatusOK || len(page.Data) != 1 {
		t.Fatalf("attorney queue %d %s", res.Code, res.Body)
	}
	// Every attorney sees the same queue, whatever the matter.
	if res := e.call(h, e.attorney2, "GET", "/api/v1/doc-tender/exceptions?status=open", ""); !strings.Contains(res.Body.String(), string(page.Data[0].ID)) {
		t.Fatalf("second attorney queue %s", res.Body)
	}
	if res := e.call(h, e.attorney2, "GET", "/api/v1/doc-tender/exceptions/"+string(page.Data[0].ID), ""); res.Code != http.StatusOK {
		t.Fatalf("second attorney read the item: %d", res.Code)
	}
	if res := e.call(h, e.attorney2, "GET", "/doc-tender/review/"+string(page.Data[0].ID), ""); res.Code != http.StatusOK {
		t.Fatalf("second attorney opened the item page: %d", res.Code)
	}
	if res := e.call(h, e.staff, "GET", "/api/v1/doc-tender/exceptions?status=open", ""); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), string(page.Data[0].ID)) {
		t.Fatalf("staff queue: %d %s", res.Code, res.Body)
	}
	if res := e.call(h, e.staff, "GET", "/doc-tender/review/"+string(page.Data[0].ID), ""); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "Keep as is") {
		t.Fatalf("staff item page: %d", res.Code)
	}
	if res := e.call(h, e.accountant, "GET", "/api/v1/doc-tender/exceptions", ""); res.Code != http.StatusForbidden {
		t.Fatalf("accountant queue: %d", res.Code)
	}
	jobs := e.call(h, e.staff, "GET", "/api/v1/doc-tender/jobs?status=exception", "")
	if jobs.Code != http.StatusOK || !strings.Contains(jobs.Body.String(), `"status":"exception"`) {
		t.Fatalf("jobs %d %s", jobs.Code, jobs.Body)
	}
	if res := e.call(h, e.attorney, "GET", "/doc-tender/review", ""); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "Damaged file") || !strings.Contains(res.Body.String(), `aria-label="1 open review items"`) {
		t.Fatalf("review page %d", res.Code)
	}
	if res := e.call(h, e.attorney, "GET", "/doc-tender/review/"+string(page.Data[0].ID), ""); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "Keep as is") {
		t.Fatalf("item page %d", res.Code)
	}
	if res := e.form(h, e.attorney, "/doc-tender/review/"+string(page.Data[0].ID), "action=keep"); res.Code != http.StatusSeeOther {
		t.Fatalf("resolve form %d %s", res.Code, res.Body)
	}
	if res := e.call(h, e.attorney, "POST", "/api/v1/doc-tender/exceptions/"+string(page.Data[0].ID)+"/resolve", `{"action":"bogus"}`); res.Code != http.StatusConflict && res.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad action %d", res.Code)
	}
	for _, who := range []domain.Principal{e.staff, e.attorney2} {
		if res := e.call(h, who, "GET", "/api/v1/files/"+string(damaged.ID)+"/doc-tender-status", ""); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "damaged") {
			t.Fatalf("status %d %s", res.Code, res.Body)
		}
	}
	cats := e.call(h, e.staff, "GET", "/api/v1/doc-tender/categories", "")
	if cats.Code != http.StatusOK || !strings.Contains(cats.Body.String(), `"key":"court_filing"`) {
		t.Fatalf("categories %d", cats.Code)
	}
	if res := e.call(h, e.staff, "POST", "/api/v1/doc-tender/categories", `{"key":"x","description":"x","tier":"standard","folder_name":"X"}`); res.Code != http.StatusForbidden {
		t.Fatalf("staff added a category: %d", res.Code)
	}
	spend := e.call(h, e.admin, "GET", "/api/v1/reports/doc-tender-spend?format=csv", "")
	if spend.Code != http.StatusOK || !strings.HasPrefix(spend.Body.String(), "day,matter_id,file_type") {
		t.Fatalf("spend %d %s", spend.Code, spend.Body)
	}
	if res := e.call(h, e.attorney, "GET", "/doc-tender/guide", ""); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "How names are made") {
		t.Fatalf("guide %d", res.Code)
	}
}

func (e *env) handler(t *testing.T) *Handler {
	t.Helper()
	h, err := NewHandler(e.svc, e.reg, os.DirFS("../../web/templates/doctender"), func(r *http.Request) (domain.Principal, error) {
		switch r.Header.Get("X-Test-User") {
		case string(e.admin.UserID):
			return e.admin, nil
		case string(e.attorney.UserID):
			return e.attorney, nil
		case string(e.staff.UserID):
			return e.staff, nil
		case string(e.attorney2.UserID):
			return e.attorney2, nil
		case string(e.accountant.UserID):
			return e.accountant, nil
		}
		return domain.Principal{}, domain.Unauthenticated("no session")
	})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func (e *env) call(h *Handler, p domain.Principal, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Test-User", string(p.UserID))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)
	return rec
}

func (e *env) form(h *Handler, p domain.Principal, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.Header.Set("X-Test-User", string(p.UserID))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)
	return rec
}

// AC-052 P2 and F3: a local model picked as the primary provider starts Doc Tender with
// no cloud key, and labeling and categorizing run on it. A local address left behind
// while a keyless cloud provider is still primary starts nothing.
func TestLocalModelAloneStartsDocTender(t *testing.T) {
	e := newEnvWithLaya(t, false)
	e.set("ai.openai_api_key", "")
	e.set("ai.local_base_url", e.ai.srv.URL)
	// The fake endpoint checks a bearer key; a real local model may need none.
	e.set("ai.local_api_key", "test-openai-key")
	f := e.upload(e.staff, e.open, "motion.txt", "text/plain", []byte(motion))
	e.drain()
	if j := e.jobFor(f.ID); j.Status != StatusHeldAISetup {
		t.Fatalf("job with a keyless cloud primary: %s", j.Status)
	}
	if e.ai.callCount("") != 0 {
		t.Fatal("called a model with a keyless cloud primary")
	}
	e.set("ai.primary_provider", "local")
	e.drain()
	if j := e.jobFor(f.ID); j.Status != StatusPublished {
		t.Fatalf("job on a local primary: %s %s", j.Status, j.LastError)
	}
	for _, task := range []string{TaskLabeling, TaskCategorizing} {
		if n := e.aiCalls(`task = ? AND provider <> 'local'`, task); n != 0 {
			t.Fatalf("%d %s calls left the local model", n, task)
		}
	}
	if e.aiCalls(`task = ? AND provider = 'local'`, TaskLabeling) == 0 {
		t.Fatal("no labeling call on the local model")
	}
}

func TestCategoryActiveFilter(t *testing.T) {
	e := newEnv(t)
	h := e.handler(t)
	cats, err := e.svc.Categories(e.ctx, e.admin)
	if err != nil || len(cats) < 2 {
		t.Fatalf("categories: %d %v", len(cats), err)
	}
	off := false
	if _, err := e.svc.UpdateCategory(e.ctx, e.admin, cats[0].ID, CategoryWrite{Active: &off}); err != nil {
		t.Fatal(err)
	}
	cats, err = e.svc.Categories(e.ctx, e.admin)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"", "?active=true", "?active=false"} {
		r := e.call(h, e.staff, "GET", "/api/v1/doc-tender/categories"+q, "")
		var page struct{ Data []Category }
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &page) != nil {
			t.Fatalf("%s %s", q, r.Body)
		}
		want := 0
		for _, c := range cats {
			if q == "" || c.Active == (q == "?active=true") {
				want++
			}
		}
		if len(page.Data) != want || want == 0 {
			t.Fatalf("%s got %d want %d", q, len(page.Data), want)
		}
		for _, c := range page.Data {
			if q != "" && c.Active != (q == "?active=true") {
				t.Fatalf("%s returned %s", q, c.Key)
			}
		}
	}
}
