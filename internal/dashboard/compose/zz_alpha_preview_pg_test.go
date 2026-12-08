package compose

import (
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestZZAlphaAdminPreviews(t *testing.T) {
	out := os.Getenv("ZZ_SHOTS")
	if out == "" {
		t.Skip()
	}
	e := newEnv(t)
	css, err := os.ReadFile("../../../web/static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	e.admin.must(http.StatusCreated, "POST", "/api/v1/help/sections", map[string]any{"title": "Office basics", "sort_order": 1})
	links := regexp.MustCompile(`<link[^>]*>`)
	scripts := regexp.MustCompile(`(?s)<script.*?</script>`)
	hrefs := regexp.MustCompile(`(href|action|src)="/[^"]*"`)
	csrf := regexp.MustCompile(`(name="csrf" value=|name="csrf-token" content=)"[^"]*"`)
	save := func(name, path string) {
		body := e.admin.must(http.StatusOK, "GET", path, nil).body
		body = links.ReplaceAllString(body, "")
		body = scripts.ReplaceAllString(body, "")
		body = strings.Replace(body, "</head>", "<style>\n"+string(css)+"\n</style>\n</head>", 1)
		body = hrefs.ReplaceAllString(body, `$1="#"`)
		body = csrf.ReplaceAllString(body, `$1"preview"`)
		if err := os.WriteFile(out+"/layout-admin-"+name+".html", []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tab := range []string{"users_roles", "system", "agents_api", "modules", "migration", "help", "home_screen", "appearance", "ai"} {
		slug := strings.ReplaceAll(tab, "_", "-")
		save(slug, "/admin?tab="+tab)
		save(slug+"-arrange", "/admin?tab="+tab+"&edit=1")
	}
	// An arranged Users tab: Seats moved to the side, Add a user hidden.
	back := url.Values{"back": {"/admin?tab=users_roles"}}
	e.admin.form("/pages/admin/panels/user-seats/side", back)
	e.admin.form("/pages/admin/panels/add-user/hide", back)
	e.admin.form("/pages/admin/layouts", url.Values{"back": back["back"], "name": {"Seats aside"}})
	save("users-roles-customized", "/admin?tab=users_roles")
	save("users-roles-customized-arrange", "/admin?tab=users_roles&edit=1")
	save("user", "/admin/users/"+e.atty.id)
	save("user-arrange", "/admin/users/"+e.atty.id+"?edit=1")
}
