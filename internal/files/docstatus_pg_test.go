package files

import (
	"context"
	"errors"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestPGFilesTabShowsDocTenderFlags: the Files tab shows each file's Doc Tender label
// and every flag the hook returns for the reader (AC-048, PRD 8.21), keeps a file the
// hook does not show this reader without a label, and fails the page on any other error
// rather than drawing it without the flags.
func TestPGFilesTabShowsDocTenderFlags(t *testing.T) {
	e := newEnv(t)
	flagged := e.create(e.staff, NewFile{Name: "cut-off.pdf", MatterID: e.open}, "%PDF-1.7 trunc")
	clean := e.create(e.staff, NewFile{Name: "motion.txt", MatterID: e.open}, "motion")
	hidden := e.create(e.staff, NewFile{Name: "other.txt", MatterID: e.open}, "other")
	var fail error
	var asked []domain.Principal
	hook := func(_ context.Context, p domain.Principal, id domain.ID) (DocStatus, error) {
		asked = append(asked, p)
		switch {
		case fail != nil:
			return DocStatus{}, fail
		case id == flagged.ID:
			return DocStatus{Label: "Needs attention", Flags: []DocFlag{
				{Kind: "damaged", Label: "Damaged file", Detail: "the PDF <ends> early", Open: true},
				{Kind: "low_confidence", Label: "Low confidence"},
			}}, nil
		case id == clean.ID:
			return DocStatus{Label: "Processed"}, nil
		}
		return DocStatus{}, domain.NotFound("file")
	}
	var sumAsked []domain.ID
	sums := func(_ context.Context, p domain.Principal, ids []domain.ID) (map[domain.ID]string, error) {
		if p.UserID != e.staff.UserID {
			t.Errorf("summaries asked as %v, not the reader", p.UserID)
		}
		sumAsked = append(sumAsked, ids...)
		return map[domain.ID]string{clean.ID: `A motion "to compel" & more.`}, nil
	}
	page := func() (int, string) {
		h, err := NewHandler(e.svc, os.DirFS("../../web/templates/files"), func(*http.Request) (domain.Principal, error) { return e.staff, nil })
		if err != nil {
			t.Fatal(err)
		}
		h.DocStatus = hook
		h.Summaries = sums
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/practice/matters/"+string(e.open)+"/files", nil))
		b, _ := io.ReadAll(rec.Body)
		return rec.Code, string(b)
	}
	code, body := page()
	if code != http.StatusOK {
		t.Fatalf("files tab = %d\n%s", code, body)
	}
	row := func(name string) string {
		i := strings.Index(body, `class="name file-link"`)
		for i >= 0 && !strings.HasPrefix(body[i+strings.Index(body[i:], ">")+1:], name+"</a>") {
			j := strings.Index(body[i+1:], `class="name file-link"`)
			if j < 0 {
				i = -1
				break
			}
			i += j + 1
		}
		if i < 0 {
			t.Fatalf("no row for %s:\n%s", name, body)
		}
		end := strings.Index(body[i:], "</tr>")
		return body[i : i+end]
	}
	r := row("cut-off.pdf")
	// An open item is a Needs attention badge naming what failed; a kept one stays a
	// plain flag. The name links to the file page.
	for _, want := range []string{">Needs attention<", `flag-damaged"`, ">Needs attention: Damaged file<", html.EscapeString("the PDF <ends> early"), `flag-low_confidence">Low confidence<`, "/download", `href="/files/` + string(flagged.ID) + `"`} {
		if !strings.Contains(r, want) {
			t.Fatalf("flagged row lacks %q:\n%s", want, r)
		}
	}
	if strings.Contains(r, "the PDF <ends> early") {
		t.Fatal("a flag's detail is not escaped")
	}
	if r := row("motion.txt"); !strings.Contains(r, ">Processed<") || strings.Contains(r, "flag-") || strings.Contains(r, "Needs attention") {
		t.Fatalf("clean row:\n%s", r)
	}
	// The summary rides on the link, escaped; a file with none carries no data-summary.
	if r := row("motion.txt"); !strings.Contains(r, `data-summary="A motion &#34;to compel&#34; &amp; more."`) {
		t.Fatalf("clean row lacks its summary:\n%s", r)
	}
	if r := row("cut-off.pdf"); strings.Contains(r, "data-summary") {
		t.Fatalf("a file with no summary carries one:\n%s", r)
	}
	if len(sumAsked) != 3 {
		t.Fatalf("summaries asked for %d files, want 3 in one batch", len(sumAsked))
	}
	if r := row("other.txt"); strings.Contains(r, "doc-tender") {
		t.Fatalf("a file the hook hides shows a Doc Tender state:\n%s", r)
	}
	_ = hidden
	if len(asked) != 3 {
		t.Fatalf("hook asked %d times, want once per file", len(asked))
	}
	for _, p := range asked {
		if p.UserID != e.staff.UserID {
			t.Fatalf("hook asked as %v, not the reader", p.UserID)
		}
	}
	fail = errors.New("database gone")
	if code, body := page(); code != http.StatusInternalServerError || strings.Contains(body, "cut-off.pdf") {
		t.Fatalf("a status error drew the page without flags: %d", code)
	}
}

// TestPGFilePageShowsSummaryAndAttention: the file page names what failed, offers the
// Doc Tender button the hook allows, carries the summary on the file's link, opens
// for any staff user on any matter, and answers not found for a bad id.
func TestPGFilePageShowsSummaryAndAttention(t *testing.T) {
	e := newEnv(t)
	f := e.create(e.staff, NewFile{Name: "cut-off.pdf", MatterID: e.open}, "%PDF-1.7 trunc")
	other := e.create(e.attorney, NewFile{Name: "other.txt", MatterID: e.second}, "other")
	who := e.attorney
	viewer := func(_ context.Context, p domain.Principal, id domain.ID) (DocViewer, error) {
		if p.UserID != who.UserID {
			t.Errorf("viewer asked as %v", p.UserID)
		}
		return DocViewer{Label: "Needs attention", Attention: []DocFlag{{Kind: "damaged", Label: "Damaged file", Detail: "a page is missing", Open: true}},
			Action: "rerun", ActionLabel: "Re-run naming and category"}, nil
	}
	get := func(p domain.Principal, path string) (int, string) {
		who = p
		h, err := NewHandler(e.svc, os.DirFS("../../web/templates/files"), func(*http.Request) (domain.Principal, error) { return p, nil })
		if err != nil {
			t.Fatal(err)
		}
		h.DocViewer = viewer
		h.Summaries = func(_ context.Context, _ domain.Principal, ids []domain.ID) (map[domain.ID]string, error) {
			return map[domain.ID]string{f.ID: "A damaged scan of the <answer>."}, nil
		}
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		b, _ := io.ReadAll(rec.Body)
		return rec.Code, string(b)
	}
	code, body := get(e.attorney, "/files/"+string(f.ID)+"?notice=Doc+Tender+will+run+naming+and+category+again+shortly")
	if code != http.StatusOK {
		t.Fatalf("file page %d\n%s", code, body)
	}
	for _, want := range []string{
		`data-file-id="` + string(f.ID) + `"`,
		`data-summary="A damaged scan of the &lt;answer&gt;."`,
		">Needs attention: Damaged file<", "a page is missing",
		`action="/doc-tender/files/` + string(f.ID) + `/run"`, `name="csrf"`, `value="rerun"`, ">Re-run naming and category<",
		"Doc Tender will run naming and category again shortly",
		"/download",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("file page lacks %q:\n%s", want, body)
		}
	}
	// No button when the hook offers none; the attention line stays.
	viewer = func(context.Context, domain.Principal, domain.ID) (DocViewer, error) {
		return DocViewer{Label: "Needs attention", Attention: []DocFlag{{Kind: "damaged", Label: "Damaged file", Open: true}}}, nil
	}
	if _, body := get(e.staff, "/files/"+string(f.ID)); strings.Contains(body, "/run\"") || !strings.Contains(body, ">Needs attention: Damaged file<") {
		t.Fatalf("staff file page:\n%s", body)
	}
	if att, panel := strings.Index(body, ">Needs attention: Damaged file<"), strings.Index(body, `data-panel="file-summary"`); panel >= 0 && (att < 0 || att > panel) {
		t.Fatal("the Needs attention warning is inside the hideable summary panel")
	}
	// Any staff user opens a file page on any matter; a bad id is not found.
	if code, _ := get(e.staff2, "/files/"+string(other.ID)); code != http.StatusOK {
		t.Fatalf("second staff user file page on another matter: %d", code)
	}
	if code, _ := get(e.attorney, "/files/not-an-id"); code != http.StatusNotFound {
		t.Fatalf("bad id: %d", code)
	}
}
