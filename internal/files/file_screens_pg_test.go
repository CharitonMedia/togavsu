package files

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// screens is the file pages and the files API served as one person, with the hooks the
// core sets: two categories, a matter picker and the firm's people.
func (e *env) screens(who domain.Principal) *httptest.Server {
	e.t.Helper()
	h, err := NewHandler(e.svc, os.DirFS("../../web/templates/files"), func(*http.Request) (domain.Principal, error) { return who, nil })
	if err != nil {
		e.t.Fatal(err)
	}
	h.Categories = func(context.Context, domain.Principal) ([]CategoryOption, error) {
		return []CategoryOption{{Key: "correspondence", Description: "Letters and email"}, {Key: "discovery"}}, nil
	}
	h.Matters = func(context.Context, domain.Principal) (practice.MatterLists, error) {
		list := practice.MatterList{Choices: []practice.MatterChoice{{ID: e.open, Label: "Open matter"}, {ID: e.second, Label: "Second matter"}}}
		return practice.MatterLists{Readable: list, Pickable: list}, nil
	}
	h.People = func(context.Context) ([]domain.User, error) {
		return []domain.User{{ID: e.staff.UserID, Name: "Sam Staffer"}, {ID: e.attorney.UserID, Name: "Jordan Testwell"}}, nil
	}
	srv := httptest.NewServer(h.Routes())
	e.t.Cleanup(srv.Close)
	return srv
}

// pageForm finds the form with the id on a page and returns its method and address,
// as files.js reads them from data-api.
func pageForm(t *testing.T, page, id string) (method, path string) {
	t.Helper()
	m := regexp.MustCompile(`<form[^>]*id="` + regexp.QuoteMeta(id) + `"[^>]*data-api="([A-Z]+) ([^"]+)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("the page has no %s form:\n%s", id, page)
	}
	return m[1], html.UnescapeString(m[2])
}

func (e *env) history(p domain.Principal, id domain.ID, field string) []HistoryEntry {
	e.t.Helper()
	rows, err := e.svc.History(context.Background(), p, id)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []HistoryEntry
	for _, r := range rows {
		if r.Field == field {
			out = append(out, r)
		}
	}
	return out
}

// Each action on the file page's Actions panel changes the file and writes history, and
// the Versions and History panels show what happened.
func TestPGFilePageActions(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := e.create(e.staff, NewFile{Name: "draft-letter.pdf", MatterID: e.open, SharedWithClient: true}, "first")
	folder, err := e.svc.CreateFolder(ctx, e.staff, e.open, "Letters out", 0)
	if err != nil {
		t.Fatal(err)
	}
	srv := e.screens(e.staff)
	path := "/files/" + string(f.ID)
	code, page := e.call(srv, "GET", path, "")
	if code != http.StatusOK {
		t.Fatalf("file page = %d %s", code, page)
	}
	for _, want := range []string{`id="file-actions"`, `id="file-versions"`, `id="file-history"`, `<option value="">No folder</option>`,
		`<option value="` + string(folder.ID) + `">Letters out</option>`, `<option value="executed">executed</option>`, `<option value="received">received</option>`,
		`<option value="discovery">discovery</option>`, `name="matter_id"`, "It leaves its folder, and it stops being shared with the client.", `class="act-error" role="alert" hidden`} {
		if !strings.Contains(page, want) {
			t.Fatalf("file page lacks %q:\n%s", want, page)
		}
	}
	if strings.Contains(page, "window.alert") || strings.Contains(page, "<script>") {
		t.Fatal("the file page carries inline script")
	}

	// What files.js sends for each form: the form's method and address, and its named fields.
	send := func(form, body string, want int) {
		t.Helper()
		method, to := pageForm(t, page, form)
		if got, out := e.call(srv, method, to, body); got != want {
			t.Fatalf("%s: %s %s %s = %d %s, want %d", form, method, to, body, got, out, want)
		}
	}
	get := func() FileView {
		t.Helper()
		v, err := e.svc.Get(ctx, e.staff, f.ID)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}

	send("file-rename", `{"name":"Letter to opposing counsel"}`, http.StatusOK)
	if v := get(); v.Name != "Letter to opposing counsel.pdf" || len(e.history(e.staff, f.ID, "name")) != 2 {
		t.Fatalf("rename: %q, history %v", v.Name, e.history(e.staff, f.ID, "name"))
	}
	send("file-rename", `{"name":"bad/name"}`, http.StatusBadRequest)

	send("file-folder", `{"folder_id":"`+string(folder.ID)+`"}`, http.StatusOK)
	if v := get(); v.FolderID == nil || *v.FolderID != folder.ID || len(e.history(e.staff, f.ID, "folder")) != 1 {
		t.Fatalf("move to folder: %v", v.FolderID)
	}
	send("file-folder", `{"folder_id":null}`, http.StatusOK)
	if v := get(); v.FolderID != nil || len(e.history(e.staff, f.ID, "folder")) != 2 {
		t.Fatalf("move out of the folder: %v", v.FolderID)
	}
	send("file-folder", `{"folder_id":"`+string(folder.ID)+`"}`, http.StatusOK)

	send("file-status", `{"status":"executed"}`, http.StatusOK)
	if v := get(); v.Status == nil || *v.Status != "executed" || len(e.history(e.staff, f.ID, "status")) != 1 {
		t.Fatalf("status: %v", v.Status)
	}
	send("file-status", `{"status":"lost"}`, http.StatusBadRequest)

	send("file-category", `{"category_id":"discovery"}`, http.StatusOK)
	if v := get(); v.CategoryID == nil || *v.CategoryID != "discovery" || len(e.history(e.staff, f.ID, "category")) == 0 {
		t.Fatalf("category: %v", v.CategoryID)
	}
	if v := get(); !strings.Contains(strings.Join(v.LockedFields, " "), "category") {
		t.Fatalf("a person's category is not locked against Doc Tender: %v", v.LockedFields)
	}
	send("file-category", `{"category_id":"no_such_category"}`, http.StatusBadRequest)

	// History so far, newest first, with the person's name and the folder's name.
	_, page2 := e.call(srv, "GET", path, "")
	hist := page2[strings.Index(page2, `id="file-history"`):]
	last, first := strings.Index(hist, "<td>Category</td>"), strings.Index(hist, "<td>Name</td><td>draft-letter.pdf</td>")
	if last < 0 || first < 0 || last > first || !strings.Contains(hist, "<td>Sam Staffer</td>") || !strings.Contains(hist, "<td>Folder</td><td></td><td>Letters out</td>") ||
		!strings.Contains(hist, "<td>Status</td><td></td><td>executed</td>") {
		t.Fatalf("history panel:\n%s", hist)
	}

	// Moving to another matter clears the folder and turns sharing off.
	send("file-matter", `{"matter_id":"`+string(e.second)+`"}`, http.StatusOK)
	v, err := e.svc.Get(ctx, e.attorney, f.ID)
	if err != nil {
		t.Fatal(err)
	}
	if v.MatterID == nil || *v.MatterID != e.second || v.FolderID != nil || v.SharedWithClient || len(e.history(e.attorney, f.ID, "matter_id")) != 1 {
		t.Fatalf("move to another matter: matter %v folder %v shared %v", v.MatterID, v.FolderID, v.SharedWithClient)
	}
}

// A file kept as a record shows Rename, Folder, Status and Category. It shows no Move
// to another matter once it is on a matter and no Restore, and a direct call is refused.
func TestPGFilePageRecordFile(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	rec := e.create(e.attorney, NewFile{Name: "signed-order.pdf", MatterID: e.open, Record: true}, "the order")
	plain := e.create(e.attorney, NewFile{Name: "notes.txt", MatterID: e.open}, "one")
	if _, err := e.svc.SaveVersion(ctx, e.attorney, plain.ID, strings.NewReader("two"), 3, SaveOptions{How: "upload"}); err != nil {
		t.Fatal(err)
	}
	srv := e.screens(e.attorney)
	_, page := e.call(srv, "GET", "/files/"+string(rec.ID), "")
	for _, want := range []string{`id="file-rename"`, `id="file-folder"`, `id="file-status"`, `id="file-category"`} {
		if !strings.Contains(page, want) {
			t.Fatalf("record file page lacks %s:\n%s", want, page)
		}
	}
	for _, not := range []string{`id="file-matter"`, "/restore"} {
		if strings.Contains(page, not) {
			t.Fatalf("record file page offers %s:\n%s", not, page)
		}
	}
	if code, body := e.call(srv, "PATCH", "/api/v1/files/"+string(rec.ID), `{"matter_id":"`+string(e.second)+`"}`); code != http.StatusConflict || !strings.Contains(body, RecordRefusal) {
		t.Fatalf("moving a record file = %d %s", code, body)
	}
	if code, body := e.call(srv, "POST", "/api/v1/files/"+string(rec.ID)+"/versions/"+string(*rec.CurrentVersionID)+"/restore", ""); code != http.StatusConflict || !strings.Contains(body, RecordRefusal) {
		t.Fatalf("restoring a record file's version = %d %s", code, body)
	}
	// A plain file with two versions offers Restore on the older one only, and Move.
	_, page = e.call(srv, "GET", "/files/"+string(plain.ID), "")
	if n := strings.Count(page, `/restore" data-ask="Restore version 1?`); n != 1 || strings.Count(page, "/restore\"") != 1 || !strings.Contains(page, `id="file-matter"`) {
		t.Fatalf("plain file page: %d restore controls:\n%s", n, page)
	}
}

// Restoring version 1 of 3 from the Versions panel makes version 4 with version 1's
// contents, and deletes nothing.
func TestPGFilePageRestoreVersion(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := e.create(e.staff, NewFile{Name: "terms.txt", MatterID: e.open}, "first terms")
	for _, body := range []string{"second terms", "third terms"} {
		if _, err := e.svc.SaveVersion(ctx, e.staff, f.ID, strings.NewReader(body), int64(len(body)), SaveOptions{How: "upload", Note: body}); err != nil {
			t.Fatal(err)
		}
	}
	srv := e.screens(e.staff)
	_, page := e.call(srv, "GET", "/files/"+string(f.ID), "")
	panel := page[strings.Index(page, `id="file-versions"`):]
	m := regexp.MustCompile(`data-api="POST (/api/v1/files/[^"]+/restore)" data-ask="Restore version 1\? Its contents become a new version\. Nothing is deleted\."`).FindStringSubmatch(panel)
	if m == nil || strings.Count(panel, `/restore"`) != 2 || !strings.Contains(panel, `3 <span class="tag">current</span>`) || !strings.Contains(panel, "<td>Sam Staffer</td>") || !strings.Contains(panel, "<td>second terms</td>") {
		t.Fatalf("versions panel:\n%s", panel)
	}
	if strings.Index(panel, "<td>3 ") > strings.Index(panel, "<td>1</td>") {
		t.Fatalf("versions are not newest first:\n%s", panel)
	}
	if code, body := e.call(srv, "POST", m[1], ""); code != http.StatusCreated {
		t.Fatalf("restore = %d %s", code, body)
	}
	vs, err := e.svc.Versions(ctx, e.staff, f.ID)
	if err != nil || len(vs) != 4 || vs[3].Number != 4 || vs[3].Note != "restored from version 1" || vs[3].SHA256 != vs[0].SHA256 || vs[0].Number != 1 {
		t.Fatalf("versions after restore: %+v %v", vs, err)
	}
	cur, err := e.svc.Get(ctx, e.staff, f.ID)
	if err != nil || cur.CurrentVersionID == nil || *cur.CurrentVersionID != vs[3].ID {
		t.Fatalf("current version after restore: %v %v", cur.CurrentVersionID, err)
	}
	d, err := e.svc.OpenVersion(ctx, e.staff, f.ID, vs[3].ID, false)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Body.Close()
	if got, _ := io.ReadAll(d.Body); string(got) != "first terms" {
		t.Fatalf("version 4 holds %q", got)
	}
}

// A matter with more files than one page: Next page reaches every file, and no file
// appears twice. The link keeps the folder, search and trash choices.
func TestPGMatterFilesNextPage(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.set("api.page_size", "3")
	folder, err := e.svc.CreateFolder(ctx, e.staff, e.open, "Exhibits", 0)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for i := 0; i < 8; i++ {
		name := fmt.Sprintf("exhibit-%02d.pdf", i)
		f := e.create(e.staff, NewFile{Name: name, MatterID: e.open}, name)
		if _, err := e.svc.MoveToFolder(ctx, e.staff, f.ID, folder.ID); err != nil {
			t.Fatal(err)
		}
		want[name] = true
	}
	e.create(e.staff, NewFile{Name: "memo.pdf", MatterID: e.open}, "outside the folder")
	srv := e.screens(e.staff)
	base := "/practice/matters/" + string(e.open) + "/files"
	walk := func(start string) (map[string]int, int) {
		t.Helper()
		seen, pages := map[string]int{}, 0
		for next, more := start, true; more; pages++ {
			if pages > 10 {
				t.Fatal("Next page never ends")
			}
			code, page := e.call(srv, "GET", base+next, "")
			if code != http.StatusOK {
				t.Fatalf("%s = %d", next, code)
			}
			more = false
			for _, m := range regexp.MustCompile(`data-file-id="[^"]+"[^>]*>([^<]+)</a>`).FindAllStringSubmatch(page, -1) {
				seen[m[1]]++
			}
			if m := regexp.MustCompile(`<a id="files-next" href="([^"]+)" rel="next">Next page</a>`).FindStringSubmatch(page); m != nil {
				next, more = html.UnescapeString(m[1]), true
				if !strings.Contains(next, "cursor=") || strings.Contains(start, "folder_id=") != strings.Contains(next, "folder_id=") || strings.Contains(start, "q=") != strings.Contains(next, "q=") {
					t.Fatalf("next page link %q from %q", next, start)
				}
			}
		}
		return seen, pages
	}
	seen, pages := walk("?folder_id=" + string(folder.ID) + "&q=exhibit")
	if pages != 3 || len(seen) != len(want) {
		t.Fatalf("folder walk: %d pages, %v", pages, seen)
	}
	for name := range want {
		if seen[name] != 1 {
			t.Fatalf("%s appears %d times: %v", name, seen[name], seen)
		}
	}
	all, pages := walk("")
	if pages != 3 || len(all) != 9 || all["memo.pdf"] != 1 {
		t.Fatalf("all files walk: %d pages, %v", pages, all)
	}
	for name, n := range all {
		if n != 1 {
			t.Fatalf("%s appears %d times", name, n)
		}
	}
	if code, _ := e.call(srv, "GET", base+"?cursor=not-an-id", ""); code != http.StatusNotFound {
		t.Fatalf("a bad cursor = %d", code)
	}
}

// Folders on the matter's file page: New folder, and Rename and Delete on the open one.
// Deleting a folder that still holds files gives the service's message.
func TestPGMatterFilesFolders(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	srv := e.screens(e.staff)
	base := "/practice/matters/" + string(e.open) + "/files"
	_, page := e.call(srv, "GET", base, "")
	method, to := pageForm(t, page, "folder-new")
	if strings.Contains(page, `id="folder-rename"`) || strings.Contains(page, `id="folder-delete"`) {
		t.Fatal("no folder is open, yet the page offers Rename or Delete")
	}
	code, body := e.call(srv, method, to, `{"matter_id":"`+string(e.open)+`","name":"Site photos"}`)
	var made FolderView
	if err := json.Unmarshal([]byte(body), &made); code != http.StatusCreated || err != nil || made.Name != "Site photos" {
		t.Fatalf("new folder = %d %s", code, body)
	}
	f := e.create(e.staff, NewFile{Name: "requests.pdf", MatterID: e.open}, "x")
	if _, err := e.svc.MoveToFolder(ctx, e.staff, f.ID, made.ID); err != nil {
		t.Fatal(err)
	}
	_, page = e.call(srv, "GET", base+"?folder_id="+string(made.ID), "")
	method, to = pageForm(t, page, "folder-rename")
	if code, body := e.call(srv, method, to, `{"name":"Site photos, March"}`); code != http.StatusOK {
		t.Fatalf("rename folder = %d %s", code, body)
	}
	method, to = pageForm(t, page, "folder-delete")
	if !strings.Contains(page, `data-after="`+base+`"`) {
		t.Fatalf("delete does not return to the matter's files:\n%s", page)
	}
	if code, body := e.call(srv, method, to, ""); code != http.StatusConflict || !strings.Contains(body, "move the folder's files out before deleting it") {
		t.Fatalf("delete a folder with a file = %d %s", code, body)
	}
	if _, err := e.svc.MoveToFolder(ctx, e.staff, f.ID, ""); err != nil {
		t.Fatal(err)
	}
	if code, body := e.call(srv, method, to, ""); code != http.StatusNoContent {
		t.Fatalf("delete an empty folder = %d %s", code, body)
	}
	folders, err := e.svc.Folders(ctx, e.staff, e.open)
	if err != nil {
		t.Fatal(err)
	}
	for _, fo := range folders {
		if fo.ID == made.ID {
			t.Fatalf("the deleted folder is still listed: %+v", folders)
		}
	}
}

// Moving several files at once calls the move address once a file. With one of five
// refused, four move and the fifth is refused by name. files_test.js checks that the
// page then lists the fifth; this checks each row carries what the script needs.
func TestPGMatterFilesMoveSeveral(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	folder, err := e.svc.CreateFolder(ctx, e.staff, e.open, "Pleadings", 0)
	if err != nil {
		t.Fatal(err)
	}
	var made []FileView
	for i := 0; i < 5; i++ {
		made = append(made, e.create(e.staff, NewFile{Name: fmt.Sprintf("pleading-%d.pdf", i), MatterID: e.open}, "x"))
	}
	srv := e.screens(e.staff)
	_, page := e.call(srv, "GET", "/practice/matters/"+string(e.open)+"/files", "")
	m := regexp.MustCompile(`<form class="file-act" id="bulk-move" data-bulk-move="([^"]+)">`).FindStringSubmatch(page)
	if m == nil || !strings.Contains(page, `<option value="`+string(folder.ID)+`">Pleadings</option>`) {
		t.Fatalf("no Move to folder control:\n%s", page)
	}
	for _, f := range made {
		if !strings.Contains(page, `data-pick-file="`+string(f.ID)+`" data-name="`+f.Name+`"`) {
			t.Fatalf("no checkbox for %s:\n%s", f.Name, page)
		}
	}
	// Someone moves the third file to another matter after the page was drawn, so this
	// matter's folder can't take it.
	if _, err := e.svc.UpdateMetadata(ctx, e.attorney, made[2].ID, Metadata{MatterID: &e.second}); err != nil {
		t.Fatal(err)
	}
	moved, refused := 0, ""
	for _, f := range made {
		code, body := e.call(srv, "POST", m[1]+string(f.ID)+"/move", `{"folder_id":"`+string(folder.ID)+`"}`)
		switch {
		case code == http.StatusOK:
			moved++
		case refused == "":
			var problem struct {
				Message string `json:"message"`
			}
			if err := json.Unmarshal([]byte(body), &problem); err != nil || problem.Message == "" {
				t.Fatalf("a refusal with no message: %d %s", code, body)
			}
			refused = f.Name
		default:
			t.Fatalf("a second refusal: %s %d %s", f.Name, code, body)
		}
	}
	if moved != 4 || refused != "pleading-2.pdf" {
		t.Fatalf("moved %d, refused %q", moved, refused)
	}
	rows, _, err := e.svc.List(ctx, e.staff, ListQuery{MatterID: e.open, FolderID: &folder.ID})
	if err != nil || len(rows) != 4 {
		t.Fatalf("files in the folder: %d %v", len(rows), err)
	}
}

// A client's file page and matter files page have none of the controls, and the page's
// own addresses refuse a client who calls them.
func TestPGFilePagesShowClientsNoControls(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := e.create(e.staff, NewFile{Name: "engagement.pdf", MatterID: e.open, SharedWithClient: true}, "one")
	if _, err := e.svc.SaveVersion(ctx, e.staff, f.ID, strings.NewReader("two"), 3, SaveOptions{How: "upload"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.CreateFolder(ctx, e.staff, e.open, "Engagement", 0); err != nil {
		t.Fatal(err)
	}
	srv := e.screens(e.client)
	for _, path := range []string{"/files/" + string(f.ID), "/practice/matters/" + string(e.open) + "/files"} {
		code, page := e.call(srv, "GET", path, "")
		if code != http.StatusOK || !strings.Contains(page, "engagement.pdf") {
			t.Fatalf("client %s = %d", path, code)
		}
		for _, not := range []string{"data-api=", "data-bulk-move", "data-pick-file", `class="file-act`, "Sam Staffer", "Move to folder", "Restore", "Move to trash", "Keep as a record"} {
			if strings.Contains(page, not) {
				t.Fatalf("client %s shows %q:\n%s", path, not, page)
			}
		}
		if strings.Contains(path, "/practice/matters/") {
			for _, not := range []string{`id="pick"`, `id="upload"`, `data-panel="upload"`} {
				if strings.Contains(page, not) {
					t.Fatalf("client %s shows upload control %q:\n%s", path, not, page)
				}
			}
		}
	}
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/api/v1/files/" + string(f.ID) + "/rename", `{"name":"mine"}`},
		{"POST", "/api/v1/files/" + string(f.ID) + "/status", `{"status":"final"}`},
		{"PATCH", "/api/v1/files/" + string(f.ID), `{"category_id":"discovery"}`},
		{"POST", "/api/v1/folders", `{"matter_id":"` + string(e.open) + `","name":"Mine"}`},
	} {
		if code, body := e.call(srv, c.method, c.path, c.body); code != http.StatusForbidden && code != http.StatusNotFound {
			t.Fatalf("client %s %s = %d %s", c.method, c.path, code, body)
		}
	}
	// A staff member sees the controls on the same pages.
	_, page := e.call(e.screens(e.staff), "GET", "/files/"+string(f.ID), "")
	if !strings.Contains(page, `id="file-rename"`) || !strings.Contains(page, "/restore") {
		t.Fatalf("staff file page lacks the controls:\n%s", page)
	}
	if code, staffTab := e.call(e.screens(e.staff), "GET", "/practice/matters/"+string(e.open)+"/files", ""); code != http.StatusOK || !strings.Contains(staffTab, `id="pick"`) || !strings.Contains(staffTab, `id="upload"`) {
		t.Fatalf("staff files tab lost the upload panel: %d\n%s", code, staffTab)
	}
}

// Shared text files stay readable for a linked client, with no staff file actions.
// Staff still see Move to trash, Keep as a record and Edit on the same pages.
func TestPGSharedTextFileHidesStaffControlsFromClients(t *testing.T) {
	e := newEnv(t)
	f := e.create(e.staff, NewFile{Name: "hale-shared.txt", MatterID: e.open, SharedWithClient: true, MediaType: "text/plain"}, "Synthetic shared letter")
	clientPages := []string{"/files/" + string(f.ID), "/practice/matters/" + string(e.open) + "/files"}
	for _, path := range clientPages {
		code, page := e.call(e.screens(e.client), "GET", path, "")
		if code != http.StatusOK || !strings.Contains(page, "hale-shared.txt") {
			t.Fatalf("client %s = %d", path, code)
		}
		for _, not := range []string{"Move to trash", "Keep as a record", "/files/" + string(f.ID) + "/edit", ">Edit<"} {
			if strings.Contains(page, not) {
				t.Fatalf("client %s shows %q:\n%s", path, not, page)
			}
		}
		if strings.Contains(path, "/practice/matters/") {
			for _, not := range []string{`id="pick"`, `id="upload"`, `data-panel="upload"`} {
				if strings.Contains(page, not) {
					t.Fatalf("client %s shows upload control %q:\n%s", path, not, page)
				}
			}
		}
		if !strings.Contains(page, "Download") {
			t.Fatalf("client %s lost download:\n%s", path, page)
		}
	}
	staffTab := ""
	if code, page := e.call(e.screens(e.staff), "GET", "/practice/matters/"+string(e.open)+"/files", ""); code != http.StatusOK {
		t.Fatalf("staff files tab = %d", code)
	} else {
		staffTab = page
	}
	if !strings.Contains(staffTab, "Move to trash") || !strings.Contains(staffTab, "Keep as a record") || !strings.Contains(staffTab, `id="pick"`) {
		t.Fatalf("staff files tab lost staff controls:\n%s", staffTab)
	}
	if code, page := e.call(e.screens(e.staff), "GET", "/files/"+string(f.ID), ""); code != http.StatusOK || !strings.Contains(page, "/files/"+string(f.ID)+"/edit") {
		t.Fatalf("staff file page lost Edit: %d\n%s", code, page)
	}
}

// Rename refuses a name with nothing before the extension.
func TestPGRenameNeedsAName(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := e.create(e.staff, NewFile{Name: "engagement.pdf", MatterID: e.open}, "one")
	for _, name := range []string{"", "  ", ".pdf", ".PDF", "  .pdf"} {
		if _, err := e.svc.Rename(ctx, e.staff, f.ID, name); !isCode(err, domain.CodeValidation) {
			t.Fatalf("rename to %q = %v, want refused", name, err)
		}
	}
	if v, err := e.svc.Get(ctx, e.staff, f.ID); err != nil || v.Name != "engagement.pdf" {
		t.Fatalf("a refused rename left %q %v", v.Name, err)
	}
	if v, err := e.svc.Rename(ctx, e.staff, f.ID, "letter"); err != nil || v.Name != "letter.pdf" {
		t.Fatalf("rename = %q %v", v.Name, err)
	}
}
