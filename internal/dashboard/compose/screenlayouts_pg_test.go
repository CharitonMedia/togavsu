package compose

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
)

// screenCase is one arrangeable screen: where it is drawn, its page id and the panels
// it draws in the standard arrangement, in order.
type screenCase struct {
	path, page string
	panels     []string
}

// putLayout stores c's working layout of page through the agent API: the panels in
// order in the main column, the first one hidden and the last one moved to the top.
func putLayout(t *testing.T, c *client, page string, panels []string) {
	t.Helper()
	order := append([]string{panels[len(panels)-1]}, panels[:len(panels)-1]...)
	ws := make([]map[string]any, 0, len(order))
	for y, id := range order {
		ws = append(ws, map[string]any{"widget_id": id, "x": domain.PanelMainX, "y": y, "w": domain.PanelMainW, "h": domain.PanelHeight, "hidden": id == panels[0]})
	}
	r := c.must(http.StatusOK, "PUT", "/api/v1/me/layout?page="+page, map[string]any{"widgets": ws})
	var got map[string]any
	if err := json.Unmarshal([]byte(r.body), &got); err != nil || !strings.Contains(r.body, `"widget_id":"`+panels[0]+`"`) {
		t.Fatalf("PUT %s layout: %s", page, r.body)
	}
}

// Every dashboard screen and the file page are arrangeable by any firm user, staff
// included: agents find each through GET /api/v1/layout-pages, the screen draws its
// panels in the standard order with the setup bar, and a layout an agent PUTs for one
// user hides and reorders that user's panels only.
func TestScreenLayoutsArrangePerUser(t *testing.T) {
	e := newEnv(t)
	matter, _, _ := e.matter("Estate of Fenwick", nil)
	body := []byte("synthetic inventory")
	f, err := e.app.Files.Create(context.Background(), e.principal(e.atty), files.NewFile{Name: "Inventory.txt", MatterID: domain.ID(matter), MediaType: "text/plain"},
		bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	cases := []screenCase{
		{"/files/" + string(f.ID), "files-file", []string{"file-summary", "file-details", "file-actions"}},
		{"/notifications", "notifications", []string{"notification-list", "notification-actions"}},
		{"/help", "help", []string{"user-guide", "getting-started", "guide-search", "all-topics"}},
		{"/help/topics/home", "help-topic", []string{"topic", "topic-links"}},
		{"/me/profile", "me-profile", []string{"profile", "email", "picture", "password", "two-factor", "api-tokens"}},
		{"/me/settings", "me-settings", []string{"display", "reminders", "connected-calendar", "sign-out", "notification-prefs"}},
		{"/quick-create", "quick-create", []string{"new-records", "log-time"}},
		{"/search?q=Fenwick&scope=all", "search", []string{"search-box", "search-hits"}},
		{"/timers", "timers", []string{"timer-tools", "timer-list"}},
	}

	// Agents read every screen's panels; none is an admin page, so staff get them all.
	pages := e.staff.must(http.StatusOK, "GET", "/api/v1/layout-pages", nil).body
	for _, c := range cases {
		has(t, pages, `"id":"`+c.page+`"`)
		for _, p := range c.panels {
			has(t, pages, `"id":"`+p+`"`)
		}
	}

	for _, c := range cases {
		t.Run(c.page, func(t *testing.T) {
			// The standard arrangement: every panel in the main column, in order, under
			// the setup bar.
			page := e.staff.must(http.StatusOK, "GET", c.path, nil).body
			has(t, page, `id="page-setups"`, `data-page="`+c.page+`"`, `id="edit-layout"`, `class="matter-grid`)
			lacks(t, page, `class="matter-side"`, `class="panel-ops"`)
			for i := 1; i < len(c.panels); i++ {
				before(t, page, `data-panel="`+c.panels[i-1]+`"`, `data-panel="`+c.panels[i]+`"`)
			}
			edit := e.staff.must(http.StatusOK, "GET", c.path+map[bool]string{true: "&", false: "?"}[strings.Contains(c.path, "?")]+"edit=1", nil).body
			has(t, edit, `id="customize-hint"`, `id="hidden-panels"`, `action="/pages/`+c.page+`/panels/`+c.panels[0]+`/hide"`,
				`action="/pages/`+c.page+`/panels/`+c.panels[0]+`/side"`)

			// An agent hides the first panel and moves the last to the top, for staff only.
			putLayout(t, e.staff, c.page, c.panels)
			page = e.staff.must(http.StatusOK, "GET", c.path, nil).body
			lacks(t, page, `data-panel="`+c.panels[0]+`"`)
			has(t, page, `data-panel="`+c.panels[len(c.panels)-1]+`"`, "Unsaved changes")
			if len(c.panels) > 2 {
				before(t, page, `data-panel="`+c.panels[len(c.panels)-1]+`"`, `data-panel="`+c.panels[1]+`"`)
			}
			// The attorney's screen is untouched.
			other := e.atty.must(http.StatusOK, "GET", c.path, nil).body
			has(t, other, `data-panel="`+c.panels[0]+`"`)
			before(t, other, `data-panel="`+c.panels[0]+`"`, `data-panel="`+c.panels[len(c.panels)-1]+`"`)
		})
	}
}

// The screens keep what they showed before panels: the profile's link targets, search
// results only after a search, and a My settings panel saving only its own fields.
func TestScreenLayoutsKeepTheScreens(t *testing.T) {
	e := newEnv(t)
	profile := e.staff.must(http.StatusOK, "GET", "/me/profile", nil).body
	has(t, profile, `id="profile-form"`, `id="email-change"`, `id="picture"`, `id="password"`, `id="two-factor"`, `id="my-tokens"`,
		`action="/me/profile"`, `action="/me/email-change/confirm"`, `action="/me/recovery-codes"`)
	search := e.staff.must(http.StatusOK, "GET", "/search", nil).body
	has(t, search, `data-panel="search-box"`, `id="sp-q"`)
	lacks(t, search, `data-panel="search-hits"`)

	// Saving Display leaves the reminders as they were, and Reminders leaves Display.
	e.staff.form("/me/settings", url.Values{"event_reminders": {"9"}, "deadline_reminders": {"4"}})
	if loc := e.staff.form("/me/settings", url.Values{"mode": {"dark"}, "text_size": {"lg"}, "time_zone": {""}}).loc; strings.Contains(loc, "error=") {
		t.Fatalf("save display: %s", loc)
	}
	ms := e.staff.must(http.StatusOK, "GET", "/api/v1/me/settings", nil).body
	has(t, ms, `"event_reminder_offsets_days":[9]`, `"deadline_reminder_offsets_days":[4]`, `"mode":"dark"`, `"text_size":"lg"`)
	e.staff.form("/me/settings", url.Values{"event_reminders": {"3"}})
	ms = e.staff.must(http.StatusOK, "GET", "/api/v1/me/settings", nil).body
	has(t, ms, `"event_reminder_offsets_days":[3]`, `"deadline_reminder_offsets_days":[4]`, `"mode":"dark"`)

	// A Customize button moves a panel to the side column and returns to the screen.
	r := e.staff.form("/pages/me-settings/panels/notification-prefs/side", url.Values{"back": {"/me/settings"}})
	if u, err := url.Parse(r.loc); err != nil || u.Path != "/me/settings" || strings.Contains(r.loc, "error=") {
		t.Fatalf("panel move went to %s", r.loc)
	}
	settings := e.staff.must(http.StatusOK, "GET", "/me/settings", nil).body
	before(t, settings, `<aside class="matter-side"`, `data-panel="notification-prefs"`)
	has(t, settings, `action="/me/notification-preferences"`, "Save notification preferences")
}
