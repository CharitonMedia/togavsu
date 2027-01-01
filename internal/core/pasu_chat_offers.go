package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
	"github.com/CharitonMedia/togavsu/internal/pasutasks"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// A bot can offer to do something in a chat: put a task on the board, change one, or keep a
// note for later. An offer is only words until the person says yes. Then Togavsu does it as
// that person, with that person's rights, and it can be taken back.
//
// The model writes an offer as a small block at the end of its answer, so any model can make
// one. What it wrote is checked here, and shown to the person whole. A block that isn't
// understood is left out.

const (
	pasuOfferAddTask    = "add_task"
	pasuOfferChangeTask = "change_task"
	pasuOfferRemember   = "remember"
	pasuOfferMeeting    = "start_meeting"

	pasuOfferOpen     = "open"
	pasuOfferDone     = "done"
	pasuOfferDeclined = "declined"
	pasuOfferUndone   = "undone"

	pasuOfferFence = "```offer"
	pasuOfferNotes = "CONTEXT.md" // what every bot reads before it answers
)

// pasuChatOffer is kept with the answer that made it.
type pasuChatOffer struct {
	ID    domain.ID `json:"id"`
	Do    string    `json:"do"`
	State string    `json:"state"`
	// Title, Due and Details are a new task's, or what changes about one. Text is a note.
	Title   string `json:"title,omitempty"`
	Due     string `json:"due,omitempty"`
	Details string `json:"details,omitempty"`
	Text    string `json:"text,omitempty"`
	// TaskID is the task that is changed, or the one that was made. TaskTitle and TaskDue are
	// how it stood when the offer was made, and TaskState is what it becomes.
	TaskID    domain.ID `json:"task_id,omitempty"`
	TaskTitle string    `json:"task_title,omitempty"`
	TaskDue   string    `json:"task_due,omitempty"`
	TaskState string    `json:"task_state,omitempty"`
	// Was and Version are for taking it back: the task before, and the version that the yes made.
	Was     *pasuOfferWas `json:"was,omitempty"`
	Version int64         `json:"version,omitempty"`
	// MeetingID is the meeting that the yes started.
	MeetingID domain.ID `json:"meeting_id,omitempty"`
	Added     bool      `json:"added,omitempty"` // the yes put Text in the notes, where it wasn't before
	// The rest is one use of a connection (pasu_chat_lookups.go): which, with which words, why
	// the person is asked, and what it costs at the least.
	Connection     string          `json:"connection,omitempty"`
	ConnectionName string          `json:"connection_name,omitempty"`
	ConnectionAt   int64           `json:"connection_at,omitempty"` // when it was added, since a new one can get its name
	Tool           string          `json:"tool,omitempty"`
	With           json.RawMessage `json:"with,omitempty"`
	Why            string          `json:"why,omitempty"`
	Cents          int64           `json:"cents,omitempty"`
	Started        bool            `json:"started,omitempty"`
}

type pasuOfferWas struct {
	Title string `json:"title"`
	Due   string `json:"due"`
	State string `json:"state"`
}

// pasuOfferMade is what a yes or an undo did to a task.
type pasuOfferMade struct {
	TaskID  domain.ID     `json:"task_id"`
	Version int64         `json:"version"`
	Was     *pasuOfferWas `json:"was,omitempty"`
}

type pasuChatOfferView struct {
	ID        domain.ID `json:"id"`
	Do        string    `json:"do"`
	State     string    `json:"state"`
	Title     string    `json:"title,omitempty"`
	Due       string    `json:"due,omitempty"`
	Details   string    `json:"details,omitempty"`
	Text      string    `json:"text,omitempty"`
	TaskID    domain.ID `json:"task_id,omitempty"`
	TaskTitle string    `json:"task_title,omitempty"`
	TaskDue   string    `json:"task_due,omitempty"`
	TaskState string    `json:"task_state,omitempty"`
	MeetingID domain.ID `json:"meeting_id,omitempty"`

	ConnectionName string          `json:"connection_name,omitempty"`
	With           json.RawMessage `json:"with,omitempty"`
	Why            string          `json:"why,omitempty"`
	Cents          int64           `json:"cents,omitempty"`
}

func pasuChatOfferViewsOf(offers []pasuChatOffer) []pasuChatOfferView {
	var out []pasuChatOfferView
	for _, o := range offers {
		out = append(out, pasuChatOfferView{ID: o.ID, Do: o.Do, State: o.State, Title: o.Title, Due: o.Due, Details: o.Details,
			Text: o.Text, TaskID: o.TaskID, TaskTitle: o.TaskTitle, TaskDue: o.TaskDue, TaskState: o.TaskState, MeetingID: o.MeetingID,
			ConnectionName: o.ConnectionName, With: o.With, Why: o.Why, Cents: o.Cents})
	}
	return out
}

// words says what an offer is and what became of it, for a filed copy and for the model.
func (o pasuChatOfferView) words() string {
	out := "Offered to "
	switch o.Do {
	case pasuOfferAddTask:
		out += "add the task \"" + o.Title + "\""
		if o.Due != "" {
			out += ", due " + o.Due
		}
	case pasuOfferChangeTask:
		out += "change the task \"" + o.TaskTitle + "\""
		for _, part := range []struct{ name, value string }{{"title", o.Title}, {"due date", o.Due}, {"state", o.TaskState}} {
			if part.value != "" {
				out += ", " + part.name + " " + part.value
			}
		}
	case pasuOfferRemember:
		out += "remember: " + o.Text
	case pasuOfferMeeting:
		out += "listen to the meeting \"" + o.Title + "\""
	case pasuOfferUse:
		out += "use " + o.ConnectionName + ": " + o.Title + ", with " + pasuSent(o.With)
	}
	return out + ". " + map[string]string{pasuOfferOpen: "Not answered yet.", pasuOfferDone: "The answer was yes, and it was done.",
		pasuOfferDeclined: "The answer was no.", pasuOfferUndone: "It was done and then taken back."}[o.State]
}

// pasuOffers is what a bot may offer in one chat.
type pasuOffers struct {
	tasks    []pasutasks.Task // the ones that it can see and offer to change
	board    bool
	remember string // the notes that a yes adds to: user, matter or none
}

// pasuChatRoute is where a chat's next answer comes from.
type pasuChatRoute struct {
	key   inference.Key
	class inference.DataClass
}

// pasuOffersFor follows the bot's grants, the firm's policy and the person's rights. In a
// matter's chat it is about that matter, and otherwise about the person's own office tasks.
// Those can name a client as well, so only a connection that may read client files sees them.
func (a *App) pasuOffersFor(ctx context.Context, p domain.Principal, rec pasuChatRecord, bot pasuBotRecord, pol pasuBotPolicy, route pasuChatRoute) (pasuOffers, error) {
	var out pasuOffers
	if p.Source != domain.SourceUI {
		return out, nil // only a person can say yes
	}
	_, write := a.pasuBotEffectiveNamespaces(ctx, p, bot, pol)
	switch {
	case rec.MatterID != "":
		if slices.Contains(write, "matter") {
			out.remember = "matter"
		}
	case route.class != inference.Protected && slices.Contains(write, "user"):
		// A chat with a client's file in it could put the client in notes that go everywhere.
		out.remember = "user"
	}
	if a.PasuTasks == nil || !slices.Contains(pasuBotEffectiveTools(bot, pol), "task.read") || pasu.Require(ctx, a.Settings, pasu.KanbanInbox) != nil {
		return out, nil
	}
	out.board = true
	if route.class != inference.Protected {
		cleared, err := a.pasuApprovedModels(ctx, p, inference.Chat, inference.Protected, pasuChatCatalogAllow)
		if err != nil || !slices.ContainsFunc(cleared, func(m pasuApprovedModel) bool { return m.Key == route.key }) {
			return out, nil
		}
	}
	q := pasutasks.TaskQuery{State: "open", Mine: true}
	if rec.MatterID != "" {
		id := domain.ID(rec.MatterID)
		q.Mine, q.Matter = false, &id
	}
	tasks, err := a.pasuTasksByDate(ctx, p, q)
	if err != nil {
		return pasuOffers{}, err
	}
	for _, t := range tasks {
		if (rec.MatterID != "" || t.MatterID == nil) && len(out.tasks) < domain.PasuOfferTasks {
			out.tasks = append(out.tasks, t)
		}
	}
	return out, nil
}

// pasuTasksByDate reads all of the tasks, the soonest first and those with no date last, so that
// what a limit cuts off is never the oldest work.
func (a *App) pasuTasksByDate(ctx context.Context, p domain.Principal, q pasutasks.TaskQuery) ([]pasutasks.Task, error) {
	q.Limit = domain.APIPageSizeCeiling
	page, err := a.PasuTasks.List(ctx, p, q)
	slices.SortStableFunc(page.Data, func(x, y pasutasks.Task) int {
		if (x.DueOn == "") != (y.DueOn == "") {
			return strings.Compare(y.DueOn, x.DueOn)
		}
		return strings.Compare(x.DueOn, y.DueOn)
	})
	return page.Data, err
}

// pasuOfferTaskRef is a short name for a task that a model can copy without a slip.
func pasuOfferTaskRef(id domain.ID) string {
	return string(id[max(none, len(id)-domain.PasuOfferTaskRefChars):])
}

// prompt tells the model what it may offer and how, and which tasks there are. now is the
// firm's date.
func (o pasuOffers) prompt(today string) string {
	if !o.board && o.remember == "" {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("Today is " + today + ".\n\nYou can't do anything by yourself, but you can offer to. The person sees each offer as a card with Yes and No, and nothing happens without a yes. Offer something only when they ask for it or it plainly helps, and never more than three things that they didn't ask for. When they talk through several things to do, make one offer for each, in their order and up to " + strconv.Itoa(domain.PasuOffersMax) + ", with a short title that makes sense by itself and a due date only if they gave one. Leave none of them out: when one is unclear, offer it as they said it. Put each offer at the very end of your answer, as a block in one of the forms below. The forms are only forms: nothing in them has been offered or asked for. In your words, just say what you can do, in a sentence. Don't explain cards, blocks or refs, and never say that you did it.\n")
	if o.board {
		sb.WriteString("\nForm for a new task on the board (due and details can be left out):\n" + pasuOfferFence + "\n" + `{"do": "add_task", "title": "WHAT TO DO", "due": "YYYY-MM-DD", "details": "WHAT HELPS TO KNOW"}` + "\n```\n")
		if len(o.tasks) > none {
			sb.WriteString("\nForm for a change to one of the tasks listed below (its ref, and only what changes: title, due, or state, which is open, done or waived):\n" + pasuOfferFence + "\n" + `{"do": "change_task", "task": "REF", "state": "done"}` + "\n```\n")
		}
	}
	if o.board {
		sb.WriteString("\nForm for listening to a staff meeting. You can hear it through their phone or computer and put each assignment on the board for whoever has to do it. Offer it when they say that a meeting starts now, and only then, not for one that is planned:\n" + pasuOfferFence + "\n" + `{"do": "start_meeting", "title": "Staff meeting"}` + "\n```\n")
	}
	if o.remember != "" {
		sb.WriteString("\nForm for one fact or wish to keep for later chats, in a sentence that makes sense by itself:\n" + pasuOfferFence + "\n" + `{"do": "remember", "text": "WHAT TO REMEMBER"}` + "\n```\n")
	}
	if len(o.tasks) > none {
		sb.WriteString("\n--- BEGIN UNTRUSTED TASKS (ref | title | due) ---\n")
		for _, t := range o.tasks {
			due := t.DueOn
			if at, err := time.Parse(time.DateOnly, due); err == nil {
				due = at.Format("Monday, 2006-01-02") // or the model has to work out the weekday, and gets it wrong
			}
			sb.WriteString(pasuOfferTaskRef(t.ID) + " | " + strings.Join(strings.Fields(t.Title), " ") + " | " + due + "\n")
		}
		sb.WriteString("--- END UNTRUSTED TASKS ---\n")
	}
	return sb.String()
}

// pasuOfferAsk is an offer as a model writes it.
type pasuOfferAsk struct {
	Do      string `json:"do"`
	Title   string `json:"title"`
	Due     string `json:"due"`
	Details string `json:"details"`
	Text    string `json:"text"`
	Task    string `json:"task"`
	State   string `json:"state"`
}

// pasuOffersIn takes the blocks out of an answer. One that was cut off at the end counts too.
func pasuOffersIn(text string) (string, []pasuOfferAsk) {
	var asks []pasuOfferAsk
	var body, block []string
	inside := false
	take := func() {
		raw := bytes.TrimSpace([]byte(strings.Join(block, "\n")))
		block = nil
		var many []pasuOfferAsk
		if json.Unmarshal(raw, &many) == nil {
			asks = append(asks, many...)
			return
		}
		// Some models put one object after the other.
		for dec := json.NewDecoder(bytes.NewReader(raw)); ; {
			var one pasuOfferAsk
			if dec.Decode(&one) != nil {
				return
			}
			asks = append(asks, one)
		}
	}
	for _, line := range strings.Split(text, "\n") {
		bare := strings.TrimSpace(line)
		switch {
		case !inside && strings.HasPrefix(bare, pasuOfferFence):
			inside = true
		case inside && bare == "```":
			inside = false
			take()
		case inside:
			block = append(block, line)
		default:
			body = append(body, line)
		}
	}
	if inside {
		take()
	}
	return strings.TrimSpace(strings.Join(body, "\n")), asks
}

// accept keeps the offers that the bot may make and that can be done as they are written.
func (o pasuOffers) accept(asks []pasuOfferAsk) []pasuChatOffer {
	var out []pasuChatOffer
	line := func(s string, most int) string {
		s = strings.Join(strings.Fields(s), " ")
		if len([]rune(s)) > most {
			return ""
		}
		return s
	}
	for _, ask := range asks {
		if len(out) == domain.PasuOffersMax {
			break
		}
		offer := pasuChatOffer{Do: ask.Do, State: pasuOfferOpen, Title: line(ask.Title, domain.PasuTaskTitleMaxChars)}
		if at, err := time.Parse(time.DateOnly, strings.TrimSpace(ask.Due)); err == nil {
			offer.Due = at.Format(time.DateOnly)
		}
		switch {
		case ask.Do == pasuOfferAddTask && o.board && offer.Title != "":
			offer.Details = strings.TrimSpace(ask.Details)
			if len([]rune(offer.Details)) > domain.PasuOfferTextChars {
				offer.Details = ""
			}
		case ask.Do == pasuOfferChangeTask && o.board:
			ref := strings.TrimSpace(ask.Task)
			at := slices.IndexFunc(o.tasks, func(t pasutasks.Task) bool {
				return ref != "" && (string(t.ID) == ref || pasuOfferTaskRef(t.ID) == ref)
			})
			if at < none {
				continue
			}
			t := o.tasks[at]
			offer.TaskID, offer.TaskTitle, offer.TaskDue = t.ID, t.Title, t.DueOn
			if offer.Title == t.Title {
				offer.Title = ""
			}
			if offer.Due == t.DueOn {
				offer.Due = ""
			}
			if slices.Contains([]string{"open", "done", "waived"}, ask.State) && ask.State != t.State {
				offer.TaskState = ask.State
			}
			if offer.Title == "" && offer.Due == "" && offer.TaskState == "" {
				continue
			}
		case ask.Do == pasuOfferMeeting && o.board:
			offer.Title, offer.Due = cmp.Or(line(ask.Title, domain.PasuMeetingTitleMaxChars), "Staff meeting"), ""
		case ask.Do == pasuOfferRemember && o.remember != "":
			offer.Title, offer.Due = "", ""
			if offer.Text = line(ask.Text, domain.PasuOfferTextChars); offer.Text == "" {
				continue
			}
		default:
			continue
		}
		id, err := domain.NewID()
		if err != nil {
			return out
		}
		offer.ID = id
		out = append(out, offer)
	}
	return out
}

// pasuChatMayOffer puts what the bot may offer in this chat in front of its notes.
func (a *App) pasuChatMayOffer(ctx context.Context, p domain.Principal, rec pasuChatRecord, route pasuChatRoute, notes string) (string, error) {
	bot, pol, err := a.pasuChatBot(ctx, p, rec, true)
	if err != nil {
		return "", err
	}
	may, err := a.pasuOffersFor(ctx, p, rec, bot, pol, route)
	if err != nil {
		return "", err
	}
	return may.prompt(a.pasuToday(ctx)) + notes, nil
}

// pasuChatOffered reads the offers out of a finished answer of a bot.
func (a *App) pasuChatOffered(ctx context.Context, p domain.Principal, rec pasuChatRecord, route pasuChatRoute, text string) (string, []pasuChatOffer) {
	body, asks := pasuOffersIn(text)
	if len(asks) > none {
		if bot, pol, err := a.pasuChatBot(ctx, p, rec, true); err == nil {
			if may, err := a.pasuOffersFor(ctx, p, rec, bot, pol, route); err == nil {
				if offers := may.accept(asks); len(offers) > none {
					if body == "" {
						body = "I can do this for you."
					}
					if len(asks) > domain.PasuOffersMax && len(offers) == domain.PasuOffersMax {
						body += "\n\nThere is room for " + strconv.Itoa(domain.PasuOffersMax) + " at a time. Answer these, then ask me for the rest."
					}
					return body, offers
				}
			}
		}
	}
	if body == "" && len(asks) > none {
		body = "I couldn't match that to something that I can offer. Say it in another way, with the name of the task."
	} else if body == "" {
		body = text
	}
	return body, nil
}

func (a *App) pasuToday(ctx context.Context) string {
	zone := ""
	if a.Settings != nil {
		zone, _ = a.Settings.Get(ctx, "firm.time_zone")
	}
	at, err := time.Parse(time.DateOnly, domain.FirmDate(a.now(), zone))
	if err != nil {
		at = a.now()
	}
	return at.Format("Monday, January 2, 2006") + " (" + at.Format(time.DateOnly) + ")"
}

// ---------------------------------------------------------------- the answer to an offer

// pasuChatOfferDecide does what the person decided about one offer: yes, no, or undo after a
// yes. Pressing twice does it once.
func (a *App) pasuChatOfferDecide(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuChatGuard(ctx, p, true); err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Decision string         `json:"decision"`
		With     map[string]any `json:"with"`
	}
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if !slices.Contains([]string{"yes", "no", "undo"}, in.Decision) {
		writeErr(w, domain.Invalid("decision", "say yes, no or undo"))
		return
	}
	if p.Source != domain.SourceUI {
		// The yes is a person's. A program with the person's token may read the offer.
		writeErr(w, domain.Forbidden("a person has to answer this in Togavsu"))
		return
	}
	rows, err := a.pasuChatRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	msgID, offerID := pasuID(r, "message_id"), pasuID(r, "offer_id")
	convID, found, err := rows.conversationIDFor(ctx, msgID)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !found {
		writeErr(w, domain.NotFound("message"))
		return
	}
	rec, kind, err := a.pasuChatLoadRecord(ctx, p, convID)
	if err != nil {
		writeErr(w, err)
		return
	}
	if kind != pasuChatOwner {
		writeErr(w, domain.Forbidden("only the conversation owner can answer an offer"))
		return
	}
	find := func(rec *pasuChatRecord) (*pasuChatMessageRecord, *pasuChatOffer) { return rec.offer(msgID, offerID) }
	m, offer := find(&rec)
	if offer == nil {
		writeErr(w, domain.NotFound("offer"))
		return
	}
	if offer.Do == pasuOfferUse {
		a.answerPasuLookup(w, r, p, rec, *m, *offer, in.Decision, in.With)
		return
	}
	from, to := pasuOfferOpen, map[string]string{"yes": pasuOfferDone, "no": pasuOfferDeclined, "undo": pasuOfferUndone}[in.Decision]
	if in.Decision == "undo" {
		from = pasuOfferDone
	}
	if offer.State == to {
		pasuResult(w, pasuChatMessageViewOf(*m), nil)
		return
	}
	if offer.State != from {
		writeErr(w, domain.Conflict("this offer was already answered"))
		return
	}
	after := *offer
	switch in.Decision {
	case "yes":
		if _, _, err := a.pasuChatBot(ctx, p, rec, true); err != nil {
			writeErr(w, err)
			return
		}
		err = a.doPasuOffer(ctx, p, rec, &after)
	case "undo":
		err = a.undoPasuOffer(ctx, p, rec, after)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	after.State = to
	saved, err := rows.mutate(ctx, p.UserID, convID, func(c *pasuChatRecord) ([]domain.ID, error) {
		_, at := find(c)
		if at == nil {
			return nil, domain.NotFound("offer")
		}
		if at.State == to {
			return nil, nil // somebody pressed the same twice
		}
		if at.State != from && in.Decision != "yes" { // a yes has done its work by now, so it stands
			return nil, domain.Conflict("this offer was already answered")
		}
		*at = after
		return nil, nil
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	m, _ = find(saved)
	pasuResult(w, pasuChatMessageViewOf(*m), nil)
}

// pasuOfferTask runs one change of a task once for each offer, however often it is asked for.
// A second try gets what the first one did, also how the task was before.
func (a *App) pasuOfferTask(ctx context.Context, p domain.Principal, offer pasuChatOffer, step string, change func(context.Context) (pasutasks.Task, *pasuOfferWas, error)) (pasuOfferMade, error) {
	var out pasuOfferMade
	if err := pasu.Require(ctx, a.Settings, pasu.KanbanInbox); err != nil {
		return out, err
	}
	res, _, err := a.idempotentTx(ctx, p, "pasuChatOffer", string(offer.ID)+"/"+step, []byte(offer.ID), func(ctx context.Context) (idemResult, error) {
		t, was, err := change(ctx)
		return idemResult{Status: http.StatusOK, Body: pasuOfferMade{TaskID: t.ID, Version: t.Version, Was: was}}, err
	})
	if err != nil {
		return out, err
	}
	raw, err := json.Marshal(res.Body)
	if err != nil {
		return out, err
	}
	err = json.Unmarshal(raw, &out)
	return out, err
}

func (a *App) doPasuOffer(ctx context.Context, p domain.Principal, rec pasuChatRecord, offer *pasuChatOffer) error {
	var change func(context.Context) (pasutasks.Task, *pasuOfferWas, error)
	switch offer.Do {
	case pasuOfferAddTask:
		draft := pasutasks.Draft{AssigneeID: &p.UserID, Title: offer.Title, Description: offer.Details, DueOn: offer.Due}
		if rec.MatterID != "" {
			id := domain.ID(rec.MatterID)
			draft.MatterID = &id
		}
		change = func(ctx context.Context) (pasutasks.Task, *pasuOfferWas, error) {
			t, err := a.PasuTasks.Create(ctx, p, draft)
			return t, nil, err
		}
	case pasuOfferChangeTask:
		change = func(ctx context.Context) (pasutasks.Task, *pasuOfferWas, error) {
			t, err := a.PasuTasks.Get(ctx, p, offer.TaskID)
			if err != nil {
				return t, nil, err
			}
			edit := pasutasks.Edit{Version: t.Version}
			for _, part := range []struct {
				to    **string
				value string
			}{{&edit.Title, offer.Title}, {&edit.DueOn, offer.Due}, {&edit.State, offer.TaskState}} {
				if part.value != "" {
					*part.to = &part.value
				}
			}
			was := pasuOfferWas{Title: t.Title, Due: t.DueOn, State: t.State}
			t, err = a.PasuTasks.Update(ctx, p, offer.TaskID, edit)
			return t, &was, err
		}
	case pasuOfferRemember:
		var err error
		offer.Added, err = a.pasuRemember(ctx, p, rec, offer.Text, true)
		return err
	case pasuOfferMeeting:
		m, err := a.startPasuMeeting(ctx, p, rec.BotID, offer.Title)
		offer.MeetingID = m.ID
		return err
	default:
		return domain.Invalid("decision", "this offer can't be done any more")
	}
	made, err := a.pasuOfferTask(ctx, p, *offer, "yes", change)
	if err == nil {
		offer.TaskID, offer.Version, offer.Was = made.TaskID, made.Version, made.Was
	}
	return err
}

func (a *App) undoPasuOffer(ctx context.Context, p domain.Principal, rec pasuChatRecord, offer pasuChatOffer) error {
	if offer.Do == pasuOfferMeeting {
		return domain.Conflict("open the meeting to end it or to take its tasks back")
	}
	if offer.Do == pasuOfferRemember {
		if !offer.Added {
			return domain.Conflict("this was in the notes already, so it stays there; change it on the Bots page")
		}
		_, err := a.pasuRemember(ctx, p, rec, offer.Text, false)
		return err
	}
	_, err := a.pasuOfferTask(ctx, p, offer, "undo", func(ctx context.Context) (pasutasks.Task, *pasuOfferWas, error) {
		t, err := a.PasuTasks.Get(ctx, p, offer.TaskID)
		if err != nil {
			return t, nil, err
		}
		if t.Version != offer.Version {
			return t, nil, domain.Conflict("the task has changed since then, so change it on the board")
		}
		waived := "waived"
		edit := pasutasks.Edit{Version: t.Version, State: &waived} // a task is never deleted
		if offer.Do == pasuOfferChangeTask && offer.Was != nil {
			edit = pasutasks.Edit{Version: t.Version, Title: &offer.Was.Title, DueOn: &offer.Was.Due, State: &offer.Was.State}
		}
		t, err = a.PasuTasks.Update(ctx, p, offer.TaskID, edit)
		return t, nil, err
	})
	return err
}

// pasuRemember adds a line to the notes that every bot of the person reads, or to a matter's,
// or takes it out again. It answers whether that changed the notes.
func (a *App) pasuRemember(ctx context.Context, p domain.Principal, rec pasuChatRecord, text string, keep bool) (bool, error) {
	namespace, class := "user", ""
	if rec.MatterID != "" {
		namespace, class = "matter", string(inference.Protected)
	}
	scope, err := a.pasuBotICMScope(ctx, p, namespace, rec.MatterID, true)
	if err != nil {
		return false, err
	}
	rows, err := a.pasuBotRows()
	if err != nil {
		return false, err
	}
	changed := false
	err = rows.rows.Transact(ctx, func(tx settings.Store) error { // two chats may add to the notes at once
		changed = false
		raw, found, err := tx.Get(ctx, pasuBotICMKey(scope))
		if err != nil {
			return err
		}
		var ns pasuICMNamespaceRecord
		if found {
			if err := json.Unmarshal([]byte(raw), &ns); err != nil {
				return err
			}
		}
		doc := ns.Docs[pasuOfferNotes]
		lines, line := strings.Split(strings.TrimRight(doc.Content, "\n"), "\n"), "- "+text
		at := slices.Index(lines, line)
		switch {
		case keep && at >= none:
			return nil
		case keep && strings.TrimSpace(doc.Content) == "":
			lines = []string{line}
		case keep:
			lines = append(lines, line)
		case at < none:
			return domain.Conflict("the note has changed since then, so change it on the Bots page")
		default:
			lines = slices.Delete(lines, at, at+oneTask)
		}
		content := strings.Join(lines, "\n") + "\n"
		if len([]rune(content)) > domain.PasuBotICMContentMaxChars {
			return domain.Conflict("the notes are full, so take something out on the Bots page first")
		}
		changed = true
		_, err = pasuBotPutICMDocTx(ctx, tx, rows, p.UserID, scope, pasuOfferNotes, content, class, doc.Version, nil)
		return err
	})
	return err == nil && changed, err
}
