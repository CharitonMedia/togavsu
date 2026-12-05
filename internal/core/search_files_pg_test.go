package core

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestFilesSearchAndMatterLink(t *testing.T) {
	d := newDocs(t)
	open, _ := d.matter("Search files open", "files-open@example.test", nil)
	hidden, _ := d.matter("Search files wall", "files-wall@example.test", nil)
	file := d.upload(d.staff, open, "searchable-evidence.pdf", "application/pdf", []byte("synthetic PDF"), nil)
	other := d.upload(d.atty, hidden, "searchable-secret.pdf", "application/pdf", []byte("secret PDF"), nil)
	attorney := d.upload(d.atty, open, "searchable-attorney.pdf", "application/pdf", []byte("private PDF"), map[string]any{"attorney_only": true})
	d.admin.must(http.StatusOK, "PUT", "/api/v1/matters/"+hidden+"/wall", map[string]any{"user_ids": []string{d.attyID}})
	fileID := str(t, file, "id")
	target := "/files/" + fileID + "/edit"
	for _, route := range []string{"/ui/search", "/search", "/api/v1/search"} {
		for _, scope := range []string{"files", "all"} {
			r := d.staff.must(http.StatusOK, "GET", route+"?q=searchable&scope="+scope, nil)
			if !strings.Contains(r.body, "searchable-evidence.pdf") || !strings.Contains(r.body, target) {
				t.Errorf("%s %s missing file target %s", route, scope, target)
			}
			for _, name := range []string{str(t, other, "name"), str(t, attorney, "name")} {
				if strings.Contains(r.body, name) {
					t.Errorf("%s leaked %s", route, name)
				}
			}
		}
	}
	// Saved Markdown is searched through the same composition, not just file names.
	p := domain.Principal{UserID: domain.ID(d.staffID), Roles: []domain.Role{domain.RoleStaff}, Source: domain.SourceUI}
	const text = "unique-markdown-needle"
	_, err := d.app.Files.AddRendition(context.Background(), p, domain.ID(fileID), domain.ID(str(t, file, "current_version_id")), "markdown", strings.NewReader(text), int64(len(text)))
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"/ui/search", "/api/v1/search"} {
		r := d.staff.must(http.StatusOK, "GET", route+"?q="+text+"&scope=files", nil)
		if !strings.Contains(r.body, target) {
			t.Errorf("%s did not search Markdown", route)
		}
	}
	d.staff.must(http.StatusOK, "GET", target, nil)
	// The staff link must survive the rendered matter page and reach the real files handler.
	filesPath := "/practice/matters/" + open + "/files"
	page := d.staff.must(http.StatusOK, "GET", "/practice/matters/"+open, nil)
	if !strings.Contains(page.body, `href="`+filesPath+`"`) {
		t.Error("matter page has no Files action")
	}
	d.staff.must(http.StatusOK, "GET", filesPath, nil)
	d.staff.must(http.StatusNotFound, "GET", "/practice/matters/"+hidden+"/files", nil)
	denied := d.staff.must(http.StatusNotFound, "GET", "/practice/matters/"+hidden, nil)
	if strings.Contains(denied.body, `href="/practice/matters/`+hidden+`/files"`) {
		t.Error("walled matter exposed Files link")
	}
	// Neither role may open the staff editor. Search must offer neither a general file
	// nor a billing-only file link that the editor would refuse.
	cli, _ := enrollUser(t, d.app, d.srv.URL, d.admin, "Search client", "search-client@example.test", domain.RoleClient)
	for _, c := range []*client{d.acct, cli} {
		for _, route := range []string{"/ui/search", "/search", "/api/v1/search"} {
			r := c.do("GET", route+"?q="+url.QueryEscape("searchable")+"&scope=all", nil)
			if strings.Contains(r.body, "searchable-evidence") || strings.Contains(r.body, target) {
				t.Errorf("role leaked file: %d %s", r.code, r.body)
			}
		}
		c.must(http.StatusForbidden, "GET", target, nil)
	}
	// The direct API can still enforce file ownership/walls independently of search.
	d.staff.must(http.StatusNotFound, "GET", "/api/v1/files/"+str(t, other, "id"), nil)
}
