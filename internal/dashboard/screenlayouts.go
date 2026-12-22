package dashboard

import (
	"bytes"
	"html/template"
	"net/http"
	"net/url"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// The dashboard's own screens a user arranges (PRD 8.6): notifications, Help & Training,
// a help topic, My profile, My settings, Quick create, Search and Timers. Each screen's
// handler is unchanged. screen() looks up the template it draws here, arranges the
// declared panels as the viewer keeps them, and draws each shown panel from the
// template "<page id>:<panel id>" in the screen's file, with the same data the whole
// screen had. Staff and attorneys arrange these screens alike; access stays where it was,
// since each panel shows only what the handler already read as the viewer.

// Page ids of the dashboard screens.
const (
	NotificationsPageID = "notifications"
	HelpPageID          = "help"
	HelpTopicPageID     = "help-topic"
	ProfilePageID       = "me-profile"
	MySettingsPageID    = "me-settings"
	QuickCreatePageID   = "quick-create"
	SearchPageID        = "search"
	TimersPageID        = "timers"
)

// screenDecl is one arrangeable dashboard screen.
type screenDecl struct {
	page pagelayout.Page
	// anchors keeps the element id a panel's block had before panels, so links such
	// as /me/profile#password still land on it. A panel without one uses its id.
	anchors map[string]string
	// back is the path the setup forms return to: the screen with the query keys that
	// pick what it shows.
	back func(r *http.Request) string
	// drop names the panels with nothing to draw on this request, which the screen left
	// out before it had panels (search results before a search, for one).
	drop func(c Chrome, data any) map[string]bool
}

func fixedBack(path string) func(*http.Request) string {
	return func(*http.Request) string { return path }
}

// keepQuery is r's path with only the query keys that pick a view.
func keepQuery(keys ...string) func(*http.Request) string {
	return func(r *http.Request) string {
		v := url.Values{}
		for _, k := range keys {
			if s := r.URL.Query().Get(k); s != "" {
				v.Set(k, s)
			}
		}
		if len(v) == 0 {
			return r.URL.Path
		}
		return r.URL.Path + "?" + v.Encode()
	}
}

// screenDecls maps the template each screen draws to its declaration. My profile is
// drawn by GET /me/profile and by the forms that show a one-time result on it, all
// returning to /me/profile.
var screenDecls = map[string]screenDecl{
	"notifications.html": {
		page: pagelayout.Page{ID: NotificationsPageID, Title: "Notifications", Panels: []pagelayout.Panel{
			{ID: "notification-list", Title: "Recent notifications"},
			{ID: "notification-actions", Title: "Mark as read"},
		}},
		back: keepQuery("cursor", "unread"),
	},
	"help.html": {
		page: pagelayout.Page{ID: HelpPageID, Title: "Help & Training", Panels: []pagelayout.Panel{
			{ID: "user-guide", Title: "User guide"},
			{ID: "getting-started", Title: "Getting started"},
			{ID: "guide-search", Title: "Search the guide"},
			{ID: "firm-help", Title: "From your firm"},
			{ID: "module-help", Title: "Module topics"},
			{ID: "all-topics", Title: "All topics"},
		}},
		back: keepQuery("q"),
		drop: func(_ Chrome, data any) map[string]bool {
			v, _ := data.(helpView)
			return map[string]bool{"firm-help": len(v.Sections) == 0, "module-help": len(v.Modules) == 0}
		},
	},
	"help_topic.html": {
		page: pagelayout.Page{ID: HelpTopicPageID, Title: "Help topic", Panels: []pagelayout.Panel{
			{ID: "topic", Title: "This topic"},
			{ID: "topic-links", Title: "More help"},
		}},
		back: func(r *http.Request) string { return r.URL.Path },
	},
	"profile.html": {
		page: pagelayout.Page{ID: ProfilePageID, Title: "My profile", Panels: []pagelayout.Panel{
			{ID: "profile", Title: "Profile"},
			{ID: "email", Title: "Change email"},
			{ID: "picture", Title: "Profile picture"},
			{ID: "password", Title: "Change password"},
			{ID: "two-factor", Title: "Two-factor"},
			{ID: "api-tokens", Title: "My API tokens"},
		}},
		anchors: map[string]string{"profile": "profile-form", "email": "email-change", "api-tokens": "my-tokens"},
		back:    fixedBack("/me/profile"),
	},
	"me_settings.html": {
		page: pagelayout.Page{ID: MySettingsPageID, Title: "My settings", Panels: []pagelayout.Panel{
			{ID: "display", Title: "Display"},
			{ID: "reminders", Title: "Reminders"},
			{ID: "connected-calendar", Title: "Connected calendar"},
			{ID: "sign-out", Title: "Sign-out"},
			{ID: "notification-prefs", Title: "Notifications"},
		}},
		back: fixedBack("/me/settings"),
	},
	"quick_create.html": {
		page: pagelayout.Page{ID: QuickCreatePageID, Title: "Quick create", Panels: []pagelayout.Panel{
			{ID: "module-items", Title: "From modules"},
			{ID: "new-records", Title: "New matter or person"},
			{ID: "log-time", Title: "Time"},
		}},
		back: fixedBack("/quick-create"),
		drop: func(c Chrome, _ any) map[string]bool {
			return map[string]bool{"module-items": len(c.ModuleQuickCreates) == 0, "log-time": !c.CanTime}
		},
	},
	"search.html": {
		page: pagelayout.Page{ID: SearchPageID, Title: "Search", Panels: []pagelayout.Panel{
			{ID: "search-box", Title: "Search"},
			{ID: "search-hits", Title: "Results"},
		}},
		back: keepQuery("q", "scope"),
		drop: func(_ Chrome, data any) map[string]bool {
			v, _ := data.(SearchView)
			return map[string]bool{"search-hits": v.Query == ""}
		},
	},
	"timers.html": {
		page: pagelayout.Page{ID: TimersPageID, Title: "Timers", Panels: []pagelayout.Panel{
			{ID: "timer-tools", Title: "Shortcuts"},
			{ID: "timer-list", Title: "Your timers"},
		}},
		back: fixedBack("/timers"),
	},
}

// ScreenPages is every arrangeable dashboard screen, for the core to register at start
// so GET /api/v1/layout-pages lists them and a layout form validates before first draw.
func ScreenPages() []pagelayout.Page {
	order := []string{"notifications.html", "help.html", "help_topic.html", "profile.html", "me_settings.html",
		"quick_create.html", "search.html", "timers.html"}
	out := make([]pagelayout.Page, 0, len(order))
	for _, name := range order {
		out = append(out, screenDecls[name].page)
	}
	return out
}

// screenPage is an arranged dashboard screen: the setup bar and the panels in the
// viewer's order, each drawn from the screen's data. Data is what the handler read.
type screenPage struct {
	ID     string
	Layout pagelayout.Arrangement
	Data   any
	Main   []screenCell
	Side   []screenCell
	Hidden []screenCell
}

// screenCell is one panel of a screen with its Customize buttons and drawn body.
type screenCell struct {
	P pagelayout.Placed
	pagelayout.Controls
	Anchor  string
	Editing bool
	Body    template.HTML
}

// arrangeScreen arranges the screen d for p and draws its shown panels with the shell
// c. A panel d drops for this request is left out of the arrangement and the setup
// bar's page, but stays declared, so a layout that names it keeps its place.
func (h *Handler) arrangeScreen(r *http.Request, p domain.Principal, c Chrome, d screenDecl, data any) (*screenPage, error) {
	if _, ok := h.Svc.pages.get(d.page.ID); !ok {
		if err := h.Svc.RegisterPage(d.page); err != nil {
			return nil, err
		}
	}
	var drop map[string]bool
	if d.drop != nil {
		drop = d.drop(c, data)
	}
	pg := pagelayout.Page{ID: d.page.ID, Title: d.page.Title}
	for _, panel := range d.page.Panels {
		if !drop[panel.ID] {
			pg.Panels = append(pg.Panels, panel)
		}
	}
	l, err := h.Arrange(r, p, pg, d.back(r))
	if err != nil {
		return nil, err
	}
	sp := &screenPage{ID: pg.ID, Layout: l, Data: data}
	v := view{Chrome: c, Page: data}
	cells := func(ps []pagelayout.Placed, draw bool) ([]screenCell, error) {
		out := make([]screenCell, len(ps))
		for i, pl := range ps {
			cell := screenCell{P: pl, Controls: l.Controls(pl, i, ps, c.CSRF), Anchor: pl.ID, Editing: l.Editing}
			if a, ok := d.anchors[pl.ID]; ok {
				cell.Anchor = a
			}
			if draw {
				var buf bytes.Buffer
				if err := h.execute(r, &buf, pg.ID+":"+pl.ID, v); err != nil {
					return nil, err
				}
				cell.Body = template.HTML(buf.String())
			}
			out[i] = cell
		}
		return out, nil
	}
	if sp.Main, err = cells(l.In("", false, false), true); err != nil {
		return nil, err
	}
	if sp.Side, err = cells(l.In("", true, false), true); err != nil {
		return nil, err
	}
	if sp.Hidden, err = cells(l.HiddenIn(""), false); err != nil {
		return nil, err
	}
	return sp, nil
}
