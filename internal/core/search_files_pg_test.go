package core

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

func TestFilesSearchAndMatterLink(t *testing.T) {
	d := newDocs(t)
	open, _ := d.matter("Search files open", "files-open@example.test", nil)
	hidden, _ := d.matter("Search files wall", "files-wall@example.test", nil)
	file := d.upload(d.staff, open, "searchable-evidence.pdf", "application/pdf", []byte("synthetic PDF"), nil)
	other := d.upload(d.atty, hidden, "searchable-secret.pdf", "application/pdf", []byte("secret PDF"), nil)
	attorney := d.upload(d.atty, open, "searchable-attorney.pdf", "application/pdf", []byte("private PDF"), map[string]any{"attorney_only": true})
	trashed := d.upload(d.staff, open, "searchable-trashed.pdf", "application/pdf", []byte("trashed PDF"), nil)
	d.staff.must(http.StatusOK, "POST", "/api/v1/files/"+str(t, trashed, "id")+"/trash", nil)
	d.admin.must(http.StatusOK, "PUT", "/api/v1/matters/"+hidden+"/wall", map[string]any{"user_ids": []string{d.attyID}})
	fileID := str(t, file, "id")
	target := "/practice/matters/" + open + "/files?q=" + url.QueryEscape(str(t, file, "name"))
	for _, route := range []string{"/ui/search", "/search", "/api/v1/search"} {
		for _, scope := range []string{"files", "all"} {
			r := d.staff.must(http.StatusOK, "GET", route+"?q=searchable&scope="+scope, nil)
			if !strings.Contains(r.body, "searchable-evidence.pdf") || !strings.Contains(r.body, target) {
				t.Errorf("%s %s missing file target %s", route, scope, target)
			}
			// Staff find firm-only files, as attorneys do.
			if !strings.Contains(r.body, str(t, attorney, "name")) {
				t.Errorf("%s %s hid a firm-only file from staff", route, scope)
			}
			for _, name := range []string{str(t, other, "name"), str(t, trashed, "name")} {
				if strings.Contains(r.body, name) {
					t.Errorf("%s leaked %s", route, name)
				}
			}
			if a := d.acct.do("GET", route+"?q=searchable&scope="+scope, nil); strings.Contains(a.body, str(t, attorney, "name")) {
				t.Errorf("%s %s showed a firm-only file to an accountant", route, scope)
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
	// The Files scope keeps its staff role gate, even for a billing reader.
	cli, _ := enrollUser(t, d.app, d.srv.URL, d.admin, "Search client", "search-client@example.test", domain.RoleClient)
	for _, c := range []*client{d.acct, cli} {
		for _, route := range []string{"/ui/search", "/search", "/api/v1/search"} {
			r := c.do("GET", route+"?q="+url.QueryEscape("searchable")+"&scope=all", nil)
			if strings.Contains(r.body, "searchable-evidence") || strings.Contains(r.body, target) {
				t.Errorf("role leaked file: %d %s", r.code, r.body)
			}
		}
		denied := http.StatusForbidden
		if c == cli {
			denied = http.StatusNotFound
		}
		c.must(denied, "GET", "/api/v1/search?q=searchable&scope=files", nil)
		c.must(http.StatusForbidden, "GET", "/files/"+fileID+"/edit", nil)
	}
	// The direct API can still enforce file ownership/walls independently of search.
	d.staff.must(http.StatusNotFound, "GET", "/api/v1/files/"+str(t, other, "id"), nil)
}

func TestFilesSearchReadOnlyTargets(t *testing.T) {
	d := newDocs(t)
	matter, _ := d.matter("Read files without editing", "readonly@example.test", nil)
	colleague, _ := enrollUser(t, d.app, d.srv.URL, d.admin, "Second Staff", "second-staff@example.test", domain.RoleStaff)
	for _, tc := range []struct {
		name, matter string
		library      bool
	}{
		{"readonly-matter space & # +.txt", matter, false},
		{"readonly-library.md", "", true},
		{"readonly-unassigned.txt", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const content = "Synthetic editable document"
			file := d.upload(d.staff, tc.matter, tc.name, "text/plain", []byte(content), map[string]any{"library": tc.library})
			fileID := str(t, file, "id")
			want := "/api/v1/files/" + fileID + "/versions/" + str(t, file, "current_version_id") + "/download?disposition=inline"
			if tc.matter != "" {
				want = "/practice/matters/" + tc.matter + "/files?q=" + url.QueryEscape(tc.name)
				// A name filter must show the matched file, rather than the whole matter.
				d.upload(d.staff, tc.matter, "unrelated.txt", "text/plain", []byte("Other document"), nil)
			}
			for _, scope := range []string{"files", "all"} {
				query := "?q=" + url.QueryEscape(tc.name) + "&scope=" + scope
				r := d.staff.must(http.StatusOK, "GET", "/api/v1/search"+query, nil)
				var result practice.SearchResult
				if err := json.Unmarshal([]byte(r.body), &result); err != nil {
					t.Fatal(err)
				}
				var hits []practice.SearchHit
				for _, group := range result.Groups {
					if group.Scope == "files" {
						hits = group.Hits
					}
				}
				if len(hits) != 1 || hits[0].RecordID != domain.ID(fileID) {
					t.Fatalf("%s search hits: %+v", scope, hits)
				}
				target := hits[0].TargetPath
				if target != want {
					t.Errorf("%s target = %q, want %q", scope, target, want)
				}
				if tc.matter != "" {
					u, err := url.Parse(target)
					if err != nil {
						t.Fatal(err)
					}
					if u.Query().Get("q") != tc.name || u.Fragment != "" {
						t.Errorf("name did not survive query round trip: %q", target)
					}
				}
				for _, route := range []string{"/ui/search", "/search"} {
					page := d.staff.must(http.StatusOK, "GET", route+query, nil)
					if !strings.Contains(html.UnescapeString(page.body), `href="`+target+`"`) {
						t.Errorf("%s %s did not render the file target %q", route, scope, target)
					}
				}
				page := d.staff.must(http.StatusOK, "GET", target, nil)
				if tc.matter != "" {
					// Each row's name links to the file page (and carries its summary).
					if !strings.Contains(html.UnescapeString(page.body), `">`+tc.name+`</a>`) || strings.Contains(page.body, `">unrelated.txt</a>`) {
						t.Error("file target did not list only the matched file")
					}
				} else if page.body != content {
					t.Error("file target did not return the current version's bytes")
				}
				// This calls the real editor AcquireLock handler after following the actual
				// search hit. All fixtures are editable, so an /edit target steals the lock.
				lockPath := "/api/v1/files/" + fileID + "/lock"
				lock := colleague.do("POST", lockPath, nil)
				if lock.code != http.StatusOK {
					t.Errorf("following %s prevented a colleague acquiring the edit lock: %d %s", target, lock.code, lock.body)
				} else {
					colleague.must(http.StatusNoContent, "DELETE", lockPath, nil)
				}
			}
		})
	}
}

func TestFilesSearchOmitsUnreadableNoMatterTargets(t *testing.T) {
	d := newDocs(t)
	for _, state := range []string{"quarantined", "no-version"} {
		t.Run(state, func(t *testing.T) {
			name := "unopenable-" + state + ".txt"
			file := d.upload(d.staff, "", name, "text/plain", []byte("Synthetic document"), nil)
			fileID := str(t, file, "id")
			if state == "quarantined" {
				d.admin.must(http.StatusOK, "POST", "/api/v1/files/"+fileID+"/versions/"+str(t, file, "current_version_id")+"/quarantine", map[string]any{"quarantined": true})
			} else if _, err := d.app.Pool.Exec(`UPDATE files SET current_version_id = '' WHERE id = $1`, fileID); err != nil {
				t.Fatal(err)
			}
			for _, route := range []string{"/ui/search", "/search", "/api/v1/search"} {
				for _, scope := range []string{"files", "all"} {
					page := d.staff.must(http.StatusOK, "GET", route+"?q=unopenable&scope="+scope, nil)
					if strings.Contains(page.body, name) || strings.Contains(page.body, fileID) {
						t.Errorf("%s %s offered a %s download target", route, scope, state)
					}
				}
			}
		})
	}
}

func TestFilesSearchFillsLimitAfterUnreadableNoMatterTargets(t *testing.T) {
	d := newDocs(t)
	const query = "paged-files"
	var unreadable []string
	// Files are listed in ID order. Create enough unusable matches first to
	// exhaust more than one page in both Files and All.
	for i := 0; i < 2*domain.SearchHitsScope+1; i++ {
		file := d.upload(d.staff, "", fmt.Sprintf("%s-unreadable-%02d.txt", query, i), "text/plain", []byte("Synthetic document"), map[string]any{"library": i%2 == 0})
		fileID := str(t, file, "id")
		unreadable = append(unreadable, fileID)
		if i%2 == 0 {
			d.admin.must(http.StatusOK, "POST", "/api/v1/files/"+fileID+"/versions/"+str(t, file, "current_version_id")+"/quarantine", map[string]any{"quarantined": true})
		} else if _, err := d.app.Pool.Exec(`UPDATE files SET current_version_id = '' WHERE id = $1`, fileID); err != nil {
			t.Fatal(err)
		}
	}
	var openable []map[string]any
	for i := 0; i < domain.SearchHitsScope+1; i++ {
		openable = append(openable, d.upload(d.staff, "", fmt.Sprintf("%s-openable-%02d.txt", query, i), "text/plain", []byte("Openable document"), map[string]any{"library": i%2 == 0}))
	}
	for _, tc := range []struct {
		scope string
		limit int
	}{{"files", domain.SearchHitsScope}, {"all", domain.SearchHitsAll}} {
		t.Run(tc.scope, func(t *testing.T) {
			path := "?q=" + query + "&scope=" + tc.scope
			r := d.staff.must(http.StatusOK, "GET", "/api/v1/search"+path, nil)
			var result practice.SearchResult
			if err := json.Unmarshal([]byte(r.body), &result); err != nil {
				t.Fatal(err)
			}
			var hits []practice.SearchHit
			for _, group := range result.Groups {
				if group.Scope == "files" {
					hits = group.Hits
				}
			}
			if len(hits) != tc.limit {
				t.Errorf("got %d usable hits, want %d", len(hits), tc.limit)
			}
			for i, hit := range hits {
				if i >= tc.limit {
					break
				}
				file := openable[i]
				want := "/api/v1/files/" + str(t, file, "id") + "/versions/" + str(t, file, "current_version_id") + "/download?disposition=inline"
				if hit.RecordID != domain.ID(str(t, file, "id")) || hit.TargetPath != want {
					t.Errorf("hit %d = %+v, want %s", i, hit, want)
				}
				if page := d.staff.must(http.StatusOK, "GET", hit.TargetPath, nil); page.body != "Openable document" {
					t.Error("search target did not return the file's bytes")
				}
			}
			for _, route := range []string{"/ui/search", "/search", "/api/v1/search"} {
				page := d.staff.must(http.StatusOK, "GET", route+path, nil)
				for i, file := range openable {
					if got := strings.Contains(page.body, str(t, file, "name")); got != (i < tc.limit) {
						t.Errorf("%s hit %d present = %t", route, i, got)
					}
				}
				for _, id := range unreadable {
					if strings.Contains(page.body, id) || strings.Contains(page.body, query+"-unreadable-") {
						t.Errorf("%s offered an unreadable file", route)
					}
				}
			}
		})
	}
}
