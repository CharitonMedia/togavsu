package courtcal

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

func TestReviewPageAcceptsAndDeclines(t *testing.T) {
	l := newLab(t)
	file := tid(30)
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
	res := get(t, srv, "/calendar/court-proposals")
	body := readAll(t, res)
	if !strings.Contains(body, "2026-03-03") || !strings.Contains(body, "Accept selected") || !strings.Contains(body, "court-drop") {
		t.Fatalf("queue page: %.400s", body)
	}
	id := proposalID(t, body, "2026-03-03")
	review := get(t, srv, "/calendar/court-proposals/"+id)
	page := readAll(t, review)
	if !strings.Contains(page, "Open the cited version") || !strings.Contains(page, "Open the Markdown copy") || !strings.Contains(page, "Supporting passage") || !strings.Contains(page, "Review later") || !strings.Contains(page, "9:00 AM") {
		t.Fatalf("review popup: %.500s", page)
	}
	postForm(t, srv, "/calendar/court-proposals/"+id, url.Values{"action": {"accept"}, "title": {"Hearing"}, "kind": {KindHearing}, "date": {"2026-03-03"}, "time": {"9:00 AM"}, "csrf": {"tok"}, "seen_updated_at": {hiddenValue(page, "seen_updated_at")}})
	if l.cal.creates != 1 {
		t.Fatalf("accept from the page created %d events", l.cal.creates)
	}
	rows, err := l.svc.Queue(l.ctx, l.attorney, ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var deadline Proposal
	for _, row := range rows {
		if row.Kind == KindDeadline {
			deadline = row
		}
	}
	postForm(t, srv, "/calendar/court-proposals/"+string(deadline.ID), url.Values{"action": {"decline"}, "csrf": {"tok"}, "seen_updated_at": {deadline.Seen()}})
	if len(l.cal.deadlines) != 0 {
		t.Fatal("declining from the page wrote a deadline")
	}
}

func TestProposalListHonorsLimit(t *testing.T) {
	l := newLab(t)
	l.permit(l.attorney, tid(40))
	l.permit(l.attorney, tid(41))
	if _, err := l.svc.Ingest(l.ctx, l.src(tid(40), "The hearing is set for March 3, 2026 at 9:00 AM.")); err != nil {
		t.Fatal(err)
	}
	if _, err := l.svc.Ingest(l.ctx, l.src(tid(41), "The hearing is set for April 2, 2026 at 9:00 AM.")); err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(l.svc, func(*http.Request) (domain.Principal, error) { return l.attorney, nil })
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()
	page := listJSON(t, srv, "/api/v1/calendar/court-proposals?limit=1")
	if len(page.Proposals) != 1 || page.Next == "" {
		t.Fatalf("first page: %+v", page)
	}
	rest := listJSON(t, srv, "/api/v1/calendar/court-proposals?limit=1&cursor="+page.Next)
	if len(rest.Proposals) != 1 || rest.Proposals[0].ID == page.Proposals[0].ID || rest.Next != "" {
		t.Fatalf("second page: %+v", rest)
	}
	res := get(t, srv, "/api/v1/calendar/court-proposals?limit=0")
	defer res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("limit 0: %d", res.StatusCode)
	}
}

type proposalPage struct {
	Proposals []Proposal `json:"proposals"`
	Next      string     `json:"next_cursor"`
}

func listJSON(t *testing.T, srv *httptest.Server, path string) proposalPage {
	t.Helper()
	res := get(t, srv, path)
	defer res.Body.Close()
	var page proposalPage
	if err := json.NewDecoder(res.Body).Decode(&page); err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status %d", res.StatusCode)
	}
	return page
}

func TestMissingActionIsNotAccept(t *testing.T) {
	l := newLab(t)
	file := tid(99)
	l.permit(l.attorney, file)
	rows, err := l.svc.Ingest(l.ctx, l.src(file, "The hearing is set for March 3, 2026 at 9:00 AM."))
	if err != nil || len(rows) != 1 {
		t.Fatal(err, rows)
	}
	h, err := NewHandler(l.svc, func(*http.Request) (domain.Principal, error) { return l.attorney, nil })
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()
	res := postRaw(t, srv, "/calendar/court-proposals/"+string(rows[0].ID), url.Values{"csrf": {"tok"}})
	defer res.Body.Close()
	if res.StatusCode == http.StatusSeeOther || l.cal.creates != 0 {
		t.Fatalf("missing action accepted: %d creates=%d", res.StatusCode, l.cal.creates)
	}
}

func TestJSONEditsUseSnakeCase(t *testing.T) {
	l := newLab(t)
	file := tid(100)
	l.permit(l.attorney, file)
	src := l.src(file, "The privileged hearing is set for March 3, 2026 at 9:00 AM in Courtroom 2.")
	src.AttorneyOnly = true
	rows, err := l.svc.Ingest(l.ctx, src)
	if err != nil || len(rows) != 1 {
		t.Fatal(err, rows)
	}
	h, err := NewHandler(l.svc, func(*http.Request) (domain.Principal, error) { return l.attorney, nil })
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()
	body := `{"confirm_calendar_text":true,"title":"Status conference","matter_id":"` + string(tid(8)) + `","seen_updated_at":"` + rows[0].Seen() + `"}`
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/calendar/court-proposals/"+string(rows[0].ID)+"/accept", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("accept: %d %s", res.StatusCode, b)
	}
	if len(l.cal.events) != 1 || l.cal.events[0].Title != "Status conference" || l.cal.events[0].Location != "Courtroom 2" {
		t.Fatalf("json edits ignored: %+v", l.cal.events)
	}
}

func postRaw(t *testing.T, srv *httptest.Server, path string, form url.Values) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: practice.CSRFCookie, Value: "tok"})
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func get(t *testing.T, srv *httptest.Server, path string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: practice.CSRFCookie, Value: "tok"})
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func postForm(t *testing.T, srv *httptest.Server, path string, form url.Values) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: practice.CSRFCookie, Value: "tok"})
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusSeeOther {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("POST %s: %d %s", path, res.StatusCode, b)
	}
}

func readAll(t *testing.T, res *http.Response) string {
	t.Helper()
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", res.StatusCode, b)
	}
	return string(b)
}

func hiddenValue(page, name string) string {
	mark := `name="` + name + `" value="`
	i := strings.Index(page, mark)
	if i < 0 {
		return ""
	}
	rest := page[i+len(mark):]
	j := strings.Index(rest, `"`)
	if j < 0 {
		return ""
	}
	return rest[:j]
}

func proposalID(t *testing.T, body, date string) string {
	t.Helper()
	i := strings.Index(body, date)
	if i < 0 {
		t.Fatalf("page has no %s", date)
	}
	rest := body[i:]
	const mark = `href="/calendar/court-proposals/`
	j := strings.Index(rest, mark)
	if j < 0 {
		t.Fatal("no review link")
	}
	rest = rest[j+len(mark):]
	k := strings.Index(rest, `"`)
	return rest[:k]
}
