package core

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu"
	"github.com/CharitonMedia/togavsu/internal/pasumeeting"
	"github.com/CharitonMedia/togavsu/internal/pasutasks"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// Meeting mode: a person tells a bot that a staff meeting starts, and the bot listens through
// that person's phone or computer. While the meeting goes on it puts each assignment on the
// board, for whoever has to do it. Starting it is the person's yes to those cards, for that
// one meeting, so nothing else that a bot hears ends up on the board by itself.
//
// The sound comes in pieces of about a minute. A piece is kept, sealed, until it is words, and
// then it is gone; the words stay with the meeting.

const (
	pasuMeetingsPrefix   = "pasu.private.meetings."
	pasuMeetingsIndexKey = pasuMeetingsPrefix + "index"

	pasuMeetingOn     = "on"
	pasuMeetingEnding = "ending"
	pasuMeetingDone   = "done"

	// pasuMeetingRound is the piece in which everybody says who they are.
	pasuMeetingRound = none
	pasuMeetingPath  = "/pasu/meetings/"
	pasuMeetingLane  = "maybe"
)

func pasuMeetingKey(id domain.ID) string { return pasuMeetingsPrefix + "m." + string(id) }

func pasuMeetingSoundKey(id domain.ID, n int) string {
	return pasuMeetingsPrefix + "sound." + string(id) + "." + strconv.Itoa(n)
}

// pasuMeetingPiece is one stretch of the meeting's sound. At and Long are in seconds.
type pasuMeetingPiece struct {
	N    int     `json:"n"`
	At   float64 `json:"at"`
	Long float64 `json:"long"`
	Name string  `json:"name"`
	// Heard means that it is words by now, or that it held no sound.
	Heard bool `json:"heard,omitempty"`
}

type pasuMeeting struct {
	ID        domain.ID `json:"id"`
	OwnerID   domain.ID `json:"owner_id"`
	BotID     domain.ID `json:"bot_id,omitempty"`
	BotName   string    `json:"bot_name,omitempty"`
	Title     string    `json:"title"`
	State     string    `json:"state"`
	Version   int64     `json:"version"`
	StartedAt int64     `json:"started_at"`
	SeenAt    int64     `json:"seen_at"` // when its page was last heard from
	EndedAt   int64     `json:"ended_at,omitempty"`
	// Alone means that it ended by itself, because nothing came from its page any more.
	Alone bool `json:"alone,omitempty"`
	// Rest are the pieces that the page still had to send when it ended.
	Rest   []int               `json:"rest,omitempty"`
	Pieces []pasuMeetingPiece  `json:"pieces,omitempty"`
	Spans  []pasumeeting.Span  `json:"spans,omitempty"`
	Voices []pasumeeting.Voice `json:"voices,omitempty"`
	Lines  []pasumeeting.Line  `json:"lines,omitempty"`
	Cards  []pasumeeting.Card  `json:"cards,omitempty"`
	// Summary is what was reported and decided, from the reading at the end.
	Summary []string `json:"summary,omitempty"`
	// Told means that whoever started it heard that it is written up.
	Told bool `json:"told,omitempty"`
	// Problem says in plain words what the bot waits for. Fails counts how often in a row.
	Problem string `json:"problem,omitempty"`
	Fails   int    `json:"fails,omitempty"`
	TryAt   int64  `json:"try_at,omitempty"`
}

type pasuMeetingEntry struct {
	ID        domain.ID   `json:"id"`
	OwnerID   domain.ID   `json:"owner_id"`
	Title     string      `json:"title"`
	State     string      `json:"state"`
	StartedAt int64       `json:"started_at"`
	People    []domain.ID `json:"people,omitempty"`
}

// people are the staff who were heard in it or got something to do.
func (m pasuMeeting) people() []domain.ID {
	var out []domain.ID
	add := func(id domain.ID) {
		if id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	for _, v := range m.Voices {
		add(v.UserID)
	}
	for _, c := range m.Cards {
		if !c.Off {
			add(c.Who)
		}
	}
	return out
}

// missing is how many of the pieces that the page still had at the end aren't here yet.
func (m pasuMeeting) missing() int {
	left := none
	for _, n := range m.Rest {
		if m.piece(n) == nil {
			left++
		}
	}
	return left
}

func (m *pasuMeeting) piece(n int) *pasuMeetingPiece {
	for i := range m.Pieces {
		if m.Pieces[i].N == n {
			return &m.Pieces[i]
		}
	}
	return nil
}

type pasuMeetingRows struct {
	rows *settings.SealingStore
	now  func() time.Time
}

// pasuMeetingRows joins the transaction on ctx, so that a card and the meeting's word of it are
// written together or not at all.
func (a *App) pasuMeetingRows(ctx context.Context) (*pasuMeetingRows, error) {
	var rows settings.Store = db.SettingsStore{DB: a.Pool, Dialect: "postgres"}
	if tx := audit.Tx(ctx, a.Pool); tx != nil {
		rows = db.SettingsInTx(tx, "postgres")
	}
	sealed, err := settings.NewSealingStore(rows, a.setupKey, func(k string) bool { return strings.HasPrefix(k, pasuMeetingsPrefix) })
	if err != nil {
		return nil, err
	}
	return &pasuMeetingRows{rows: sealed, now: a.now}, nil
}

func (s *pasuMeetingRows) get(ctx context.Context, tx settings.Store, id domain.ID) (pasuMeeting, error) {
	var m pasuMeeting
	raw, found, err := tx.Get(ctx, pasuMeetingKey(id))
	if err != nil {
		return m, err
	}
	if !found {
		return m, domain.NotFound("meeting")
	}
	return m, json.Unmarshal([]byte(raw), &m)
}

func (s *pasuMeetingRows) index(ctx context.Context, tx settings.Store) ([]pasuMeetingEntry, error) {
	var out []pasuMeetingEntry
	raw, found, err := tx.Get(ctx, pasuMeetingsIndexKey)
	if err != nil || !found {
		return nil, err
	}
	return out, json.Unmarshal([]byte(raw), &out)
}

func (s *pasuMeetingRows) put(ctx context.Context, tx settings.Store, actor domain.ID, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return tx.Put(ctx, key, string(raw), s.now(), actor)
}

// keep writes a meeting and its line in the list.
func (s *pasuMeetingRows) keep(ctx context.Context, tx settings.Store, m *pasuMeeting) error {
	list, err := s.index(ctx, tx)
	if err != nil {
		return err
	}
	entry := pasuMeetingEntry{ID: m.ID, OwnerID: m.OwnerID, Title: m.Title, State: m.State, StartedAt: m.StartedAt, People: m.people()}
	at := slices.IndexFunc(list, func(e pasuMeetingEntry) bool { return e.ID == m.ID })
	if at < none {
		list = append([]pasuMeetingEntry{entry}, list...)
	} else {
		list[at] = entry
	}
	m.Version++
	if err := s.put(ctx, tx, m.OwnerID, pasuMeetingsIndexKey, list); err != nil {
		return err
	}
	return s.put(ctx, tx, m.OwnerID, pasuMeetingKey(m.ID), m)
}

// changePasuMeeting changes a meeting with its rows held. The list's row is always taken first.
func (a *App) changePasuMeeting(ctx context.Context, id domain.ID, fn func(context.Context, settings.Store, *pasuMeeting) error) (pasuMeeting, error) {
	var out pasuMeeting
	err := audit.WithTx(ctx, a.Pool, func(ctx context.Context) error {
		ctx = db.SettingsReadInTx(ctx, a.Pool, audit.Tx(ctx, a.Pool))
		s, err := a.pasuMeetingRows(ctx)
		if err != nil {
			return err
		}
		if _, err := s.index(ctx, s.rows); err != nil {
			return err
		}
		m, err := s.get(ctx, s.rows, id)
		if err != nil {
			return err
		}
		if err := fn(ctx, s.rows, &m); err != nil {
			return err
		}
		out = m
		return s.keep(ctx, s.rows, &out)
	})
	return out, err
}

// ---------------------------------------------------------------- who may

func (a *App) pasuMeetingGuard(ctx context.Context, p domain.Principal, write bool) error {
	if err := a.pasuBotGuard(ctx, p, write); err != nil {
		return err
	}
	if err := pasu.Require(ctx, a.Settings, pasu.KanbanInbox); err != nil {
		return err
	}
	if write && p.Source != domain.SourceUI {
		return domain.Forbidden("only a person who is signed in can start or change a meeting")
	}
	return nil
}

// pasuMeetingSees: whoever started it, an administrator, and those who were in it.
func pasuMeetingSees(p domain.Principal, owner domain.ID, people []domain.ID) bool {
	return p.UserID == owner || p.HasRole(domain.RoleAdmin) || slices.Contains(people, p.UserID)
}

func pasuMeetingRuns(p domain.Principal, m pasuMeeting) bool {
	return p.UserID == m.OwnerID || p.HasRole(domain.RoleAdmin)
}

// pasuMeetingFor loads the meeting in the path for whoever asks. run asks for the right to
// change it too.
func (a *App) pasuMeetingFor(r *http.Request, run bool) (domain.Principal, pasuMeeting, error) {
	p, err := a.principal(r)
	if err != nil {
		return p, pasuMeeting{}, err
	}
	if err := a.pasuMeetingGuard(r.Context(), p, run); err != nil {
		return p, pasuMeeting{}, err
	}
	s, err := a.pasuMeetingRows(r.Context())
	if err != nil {
		return p, pasuMeeting{}, err
	}
	m, err := s.get(r.Context(), s.rows, pasuID(r, "meeting_id"))
	switch {
	case err != nil:
		return p, m, err
	case !pasuMeetingSees(p, m.OwnerID, m.people()):
		return p, pasuMeeting{}, domain.NotFound("meeting")
	case run && !pasuMeetingRuns(p, m):
		return p, m, domain.Forbidden("only the person who started the meeting can change it")
	}
	return p, m, nil
}

// pasuMeetingReady says in plain words what is missing before a bot can listen; empty when
// nothing is. It is asked before anybody talks for nothing.
func (a *App) pasuMeetingReady(ctx context.Context, p domain.Principal) (string, error) {
	where := " Ask an administrator to choose one on the AI page."
	if p.HasRole(domain.RoleAdmin) {
		where = " Choose one on the AI page, under Which model does what."
	}
	switch {
	case demo.Enabled:
		return demo.Unavailable, nil
	case a.DocTender == nil || !a.DocTender.CanHearMeetings():
		return "This server can't read recordings, because ffmpeg is not installed on it.", nil
	}
	hears, reads, err := a.DocTender.MeetingRoute(ctx)
	switch {
	case errors.Is(err, doctender.ErrNoAI) && hears.Model == "":
		return "No model is set for recordings yet, and it is the one that hears a meeting." + where, nil
	case errors.Is(err, doctender.ErrNoAI):
		return "No model is set for everyday work or staff meetings yet." + where, nil
	case err != nil:
		return "", err
	}
	store, err := a.inferenceStoreForContext(ctx)
	if err != nil {
		return "", err
	}
	r, err := store.Current(ctx)
	if err != nil {
		return "", err
	}
	for _, rt := range []doctender.Route{hears, reads} {
		id, ok := doctender.ConnectionID(rt.Provider)
		if !ok {
			continue
		}
		at, err := aiConnection(r, id)
		if err != nil || !r.ClientFiles(r.Connections[at]) {
			return r.Name(id) + " may not read client files, and a staff meeting names clients." + strings.Replace(where, "choose one", "allow it", oneTask), nil
		}
	}
	return "", nil
}

// ---------------------------------------------------------------- what the page asks for

func (a *App) pasuMeetingRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/pasu/meetings", a.pasuMeetingList)
	m.HandleFunc("POST /api/v1/pasu/meetings", a.pasuMeetingStart)
	m.HandleFunc("GET /api/v1/pasu/meetings/{meeting_id}", a.pasuMeetingGet)
	m.HandleFunc("DELETE /api/v1/pasu/meetings/{meeting_id}", a.pasuMeetingDelete)
	m.HandleFunc("PUT /api/v1/pasu/meetings/{meeting_id}/pieces/{piece}", a.pasuMeetingHear)
	m.HandleFunc("POST /api/v1/pasu/meetings/{meeting_id}/voices", a.pasuMeetingVoices)
	m.HandleFunc("POST /api/v1/pasu/meetings/{meeting_id}/end", a.pasuMeetingEnd)
	m.HandleFunc("POST /api/v1/pasu/meetings/{meeting_id}/cards", a.pasuMeetingCards)
}

type pasuMeetingRow struct {
	ID        domain.ID `json:"id"`
	Title     string    `json:"title"`
	State     string    `json:"state"`
	StartedAt string    `json:"started_at"`
	Mine      bool      `json:"mine"`
	zone      *time.Location
}

func (a *App) pasuMeetingsOf(ctx context.Context, p domain.Principal) ([]pasuMeetingRow, error) {
	s, err := a.pasuMeetingRows(ctx)
	if err != nil {
		return nil, err
	}
	list, err := s.index(ctx, s.rows)
	if err != nil {
		return nil, err
	}
	out := []pasuMeetingRow{}
	for _, e := range list {
		if pasuMeetingSees(p, e.OwnerID, e.People) {
			out = append(out, pasuMeetingRow{ID: e.ID, Title: e.Title, State: e.State, StartedAt: domain.FormatUTC(time.UnixMicro(e.StartedAt)), Mine: e.OwnerID == p.UserID})
		}
	}
	return out, nil
}

func (a *App) pasuMeetingList(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err == nil {
		err = a.pasuMeetingGuard(r.Context(), p, false)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	out, err := a.pasuMeetingsOf(r.Context(), p)
	pasuResult(w, map[string]any{"meetings": out}, err)
}

func (a *App) pasuMeetingStart(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err == nil {
		err = a.pasuMeetingGuard(r.Context(), p, true)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		BotID domain.ID `json:"bot_id"`
		Title string    `json:"title"`
	}
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	m, err := a.startPasuMeeting(r.Context(), p, in.BotID, in.Title)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, a.pasuMeetingView(r.Context(), p, m, none))
}

// startPasuMeeting begins one. A bot that the person can't use never listens for them.
func (a *App) startPasuMeeting(ctx context.Context, p domain.Principal, bot domain.ID, title string) (pasuMeeting, error) {
	why, err := a.pasuMeetingReady(ctx, p)
	if err != nil {
		return pasuMeeting{}, err
	}
	if why != "" {
		return pasuMeeting{}, domain.Conflict(why)
	}
	title = cmp.Or(strings.Join(strings.Fields(title), " "), "Staff meeting")
	if len([]rune(title)) > domain.PasuMeetingTitleMaxChars {
		return pasuMeeting{}, domain.Invalid("title", "give the meeting a name of up to 120 characters")
	}
	id, err := domain.NewID()
	if err != nil {
		return pasuMeeting{}, err
	}
	now := domain.UnixMicroUTC(a.now())
	m := pasuMeeting{ID: id, OwnerID: p.UserID, Title: title, State: pasuMeetingOn, StartedAt: now, SeenAt: now}
	if bot != "" {
		rows, err := a.pasuBotRows()
		if err != nil {
			return m, err
		}
		rec, found, err := rows.getBot(ctx, bot)
		if err != nil {
			return m, err
		}
		if !found || !a.pasuBotVisible(p, rec) {
			return m, domain.NotFound("bot")
		}
		m.BotID, m.BotName = rec.ID, rec.Name
	}
	return m, audit.WithTx(ctx, a.Pool, func(ctx context.Context) error {
		s, err := a.pasuMeetingRows(ctx)
		if err != nil {
			return err
		}
		return s.keep(ctx, s.rows, &m)
	})
}

type pasuMeetingLineView struct {
	At    float64 `json:"at"`
	Voice string  `json:"voice"`
	Who   string  `json:"who"`
	Text  string  `json:"text"`
}

type pasuMeetingVoiceView struct {
	Voice  string    `json:"voice"`
	UserID domain.ID `json:"user_id"`
	Name   string    `json:"name"`
	Said   string    `json:"said"`
}

type pasuMeetingCardView struct {
	ID     domain.ID `json:"id"`
	TaskID domain.ID `json:"task_id"`
	// Title, Who, Due and State are the task's as it stands on the board now.
	Title   string    `json:"title"`
	Who     domain.ID `json:"who"`
	WhoName string    `json:"who_name"`
	Due     string    `json:"due"`
	State   string    `json:"state"`
	Quote   string    `json:"quote"`
	By      string    `json:"by"`
	At      float64   `json:"at"`
	Maybe   bool      `json:"maybe"`
	Why     string    `json:"why"`
	Again   bool      `json:"again"`
	Off     bool      `json:"off"`
}

type pasuMeetingPersonView struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Initials string `json:"initials"`
	Tint     string `json:"tint"` // the color that this person has on the board
}

type pasuMeetingView struct {
	ID        domain.ID               `json:"id"`
	Title     string                  `json:"title"`
	State     string                  `json:"state"`
	Version   int64                   `json:"version"`
	BotID     domain.ID               `json:"bot_id"`
	BotName   string                  `json:"bot_name"`
	StartedAt string                  `json:"started_at"`
	EndedAt   string                  `json:"ended_at"`
	Runs      bool                    `json:"runs"` // whoever asks may change it
	Pieces    []int                   `json:"pieces"`
	Waiting   int                     `json:"waiting"` // pieces that aren't words yet
	Missing   int                     `json:"missing"` // pieces that its page still has
	Problem   string                  `json:"problem"`
	RoundDone bool                    `json:"round_done"`
	Voices    []pasuMeetingVoiceView  `json:"voices"`
	LineCount int                     `json:"line_count"`
	Lines     []pasuMeetingLineView   `json:"lines"`
	Cards     []pasuMeetingCardView   `json:"cards"`
	Summary   []string                `json:"summary"`
	Staff     []pasuMeetingPersonView `json:"staff"`
	// Elapsed is how many seconds ago it started, by the server's clock.
	Elapsed float64 `json:"elapsed"`
}

func (a *App) pasuMeetingStaff(ctx context.Context) ([]pasumeeting.Person, error) {
	staff, err := a.matterStaff(ctx)
	out := []pasumeeting.Person{}
	for _, s := range staff {
		out = append(out, pasumeeting.Person{ID: s.ID, Name: s.Name})
	}
	return out, err
}

// pasuMeetingView shows a meeting from line from on, with each card as its task stands now.
func (a *App) pasuMeetingView(ctx context.Context, p domain.Principal, m pasuMeeting, from int) pasuMeetingView {
	members, _ := a.matterStaff(ctx)
	var staff []pasumeeting.Person
	for _, s := range members {
		staff = append(staff, pasumeeting.Person{ID: s.ID, Name: s.Name})
	}
	facts := pasumeeting.Meeting{Staff: staff, Voices: m.Voices}
	name := func(id domain.ID) string {
		for _, s := range staff {
			if s.ID == id {
				return s.Name
			}
		}
		return ""
	}
	v := pasuMeetingView{ID: m.ID, Title: m.Title, State: m.State, Version: m.Version, BotID: m.BotID, BotName: cmp.Or(m.BotName, "Pasu"),
		StartedAt: domain.FormatUTC(time.UnixMicro(m.StartedAt)), Runs: pasuMeetingRuns(p, m), Problem: m.Problem, LineCount: len(m.Lines),
		Pieces: []int{}, Voices: []pasuMeetingVoiceView{}, Lines: []pasuMeetingLineView{}, Cards: []pasuMeetingCardView{}, Summary: m.Summary, Staff: []pasuMeetingPersonView{},
		Elapsed: a.now().Sub(time.UnixMicro(m.StartedAt)).Seconds()}
	people := pasuPeople(members)
	for _, s := range members {
		one := people[s.ID]
		v.Staff = append(v.Staff, pasuMeetingPersonView(one))
	}
	if v.Summary == nil {
		v.Summary = []string{}
	}
	if m.EndedAt > int64(none) {
		v.EndedAt = domain.FormatUTC(time.UnixMicro(m.EndedAt))
	}
	for _, piece := range m.Pieces {
		v.Pieces = append(v.Pieces, piece.N)
		if !piece.Heard {
			v.Waiting++
		}
		v.RoundDone = v.RoundDone || piece.N == pasuMeetingRound && piece.Heard
	}
	if m.State == pasuMeetingEnding {
		v.Missing = m.missing()
	}
	for _, voice := range m.Voices {
		v.Voices = append(v.Voices, pasuMeetingVoiceView{Voice: voice.Voice, UserID: voice.UserID, Name: name(voice.UserID), Said: voice.Said})
	}
	for _, l := range m.Lines[min(max(from, none), len(m.Lines)):] {
		v.Lines = append(v.Lines, pasuMeetingLineView{At: l.At, Voice: l.Voice, Who: facts.Speaker(l.Voice), Text: l.Text})
	}
	for _, c := range m.Cards {
		card := pasuMeetingCardView{ID: c.ID, TaskID: c.TaskID, Title: c.Title, Who: c.Who, Due: c.Due, State: "open", Quote: c.Quote, By: facts.Speaker(c.By),
			At: c.At, Maybe: c.Maybe(), Why: c.Doubt(), Again: c.Again, Off: c.Off}
		if t, err := a.PasuTasks.Get(ctx, p, c.TaskID); err == nil {
			card.Title, card.Due, card.State, card.Who = t.Title, t.DueOn, t.State, ""
			if t.AssigneeID != nil {
				card.Who = *t.AssigneeID
			}
			card.Maybe = c.Maybe() && t.Lane == pasuMeetingLane
		}
		card.WhoName = name(card.Who)
		v.Cards = append(v.Cards, card)
	}
	return v
}

func (a *App) pasuMeetingGet(w http.ResponseWriter, r *http.Request) {
	p, m, err := a.pasuMeetingFor(r, false)
	if err != nil {
		writeErr(w, err)
		return
	}
	from := none
	if raw := r.URL.Query().Get("from_line"); raw != "" {
		if from, err = strconv.Atoi(raw); err != nil || from < none {
			writeErr(w, domain.Invalid("from_line", "give the number of lines that you have already"))
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, a.pasuMeetingView(r.Context(), p, m, from))
}

// pasuMeetingDelete takes the words away for good. The tasks stay on the board.
func (a *App) pasuMeetingDelete(w http.ResponseWriter, r *http.Request) {
	_, m, err := a.pasuMeetingFor(r, true)
	if err == nil && m.State != pasuMeetingDone {
		err = domain.Conflict("end the meeting first")
	}
	if err == nil {
		err = audit.WithTx(r.Context(), a.Pool, func(ctx context.Context) error {
			s, err := a.pasuMeetingRows(ctx)
			if err != nil {
				return err
			}
			list, err := s.index(ctx, s.rows)
			if err != nil {
				return err
			}
			list = slices.DeleteFunc(list, func(e pasuMeetingEntry) bool { return e.ID == m.ID })
			if err := s.put(ctx, s.rows, m.OwnerID, pasuMeetingsIndexKey, list); err != nil {
				return err
			}
			for _, piece := range m.Pieces {
				if err := s.rows.Delete(ctx, pasuMeetingSoundKey(m.ID, piece.N)); err != nil {
					return err
				}
			}
			return s.rows.Delete(ctx, pasuMeetingKey(m.ID))
		})
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

// pasuMeetingHear takes one piece of the sound. The page sends it again until it hears back,
// so a piece that is here already is only confirmed.
func (a *App) pasuMeetingHear(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_, m, err := a.pasuMeetingFor(r, true)
	if err != nil {
		writeErr(w, err)
		return
	}
	n, err := strconv.Atoi(r.PathValue("piece"))
	if err != nil || n < none || n > domain.PasuMeetingPiecesMax {
		writeErr(w, domain.NotFound("piece"))
		return
	}
	at, long, err := pasuMeetingWhen(r.URL.Query())
	if err != nil {
		writeErr(w, err)
		return
	}
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	ending, known := pasuVoiceFiles[kind]
	if !known {
		writeErr(w, domain.Invalid("audio", "Send a recording as audio/webm, audio/mp4, audio/ogg, audio/mpeg or audio/wav."))
		return
	}
	sound, err := io.ReadAll(http.MaxBytesReader(w, r.Body, domain.PasuMeetingPieceMaxBytes))
	var tooLong *http.MaxBytesError
	switch {
	case errors.As(err, &tooLong):
		writeErr(w, domain.Invalid("audio", "That piece is too long. Send about a minute at a time."))
		return
	case err != nil:
		writeErr(w, domain.Invalid("audio", "The recording did not arrive whole. Try again."))
		return
	case len(sound) == none:
		writeErr(w, domain.Invalid("audio", "The recording is empty."))
		return
	}
	saved, err := a.changePasuMeeting(ctx, m.ID, func(ctx context.Context, tx settings.Store, m *pasuMeeting) error {
		m.SeenAt = domain.UnixMicroUTC(a.now())
		if m.piece(n) != nil {
			return nil
		}
		if err := a.reopenPasuMeeting(m); err != nil {
			return err
		}
		m.Pieces = append(m.Pieces, pasuMeetingPiece{N: n, At: at, Long: long, Name: "piece" + ending})
		slices.SortFunc(m.Pieces, func(x, y pasuMeetingPiece) int { return cmp.Compare(x.N, y.N) })
		return tx.Put(ctx, pasuMeetingSoundKey(m.ID, n), base64.StdEncoding.EncodeToString(sound), a.now(), m.OwnerID)
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	a.workOnPasuMeeting(saved.ID)
	writeJSON(w, http.StatusOK, map[string]any{"piece": n, "state": saved.State})
}

// reopenPasuMeeting takes a meeting up again for sound that comes after its end: a phone that
// slept or had no connection brings it when it can. One that ended by itself goes on, because
// nobody said that it is over.
func (a *App) reopenPasuMeeting(m *pasuMeeting) error {
	now := a.now()
	switch {
	case m.State == pasuMeetingOn, m.State == pasuMeetingEnding && !m.Alone:
		return nil
	case now.Sub(time.UnixMicro(m.EndedAt)) > domain.PasuMeetingGiveUp:
		return domain.Conflict("This meeting is over.")
	case m.Alone && now.Sub(time.UnixMicro(m.StartedAt)) < domain.PasuMeetingLong:
		m.State, m.EndedAt = pasuMeetingOn, int64(none)
	default:
		m.State, m.EndedAt = pasuMeetingEnding, domain.UnixMicroUTC(now)
	}
	m.Alone = false
	return nil
}

// pasuMeetingWhen reads when a piece began and how long it is, in seconds.
func pasuMeetingWhen(q url.Values) (at, long float64, err error) {
	at, err = strconv.ParseFloat(q.Get("at"), 64)
	if err == nil {
		long, err = strconv.ParseFloat(q.Get("seconds"), 64)
	}
	// Not a number is neither, so it is refused too.
	if err != nil || !(at >= float64(none) && at <= 2*domain.PasuMeetingLong.Seconds()) || !(long > float64(none) && long <= domain.PasuMeetingPieceMaxSeconds) {
		return 0, 0, domain.Invalid("at", "say when the piece began and how many seconds it lasts, up to 180")
	}
	return at, long, nil
}

// pasuMeetingVoices says whose voice is whose. What a voice took on goes to its owner, unless
// the card has somebody.
func (a *App) pasuMeetingVoices(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, m, err := a.pasuMeetingFor(r, true)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Voice  string    `json:"voice"`
		UserID domain.ID `json:"user_id"`
	}
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	staff, err := a.pasuMeetingStaff(ctx)
	if err != nil {
		writeErr(w, err)
		return
	}
	if in.UserID != "" && !slices.ContainsFunc(staff, func(s pasumeeting.Person) bool { return s.ID == in.UserID }) {
		writeErr(w, domain.Invalid("user_id", "choose somebody on the staff"))
		return
	}
	saved, err := a.changePasuMeeting(ctx, m.ID, func(ctx context.Context, _ settings.Store, m *pasuMeeting) error {
		at := slices.IndexFunc(m.Voices, func(v pasumeeting.Voice) bool { return v.Voice == in.Voice })
		if at < none {
			return domain.NotFound("voice")
		}
		m.Voices[at].UserID, m.Voices[at].By = in.UserID, "person"
		for i := range m.Cards {
			if c := &m.Cards[i]; in.UserID != "" && c.Took && c.By == in.Voice && c.NoWho != "" && !c.Off {
				if err := a.givePasuMeetingCard(ctx, p, m, c, in.UserID, false); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.pasuMeetingView(ctx, p, saved, none))
}

// givePasuMeetingCard gives a card to somebody. Without over it leaves one alone that has
// somebody by now.
func (a *App) givePasuMeetingCard(ctx context.Context, p domain.Principal, m *pasuMeeting, c *pasumeeting.Card, who domain.ID, over bool) error {
	t, err := a.PasuTasks.Get(ctx, p, c.TaskID)
	if err != nil {
		return err
	}
	if t.AssigneeID == nil || over {
		to := &who
		if who == "" {
			to = nil
		}
		assign := a.PasuTasks.AssignUntold // they hear of it once, at the end
		if m.State == pasuMeetingDone {
			assign = a.PasuTasks.Assign
		}
		if t, err = assign(ctx, p, t.ID, t.Version, to); err != nil {
			return err
		}
		if c.Who = who; m.State == pasuMeetingDone {
			c.Told = c.Holder() // just now
		}
	}
	c.NoWho = ""
	if !c.Maybe() && t.Lane == pasuMeetingLane {
		lane := "todo"
		if t, err = a.PasuTasks.Update(ctx, p, t.ID, pasutasks.Edit{Version: t.Version, Lane: &lane}); err != nil {
			return err
		}
	}
	c.Version = t.Version
	return nil
}

// pasuMeetingEnd stops the listening. What was said is read once more, and then everybody who
// got something hears of it once.
func (a *App) pasuMeetingEnd(w http.ResponseWriter, r *http.Request) {
	p, m, err := a.pasuMeetingFor(r, true)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Rest []int `json:"rest"` // the pieces that the page has yet to send
		Now  bool  `json:"now"`  // without what isn't words yet
	}
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if len(in.Rest) > domain.PasuMeetingPiecesMax {
		writeErr(w, domain.Invalid("rest", "a meeting has at most 1000 pieces"))
		return
	}
	saved, err := a.changePasuMeeting(r.Context(), m.ID, func(ctx context.Context, tx settings.Store, m *pasuMeeting) error {
		switch {
		case m.State == pasuMeetingOn:
			m.State, m.EndedAt, m.Rest = pasuMeetingEnding, domain.UnixMicroUTC(a.now()), in.Rest
		case m.State == pasuMeetingEnding:
			m.Rest, m.Alone = in.Rest, false
		}
		m.Fails, m.TryAt = none, int64(none)
		if in.Now && m.State == pasuMeetingEnding {
			m.Rest = nil
			return dropPasuMeetingSound(ctx, tx, m)
		}
		return nil
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	a.workOnPasuMeeting(saved.ID)
	writeJSON(w, http.StatusOK, a.pasuMeetingView(r.Context(), p, saved, none))
}

// dropPasuMeetingSound lets go of all sound that isn't words yet.
func dropPasuMeetingSound(ctx context.Context, tx settings.Store, m *pasuMeeting) error {
	for i := range m.Pieces {
		m.Pieces[i].Heard = true
		if err := tx.Delete(ctx, pasuMeetingSoundKey(m.ID, m.Pieces[i].N)); err != nil {
			return err
		}
	}
	return nil
}

// pasuMeetingCards does what a person decided about the meeting's cards: "off" takes them off
// the board, "back" puts them there again, "right" takes the maybe away, and "give" gives one to somebody. Without an ID it is
// about all of them.
func (a *App) pasuMeetingCards(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, m, err := a.pasuMeetingFor(r, true)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		CardID   domain.ID `json:"card_id"`
		Decision string    `json:"decision"`
		UserID   domain.ID `json:"user_id"` // who gets it, for "give"
	}
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if !slices.Contains([]string{"off", "back", "right", "give"}, in.Decision) || in.Decision == "give" && in.CardID == "" {
		writeErr(w, domain.Invalid("decision", "say off, back or right, or give for one card"))
		return
	}
	saved, err := a.changePasuMeeting(ctx, m.ID, func(ctx context.Context, _ settings.Store, m *pasuMeeting) error {
		found := false
		for i := range m.Cards {
			c := &m.Cards[i]
			if in.CardID != "" && c.ID != in.CardID {
				continue
			}
			found = true
			if in.Decision == "give" {
				if err := a.givePasuMeetingCard(ctx, p, m, c, in.UserID, true); err != nil {
					return err
				}
				continue
			}
			if err := a.decidePasuMeetingCard(ctx, p, c, in.Decision, in.CardID != ""); err != nil {
				return err
			}
		}
		if !found && in.CardID != "" {
			return domain.NotFound("card")
		}
		return nil
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.pasuMeetingView(ctx, p, saved, none))
}

// decidePasuMeetingCard changes one task. one means that the person pointed at it. In a sweep,
// what somebody has finished by now stays as it is.
func (a *App) decidePasuMeetingCard(ctx context.Context, p domain.Principal, c *pasumeeting.Card, decision string, one bool) error {
	if c.Off == (decision == "off") && decision != "right" || c.Again {
		return nil // it is so already, or the task was there before the meeting
	}
	t, err := a.PasuTasks.Get(ctx, p, c.TaskID)
	if err != nil {
		return err
	}
	edit := pasutasks.Edit{Version: t.Version}
	state, lane := "", ""
	switch {
	case decision == "off" && t.State != "open":
		if one {
			return domain.Conflict("Somebody has finished this task, so it stays. Change it on the board.")
		}
		return nil
	case decision == "off":
		state = "waived"
	case decision == "back":
		state = "open"
	case !c.Maybe():
		return nil
	default:
		c.Why, c.NoWho = "", ""
		if t.Lane != pasuMeetingLane {
			return nil
		}
		lane = "todo"
	}
	if state != "" {
		edit.State = &state
	}
	if lane != "" {
		edit.Lane = &lane
	}
	if t, err = a.PasuTasks.Update(ctx, p, c.TaskID, edit); err != nil {
		return err
	}
	c.Version = t.Version
	if decision != "right" {
		c.Off = decision == "off"
	}
	if c.Off {
		_, _, err = a.PasuTasks.Clear(ctx, p, pasutasks.TaskQuery{}, c.TaskID, int64(none))
	}
	return err
}
