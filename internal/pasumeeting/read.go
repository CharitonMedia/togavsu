package pasumeeting

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Card is one assignment that a bot heard.
type Card struct {
	ID     domain.ID `json:"id"`
	TaskID domain.ID `json:"task_id,omitempty"`
	Title  string    `json:"title"`
	Who    domain.ID `json:"who,omitempty"`
	Due    string    `json:"due,omitempty"`
	// Quote is what was said, By whose voice it was and At when, in seconds.
	Quote string  `json:"quote,omitempty"`
	By    string  `json:"by,omitempty"`
	At    float64 `json:"at"`
	// Why says what isn't clear about it, and NoWho why nobody has it. Took means that the one
	// who spoke took it on, whoever that is.
	Why   string `json:"why,omitempty"`
	NoWho string `json:"no_who,omitempty"`
	Took  bool   `json:"took,omitempty"`
	// Ref is the open task that came up again, by its short name.
	Ref string `json:"-"`
	// Again means that the task was on the board before the meeting.
	Again bool `json:"again,omitempty"`
	// Off means that somebody took it back.
	Off bool `json:"off,omitempty"`
	// Told is what was told of it last: who has it.
	Told string `json:"told,omitempty"`
	// Version is the task's when the bot last wrote it. A higher one means that a person
	// changed it since.
	Version int64 `json:"version,omitempty"`
}

// Maybe marks a card that a person should look at.
func (c Card) Maybe() bool { return c.Why != "" || c.NoWho != "" }

// Holder names who has the card, or that nobody has it.
func (c Card) Holder() string { return "who:" + string(c.Who) }

// Doubt is all that isn't clear about a card.
func (c Card) Doubt() string { return strings.TrimSpace(c.Why + " " + c.NoWho) }

// Change is what the meeting said later about a card.
type Change struct {
	Card       int // which of the meeting's cards
	Title, Due string
	Who        domain.ID
	Dropped    bool
	Quote, By  string
	At         float64
}

// Known is a task that is open on the board, under a short name that a model can copy.
type Known struct{ Ref, Title, Who, Due string }

// Meeting is what a reading needs to know.
type Meeting struct {
	Title  string
	Day    time.Time // on the firm's wall
	Staff  []Person
	Voices []Voice
	Cards  []Card
	Open   []Known
}

const (
	none = int(0)
	one  = int(0) + 1
)

// System is what the model is told to do. last is the reading of the whole meeting at its end.
func System(last bool) string {
	s := `You sit in on a law firm's staff meeting and keep its task board. You get what was said, one line at a time: the time, who spoke, and the words. The words come from speech recognition, so names and terms can be spelled wrong.

Find every assignment and every thing that somebody has to do. Put each one down once.
- "title": what has to be done, short and starting with a verb. It must make sense to somebody who wasn't there, so name the client, the case or the thing.
- "who": the one responsible, spelled exactly as in the staff list, or "" when it isn't plain. Never guess.
- "how": "named" when the name was said out loud ("Dana, can you...", "Dana will..."), which counts first. "speaker" when the one who speaks takes it on ("I'll do that") and the line shows a staff name. Otherwise "".
- "due": the day as YYYY-MM-DD, taken from the calendar below, only when a day was said. Otherwise "".
- "quote": the words that say it, copied exactly from one line.
- "sure": false when you aren't certain that it is a task, or what it is about. "why": then say in a few words what isn't clear.
When in doubt, put it down with "sure": false. A card too many is better than something forgotten. Leave out what is already done, plain news and small talk.

The list of cards shows what you have put down so far. Never put the same thing down again. When the meeting changes one of them, use "changes" with its ref and only what is new; "dropped": true when somebody calls it off.
When something was already an open task before the meeting, use "same" with its ref instead of a new task.

Answer with one JSON object:
{"tasks": [{"title": "", "who": "", "how": "", "due": "", "quote": "", "sure": true, "why": ""}], "changes": [{"ref": "C1", "title": "", "who": "", "how": "", "due": "", "dropped": false, "quote": ""}], "same": [{"ref": "", "quote": ""}]`
	if last {
		return s + `, "summary": [""]}

The meeting is over. Read it once more from start to end. Give only the tasks that are still missing and the changes that are not on the cards yet. In "summary", say in up to eight short sentences what was reported and decided, without the tasks.`
	}
	return s + `}
Leave a list empty when there is nothing for it.`
}

func (m Meeting) name(id domain.ID) string {
	for _, p := range m.Staff {
		if p.ID == id {
			return p.Name
		}
	}
	return ""
}

// Owner is whose voice it is, or empty.
func (m Meeting) Owner(voice string) domain.ID {
	for _, v := range m.Voices {
		if voice != "" && v.Voice == voice {
			return v.UserID
		}
	}
	return ""
}

// Speaker is how a line names whoever spoke.
func (m Meeting) Speaker(voice string) string {
	if name := m.name(m.Owner(voice)); name != "" {
		return name
	}
	return voice
}

// Clock writes a time in the meeting.
func Clock(at float64) string {
	s := max(int(at), none)
	if s/3600 >= one {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

// Ask writes what the model reads: what it knows, what it read before, and the new lines.
func (m Meeting) Ask(before, lines []Line) string {
	var sb strings.Builder
	line := func(parts ...string) {
		for i := range parts {
			parts[i] = strings.Join(strings.Fields(parts[i]), " ")
		}
		sb.WriteString(strings.Join(parts, " | ") + "\n")
	}
	sb.WriteString("Meeting: " + strings.Join(strings.Fields(m.Title), " ") + "\n\nCalendar (today is the first):\n")
	for i := range domain.PasuMeetingCalendarDays {
		sb.WriteString(m.Day.AddDate(none, none, i).Format("Monday 2006-01-02") + "\n")
	}
	sb.WriteString("\nStaff:\n")
	for _, p := range m.Staff {
		line(p.Name)
	}
	sb.WriteString("\nCards so far (ref | title | who | due):\n")
	for i, c := range m.Cards {
		if !c.Off {
			line("C"+strconv.Itoa(i+1), c.Title, m.name(c.Who), c.Due)
		}
	}
	if slices.ContainsFunc(m.Cards, func(c Card) bool { return c.Off }) {
		sb.WriteString("\nTaken off by a person, never to be put down again:\n")
		for _, c := range m.Cards {
			if c.Off {
				line(c.Title)
			}
		}
	}
	sb.WriteString("\nOpen before the meeting (ref | title | who | due):\n")
	for _, k := range m.Open {
		line(k.Ref, k.Title, k.Who, k.Due)
	}
	said := func(lines []Line) {
		for _, l := range lines {
			who := m.Speaker(l.Voice)
			if who == "" {
				who = "?"
			}
			sb.WriteString("[" + Clock(l.At) + "] " + who + ": " + strings.Join(strings.Fields(l.Text), " ") + "\n")
		}
	}
	if len(before) > 0 {
		sb.WriteString("\n--- ALREADY READ, only so that the new lines make sense ---\n")
		said(before)
	}
	sb.WriteString("\n--- NEW LINES ---\n")
	said(lines)
	sb.WriteString("--- END ---\n")
	return sb.String()
}

// Answer is what a model wrote.
type Answer struct {
	Tasks []struct {
		Title, Who, How, Due, Quote, Why string
		Sure                             *bool
	}
	Changes []struct {
		Ref, Title, Who, How, Due, Quote string
		Dropped                          bool
	}
	Same    []struct{ Ref, Quote string }
	Summary []string
}

// Parse reads the object out of an answer, also when there are words around it.
func Parse(text string) (Answer, error) {
	var a Answer
	from, to := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if from < none || to < from {
		return a, errors.New("the model did not answer with a list")
	}
	return a, json.Unmarshal([]byte(text[from:to+1]), &a)
}

// Found is what a reading comes to, once every claim in it was looked up in what was said.
type Found struct {
	Cards   []Card // new ones, with no ID yet
	Changes []Change
	Summary []string
}

// Check takes nothing on trust: a quote has to be in the lines, a name has to have been said
// or be the speaker's own, and a day has to be one. What doesn't hold is left out, and the
// card says so and is marked maybe.
func (m Meeting) Check(a Answer, lines []Line) Found {
	var out Found
	for _, t := range a.Tasks {
		c := Card{Title: oneLine(t.Title, domain.PasuTaskTitleMaxChars)}
		if c.Title == "" || m.has(c.Title, out.Cards) {
			continue
		}
		var why []string
		if t.Sure != nil && !*t.Sure {
			why = append(why, cmp.Or(oneLine(t.Why, domain.PasuMeetingQuoteChars), "It isn't certain that this is a task."))
		}
		at := quoted(t.Quote, lines)
		if at < none {
			why = append(why, "The exact words were not found in the transcript.")
			c.At = lines[len(lines)-1].At
		} else {
			c.Quote, c.By, c.At = quote(t.Quote), lines[at].Voice, lines[at].At
		}
		if c.Who = m.person(t.Who, t.How, at, lines); c.Who == "" {
			if said := oneLine(t.Who, domain.PasuTaskLaneMaxChars); said != "" {
				c.NoWho = "It may be for " + said + "."
			} else {
				c.NoWho = "Nobody was named for it."
			}
			c.Took = t.How == "speaker" && at >= none
		}
		if c.Due = m.day(t.Due); c.Due == "" && strings.TrimSpace(t.Due) != "" {
			why = append(why, "The due day wasn't clear.")
		}
		c.Why = strings.Join(why, " ")
		out.Cards = append(out.Cards, c)
	}
	for _, s := range a.Same {
		at := slices.IndexFunc(m.Open, func(k Known) bool { return k.Ref == strings.TrimSpace(s.Ref) })
		if at < none {
			continue
		}
		k := m.Open[at]
		if m.has(k.Title, out.Cards) {
			continue
		}
		c := Card{Title: k.Title, Again: true, Ref: k.Ref, At: lines[len(lines)-1].At}
		if at := quoted(s.Quote, lines); at >= none {
			c.Quote, c.By, c.At = quote(s.Quote), lines[at].Voice, lines[at].At
		}
		out.Cards = append(out.Cards, c)
	}
	for _, x := range a.Changes {
		n, err := strconv.Atoi(strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(x.Ref)), "C"))
		if err != nil || n < one || n > len(m.Cards) || m.Cards[n-1].Off {
			continue
		}
		at := quoted(x.Quote, lines)
		if at < none {
			continue // nothing on the board changes for words that nobody said
		}
		old := m.Cards[n-1]
		c := Change{Card: n - 1, Dropped: x.Dropped, Quote: quote(x.Quote), By: lines[at].Voice, At: lines[at].At}
		if title := oneLine(x.Title, domain.PasuTaskTitleMaxChars); plain(title) != plain(old.Title) {
			c.Title = title
		}
		if who := m.person(x.Who, x.How, at, lines); who != old.Who {
			c.Who = who
		}
		if due := m.day(x.Due); due != old.Due {
			c.Due = due
		}
		if c.Title != "" || c.Who != "" || c.Due != "" || c.Dropped {
			out.Changes = append(out.Changes, c)
		}
	}
	for _, s := range a.Summary {
		if s = oneLine(s, domain.PasuMeetingQuoteChars); s != "" && len(out.Summary) < domain.PasuMeetingSummaryLines {
			out.Summary = append(out.Summary, s)
		}
	}
	return out
}

func oneLine(s string, most int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > most {
		r = append(r[:most-1], '…')
	}
	return string(r)
}

func quote(s string) string { return strings.Trim(oneLine(s, domain.PasuMeetingQuoteChars), `"“”`) }

// has reports whether a card with this title is there already. One that a person took off the
// board counts too, so that a later reading doesn't bring it back.
func (m Meeting) has(title string, more []Card) bool {
	same := func(c Card) bool { return plain(c.Title) == plain(title) }
	return slices.ContainsFunc(m.Cards, same) || slices.ContainsFunc(more, same)
}

// quoted finds the line that says something; the last one, when it was said twice.
func quoted(s string, lines []Line) int {
	want := plain(s)
	if want == "" {
		return -1
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Contains(" "+plain(lines[i].Text)+" ", " "+want+" ") {
			return i
		}
	}
	return -1
}

// person takes a name from the model only when it was said near those words, or when the voice
// that took the job on is known to be that person's.
func (m Meeting) person(name, how string, at int, lines []Line) domain.ID {
	if strings.TrimSpace(name) == "" {
		return ""
	}
	var found domain.ID
	for _, p := range m.Staff {
		if plain(p.Name) == plain(name) || Named(name, p, m.Staff) {
			if found != "" {
				return ""
			}
			found = p.ID
			if at >= none && how != "named" && m.Owner(lines[at].Voice) == p.ID {
				return found
			}
			from, to := none, len(lines)
			if at >= none {
				from, to = max(at-domain.PasuMeetingNearLines, none), min(at+domain.PasuMeetingNearLines+one, len(lines))
			}
			if !slices.ContainsFunc(lines[from:to], func(l Line) bool { return Named(l.Text, p, m.Staff) }) {
				return ""
			}
		}
	}
	return found
}

// day takes a date that lies ahead.
func (m Meeting) day(s string) string {
	d, err := time.Parse(time.DateOnly, strings.TrimSpace(s))
	if err != nil || d.Format(time.DateOnly) < m.Day.Format(time.DateOnly) || d.After(m.Day.AddDate(domain.PasuMeetingDueYears, none, none)) {
		return ""
	}
	return d.Format(time.DateOnly)
}
