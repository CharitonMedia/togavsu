package core

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/CharitonMedia/togavsu/internal/access"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu"
)

// The bots stand at the left of every Pasu page: who they are, what they said last, and
// whether one waits for the person. All of it comes from the index rows, so a page opens no
// conversation and no run for it.

const (
	pasuRailPath   = "/pasu/rail"
	pasuRailCookie = "pasu_rail"
)

type pasuRailBot struct {
	ID         domain.ID
	Name, Role string
	Face       pasuBotFaceView
	// State is idle, working, asking or away, which are also the looks that a face has.
	State, Line, At, URL string
	Unread               int
	Current, CanEdit     bool
	Prompt               string // what it is told about itself; read for the open one only
}

type pasuRail struct {
	On           bool // the firm uses bots
	Chat         bool // and chat, which the bots answer in
	Width        string
	Mine, Firm   []pasuRailBot
	Bot          *pasuRailBot // the one whose chat is open
	Shapes       []string
	Colors       []string
	Ready        []pasuReadyBot
	Query        string // what the page asks for the list again with
	FirmEditor   bool
	conversation domain.ID
}

// pasuRailFor draws the list for a page. A list that can't be read is left out, because the
// page works without it.
func (a *App) pasuRailFor(r *http.Request, p domain.Principal, sw pasu.Surfaces, sel pasuSelection) pasuRail {
	rail := pasuRail{On: sw.Bots, Chat: sw.Chat, Shapes: pasuBotShapes, Colors: pasuBotColors, Ready: pasuReadyBots, FirmEditor: pasuChatIsAdmin(p)}
	if !sw.Bots {
		return rail
	}
	if c, err := r.Cookie(pasuRailCookie); err == nil && slices.Contains([]string{"slim", "wide"}, c.Value) {
		rail.Width = c.Value
	}
	if sel.Tab == pasuChat {
		rail.conversation = domain.ID(r.URL.Query().Get("conversation"))
	}
	if err := a.fillPasuRail(r.Context(), p, &rail, domain.ID(sel.Bot), sel.Tab); err != nil {
		log.Printf("core: the list of bots could not be read: %v", err)
	}
	if rail.Bot != nil {
		if rows, err := a.pasuBotRows(); err == nil {
			if bot, found, err := rows.getBot(r.Context(), rail.Bot.ID); err == nil && found {
				rail.Bot.Prompt = pasuBotChatPrompt(bot)
			}
		}
	}
	return rail
}

func (a *App) fillPasuRail(ctx context.Context, p domain.Principal, rail *pasuRail, open domain.ID, tab string) error {
	rows, err := a.pasuBotRows()
	if err != nil {
		return err
	}
	bots, err := rows.getIndex(ctx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(bots, func(b pasuBotIndexEntry) bool {
		return b.Kind == "personal" && b.IsDefault && b.OwnerID == p.UserID
	}) {
		pol, err := rows.getPolicy(ctx)
		if err != nil {
			return err
		}
		if _, err := rows.ensureDefaultPersonal(ctx, p.UserID, pol); err != nil {
			return err
		}
		if bots, err = rows.getIndex(ctx); err != nil {
			return err
		}
	}
	runs, err := rows.getRunIndex(ctx)
	if err != nil {
		return err
	}
	var chats []pasuChatIndexEntry
	if rail.Chat {
		chatRows, err := a.pasuChatRows()
		if err != nil {
			return err
		}
		if chats, err = chatRows.getIndex(ctx); err != nil {
			return err
		}
	}

	now := a.now()
	zone, _ := domain.LoadZone("")
	if a.Settings != nil {
		if name, err := a.Settings.Get(ctx, "firm.time_zone"); err == nil {
			if at, err := domain.LoadZone(name); err == nil {
				zone = at
			}
		}
	}
	gate := access.Gate{Policy: a.Practice.Policy}
	matters := map[string]bool{"": true}
	may := func(matter string) bool {
		ok, known := matters[matter]
		if !known {
			ok = gate.VisibleMatter(ctx, p, domain.ID(matter)) == nil
			matters[matter] = ok
		}
		return ok
	}

	last, unread, writing := map[domain.ID]pasuChatIndexEntry{}, map[domain.ID]int{}, map[domain.ID]bool{}
	for _, e := range chats { // the newest first
		if e.ID == rail.conversation && e.BotID != "" && e.OwnerID == p.UserID && !e.trashed() {
			open = e.BotID
		} else if e.ID == rail.conversation {
			open = "" // a conversation without a bot, or a colleague's
		}
		if e.BotID == "" || e.OwnerID != p.UserID || e.trashed() || e.Messages == none || !may(e.MatterID) {
			continue
		}
		if _, known := last[e.BotID]; !known {
			last[e.BotID] = e
		}
		unread[e.BotID] += e.Unread
		if e.Writing && now.Sub(time.UnixMicro(e.UpdatedAt)) < domain.PasuBotWritesFor {
			writing[e.BotID] = true
		}
	}
	asking, working := map[domain.ID]bool{}, map[domain.ID]bool{}
	for _, run := range runs {
		switch run.State {
		case "awaiting_approval":
			if a.pasuBotRunVisible(ctx, p, pasuBotRunRecord{ActorID: run.ActorID, BotKind: run.BotKind, MatterID: run.MatterID}) {
				asking[run.BotID] = true
			}
		case "queued", "running":
			working[run.BotID] = working[run.BotID] || run.ActorID == p.UserID
		}
	}

	for _, e := range bots {
		if !pasuBotIndexVisible(p, e) || e.Archived && e.ID != open {
			continue
		}
		if e.Face.Shape == "" {
			// From before faces: the entry has neither the face nor the role yet.
			if rec, found, err := rows.getBot(ctx, e.ID); err == nil && found {
				e.Role, e.Face = rec.Role, rec.Face
			}
		}
		b := pasuRailBot{ID: e.ID, Name: e.Name, Role: e.Role, Face: pasuBotFaceOf(e.ID, e.Face), State: "idle",
			Unread: unread[e.ID], CanEdit: a.pasuBotCanEdit(p, pasuBotRecord{Kind: e.Kind, OwnerID: e.OwnerID})}
		q := url.Values{"view": {pasuChat}, "bot": {string(e.ID)}}
		if chat, known := last[e.ID]; known {
			b.Line, b.At = chat.Snippet, pasuRailTime(time.UnixMicro(chat.UpdatedAt), now, zone)
			q.Set("conversation", string(chat.ID))
		}
		switch {
		case !e.Enabled:
			b.State, b.Line, b.At = "away", "Paused", ""
			if e.Archived {
				b.Line = "Archived"
			}
		case asking[e.ID]:
			b.State, b.Line = "asking", "Waits for your answer"
			q = url.Values{"view": {pasuBots}, "bot": {string(e.ID)}} // where the answer is given
		case working[e.ID] || writing[e.ID]:
			b.State, b.Line, b.At = "working", "Working on it", ""
		}
		if !rail.Chat {
			q = url.Values{"view": {pasuBots}, "bot": {string(e.ID)}}
		}
		b.URL = pasuPath + "?" + q.Encode()
		b.Current = e.ID == open && (tab == pasuChat || tab == pasuBots)
		if b.Current {
			b.Unread = none
			if tab == pasuChat {
				at := b
				rail.Bot = &at
			}
		}
		if e.Archived {
			continue
		}
		if e.Kind == "firm" {
			rail.Firm = append(rail.Firm, b)
		} else {
			rail.Mine = append(rail.Mine, b)
		}
	}
	rail.Query = url.Values{"view": {tab}, "bot": {string(open)}}.Encode()
	return nil
}

// pasuRailTime is short: a time today, then the day.
func pasuRailTime(at, now time.Time, zone *time.Location) string {
	at, now = at.In(zone), now.In(zone)
	day := func(t time.Time) string { return t.Format(time.DateOnly) }
	switch day(at) {
	case day(now):
		return at.Format(time.Kitchen)
	case day(now.AddDate(none, none, -oneTask)):
		return "Yesterday"
	}
	return at.Format("Jan 2")
}

// pasuRailPage answers a page that asks for the list again. It asks by itself, so asking
// doesn't keep anyone signed in.
func (u *UI) pasuRailPage(w http.ResponseWriter, r *http.Request) {
	p, err := u.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := u.App.pasuBotGuard(r.Context(), p, false); err != nil {
		writeErr(w, err)
		return
	}
	rail := pasuRail{Chat: pasu.ReadSurfaces(r.Context(), u.App.Settings).Chat}
	q := r.URL.Query()
	if err := u.App.fillPasuRail(r.Context(), p, &rail, domain.ID(q.Get("bot")), q.Get("view")); err != nil {
		writeErr(w, err)
		return
	}
	var buf bytes.Buffer
	if err := pasuPageTemplate.ExecuteTemplate(&buf, "pasu-rail-bots", rail); err != nil {
		writeErr(w, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	_, _ = w.Write(buf.Bytes())
}
