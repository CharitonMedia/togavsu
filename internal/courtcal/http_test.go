package courtcal

import (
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
	if !strings.Contains(page, "Open the original document") || !strings.Contains(page, "Review later") || !strings.Contains(page, "9:00 AM") {
		t.Fatalf("review popup: %.500s", page)
	}
	postForm(t, srv, "/calendar/court-proposals/"+id, url.Values{"action": {"accept"}, "title": {"Hearing"}, "kind": {KindHearing}, "date": {"2026-03-03"}, "time": {"9:00 AM"}, "csrf": {"tok"}})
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
	postForm(t, srv, "/calendar/court-proposals/"+string(deadline.ID), url.Values{"action": {"decline"}, "csrf": {"tok"}})
	if len(l.cal.deadlines) != 0 {
		t.Fatal("declining from the page wrote a deadline")
	}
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
