package core

import (
	"net/http"
	"os"
	"regexp"
	"testing"
)

func TestZZShot(t *testing.T) {
	out := os.Getenv("DUMP_OUT")
	if out == "" {
		t.Skip()
	}
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	section := str(t, d.admin.must(http.StatusCreated, "POST", "/api/v1/help/sections", map[string]any{"title": "Front desk"}).json, "id")
	d.admin.must(http.StatusCreated, "POST", "/api/v1/help/items", map[string]any{"section_id": section, "title": "Where does the postage meter live?", "kind": "text", "body": "In the blue cabinet."})
	css := regexp.MustCompile(`<link[^>]*rel="stylesheet"[^>]*href="([^"]+)"[^>]*>`)
	for name, path := range map[string]string{"help": "/help", "start": "/help/topics/start", "whole": "/help/topics/whole-jobs"} {
		html := string(d.staff.must(http.StatusOK, "GET", path, nil).body)
		html = css.ReplaceAllStringFunc(html, func(m string) string {
			return "<style>" + string(d.staff.must(http.StatusOK, "GET", css.FindStringSubmatch(m)[1], nil).body) + "</style>"
		})
		if err := os.WriteFile(out+"/"+name+".html", []byte(html), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
