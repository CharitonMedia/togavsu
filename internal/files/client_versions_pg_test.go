package files

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A client sees the current version of a shared file and nothing of the earlier drafts:
// not on the file's page, not through the API, and not in an archive. Staff and a
// module's own token still see every version.
func TestPGClientSeesOnlyTheCurrentVersion(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := e.create(e.staff, NewFile{Name: "fee-terms.txt", MatterID: e.open, SharedWithClient: true}, "first draft")
	old := *f.CurrentVersionID
	draft, err := e.svc.AddRendition(ctx, e.staff, f.ID, old, "markdown", strings.NewReader("first draft"), 11)
	if err != nil {
		t.Fatal(err)
	}
	const note = "raise the fee before the client reads this"
	if _, err := e.svc.SaveVersion(ctx, e.staff, f.ID, strings.NewReader("middle draft"), 12, SaveOptions{How: "upload", Note: note}); err != nil {
		t.Fatal(err)
	}
	cur, err := e.svc.SaveVersion(ctx, e.staff, f.ID, strings.NewReader("final terms"), 11, SaveOptions{How: "upload", Note: "sent after partner review"})
	if err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/files/" + string(f.ID)
	client, staff := e.as(e.client), e.screens(e.staff)

	list := func(body string) []VersionView {
		t.Helper()
		var out struct {
			Data []VersionView `json:"data"`
		}
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatalf("%v: %s", err, body)
		}
		return out.Data
	}
	code, body := e.call(client, "GET", base+"/versions", "")
	if vs := list(body); code != http.StatusOK || len(vs) != 1 || vs[0].ID != cur.ID || vs[0].Note != "" {
		t.Fatalf("client versions = %d %s", code, body)
	}
	if v, err := e.svc.Version(ctx, e.client, f.ID, cur.ID); err != nil || v.Note != "" {
		t.Fatalf("client reads the current version: %+v %v", v, err)
	}
	_, err = e.svc.Version(ctx, e.client, f.ID, old)
	wantCode(t, err, domain.CodeNotFound)
	for path, want := range map[string]int{
		base + "/versions/" + string(cur.ID) + "/download": http.StatusOK,
		base + "/versions/" + string(old) + "/download":    http.StatusNotFound,
		base + "/renditions/" + string(draft.ID):           http.StatusNotFound,
		base + "/history":                                  http.StatusForbidden,
	} {
		if code, body := e.call(client, "GET", path, ""); code != want {
			t.Fatalf("client GET %s = %d, want %d: %s", path, code, want, body)
		}
	}
	if code, body := e.call(client, "GET", base+"/renditions", ""); code != http.StatusOK || strings.Contains(body, string(draft.ID)) {
		t.Fatalf("client renditions = %d %s", code, body)
	}
	_, _, err = e.svc.MarkdownCopy(ctx, e.client, f.ID)
	wantCode(t, err, domain.CodeNotFound)
	for name, entry := range map[string]ArchiveEntry{
		"version":   {FileID: f.ID, VersionID: &old, Path: "old.txt"},
		"rendition": {FileID: f.ID, RenditionID: &draft.ID, Path: "old.md"},
	} {
		if err := e.svc.Archive(ctx, e.client, ArchiveRequest{Entries: []ArchiveEntry{entry}}, io.Discard); err == nil {
			t.Fatalf("a client archived an older %s", name)
		} else {
			wantCode(t, err, domain.CodeNotFound)
		}
	}
	_, page := e.call(client, "GET", "/files/"+string(f.ID), "")
	if !strings.Contains(page, "fee-terms.txt") {
		t.Fatalf("client file page:\n%s", page)
	}
	for _, not := range []string{`id="file-versions"`, `id="file-history"`, note, "sent after partner review", string(old), string(draft.ID)} {
		if strings.Contains(page, not) {
			t.Fatalf("client file page shows %q:\n%s", not, page)
		}
	}

	// A rendition of the current version is the client's to read.
	final, err := e.svc.AddRendition(ctx, e.staff, f.ID, cur.ID, "markdown", strings.NewReader("final terms"), 11)
	if err != nil {
		t.Fatal(err)
	}
	if code, body := e.call(client, "GET", base+"/renditions/"+string(final.ID), ""); code != http.StatusOK || body != "final terms" {
		t.Fatalf("client reads the current rendition = %d %s", code, body)
	}
	if r, _, err := e.svc.MarkdownCopy(ctx, e.client, f.ID); err != nil || r.ID != final.ID {
		t.Fatalf("client Markdown copy: %+v %v", r, err)
	}

	code, body = e.call(staff, "GET", base+"/versions", "")
	if vs := list(body); code != http.StatusOK || len(vs) != 3 || vs[1].Note != note {
		t.Fatalf("staff versions = %d %s", code, body)
	}
	for _, path := range []string{base + "/versions/" + string(old) + "/download", base + "/renditions/" + string(draft.ID), base + "/history"} {
		if code, body := e.call(staff, "GET", path, ""); code != http.StatusOK {
			t.Fatalf("staff GET %s = %d %s", path, code, body)
		}
	}
	if _, page := e.call(staff, "GET", "/files/"+string(f.ID), ""); !strings.Contains(page, `id="file-versions"`) || !strings.Contains(page, `id="file-history"`) || !strings.Contains(page, note) {
		t.Fatalf("staff file page:\n%s", page)
	}
	e.svc.SetModuleCheck(func(context.Context, string) (bool, error) { return true, nil })
	module := domain.Principal{Source: domain.SourceService, ModuleID: "reader", Scopes: []string{"files:read"}}
	if vs, err := e.svc.Versions(ctx, module, f.ID); err != nil || len(vs) != 3 {
		t.Fatalf("a module's own versions: %d %v", len(vs), err)
	}
	// The Client Portal acts for a signed-in client, so it gets the client's view.
	portal := e.client
	portal.Source, portal.ModuleID = domain.SourceModule, "client-portal"
	if vs, err := e.svc.Versions(ctx, portal, f.ID); err != nil || len(vs) != 1 || vs[0].ID != cur.ID {
		t.Fatalf("the portal's versions: %+v %v", vs, err)
	}
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	if !isCode(err, code) {
		t.Fatalf("error %v, want %s", err, code)
	}
}
