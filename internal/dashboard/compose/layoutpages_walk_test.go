package compose

import (
	"net/http"
	"net/url"
	"testing"
)

// layoutPages is every page GET /api/v1/layout-pages returns for c. The endpoint keeps
// its own page size; this follows page.next_cursor until the list ends. A check that
// only reads the first page misses later ids, and a lack() on that page can pass
// because a page the caller must not see is on a later page.
func layoutPages(t *testing.T, c *client) string {
	t.Helper()
	var all string
	path := "/api/v1/layout-pages"
	seen := map[string]bool{}
	for n := 0; n < 30; n++ {
		r := c.must(http.StatusOK, "GET", path, nil)
		all += r.body
		page, _ := r.json["page"].(map[string]any)
		next, _ := page["next_cursor"].(string)
		if next == "" {
			return all
		}
		if seen[next] {
			t.Fatalf("layout pages repeated cursor %q", next)
		}
		seen[next] = true
		path = "/api/v1/layout-pages?cursor=" + url.QueryEscape(next)
	}
	t.Fatal("layout pages did not end")
	return ""
}
