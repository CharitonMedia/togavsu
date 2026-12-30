package core

import (
	"bytes"
	"html/template"
	"net/http"
	"regexp"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/frame"
	"github.com/CharitonMedia/togavsu/internal/pasu"
)

// A meeting has a page of its own, because the page is what listens: with nothing else on it
// to press, nobody leaves it by accident.

type pasuMeetingPage struct {
	ID   domain.ID
	Bot  pasuRailBot
	Bots []pasuRailBot // who can listen, when a new one is to start
	Rows []pasuMeetingRow
	Why  string // why no meeting can start
}

// When is the firm's day and time of a meeting in the list.
func (r pasuMeetingRow) When() string {
	if at, err := domain.ParseUTC(r.StartedAt); err == nil {
		return at.In(r.zone).Format("Monday, January 2, 2006, 3:04 PM")
	}
	return ""
}

func (u *UI) pasuMeetingBot(r *http.Request, id domain.ID) pasuRailBot {
	out := pasuRailBot{Name: "Pasu", State: "idle", Face: pasuBotFaceOf(id, pasuBotFace{})}
	rows, err := u.App.pasuBotRows()
	if err != nil || id == "" {
		return out
	}
	if bot, found, err := rows.getBot(r.Context(), id); err == nil && found {
		out.ID, out.Name, out.Role, out.Face = bot.ID, bot.Name, bot.Role, pasuBotFaceOf(bot.ID, bot.Face)
	}
	return out
}

func (u *UI) pasuMeetingScreen(w http.ResponseWriter, r *http.Request) {
	p, ok := u.pasuPrincipal(w, r)
	if !ok {
		return
	}
	a, ctx := u.App, r.Context()
	if err := a.pasuMeetingGuard(ctx, p, false); err != nil {
		pasuError(w, r, err)
		return
	}
	page := pasuMeetingPage{ID: domain.ID(r.PathValue("meeting_id"))}
	if page.ID != "" {
		_, m, err := a.pasuMeetingFor(r, false)
		if err != nil {
			pasuError(w, r, err)
			return
		}
		page.Bot = u.pasuMeetingBot(r, m.BotID)
	} else {
		var err error
		if page.Rows, err = a.pasuMeetingsOf(ctx, p); err == nil {
			page.Why, err = a.pasuMeetingReady(ctx, p)
		}
		if err != nil {
			pasuError(w, r, err)
			return
		}
		zone := a.firmTime(ctx, a.now()).Location()
		for i := range page.Rows {
			page.Rows[i].zone = zone
		}
		rail := a.pasuRailFor(r, p, pasu.ReadSurfaces(ctx, a.Settings), pasuSelection{})
		page.Bots = append(rail.Mine, rail.Firm...)
	}
	var buf bytes.Buffer
	if err := pasuPageTemplate.ExecuteTemplate(&buf, "pasu-meeting-page", page); err != nil {
		pasuError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	frame.Write(w, r, frame.Page{Title: "Staff meeting", Area: "pasu", Body: template.HTML(buf.String())})
}

var pasuMeetingLink = regexp.MustCompile(`(?m)^` + pasuMeetingPath + `[0-9a-f-]{36}(#at-[0-9]+)?$`)

// Meeting is the place in the meeting that a task comes from, when a bot heard it in one.
func (c pasuCard) Meeting() string { return pasuMeetingLink.FindString(c.Description) }
