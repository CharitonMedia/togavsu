// Package pasumeeting is what a bot makes of a staff meeting: whose voice is whose, which
// assignments were given, and what becomes of them on the board. It keeps no data and calls
// nobody, so whatever hears a meeting can feed it: a microphone in the room, a call's
// transcript or a recording.
package pasumeeting

import (
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Person is somebody on the firm's staff.
type Person struct {
	ID   domain.ID `json:"id"`
	Name string    `json:"name"`
}

// Heard is one stretch of speech as a speech model returns it, in seconds from the start of
// the sound it was given. Speaker is that model's own name for a voice, which means nothing
// outside that one answer.
type Heard struct {
	Start, End    float64
	Speaker, Text string
}

// Span is when a voice spoke in the introduction round.
type Span struct {
	Voice string  `json:"voice"`
	From  float64 `json:"from"`
	To    float64 `json:"to"`
}

// Voice is one of the voices in the introduction round. Said is what it said there. By is
// "name" when the name in it settled whose it is, and "person" when somebody chose.
type Voice struct {
	Voice  string    `json:"voice"`
	UserID domain.ID `json:"user_id,omitempty"`
	Said   string    `json:"said,omitempty"`
	By     string    `json:"by,omitempty"`
}

// Line is one thing that was said, in seconds from the start of the meeting. Voice is one of
// the introduction round's, or empty when nobody can tell.
type Line struct {
	At    float64 `json:"at"`
	Voice string  `json:"voice,omitempty"`
	Text  string  `json:"text"`
	Read  bool    `json:"read,omitempty"`
}

// tokens are the words of a text, small and without marks.
func tokens(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

func plain(s string) string { return strings.Join(tokens(s), " ") }

// calls reports whether a spoken word names p and nobody else on the staff: a first or last
// name, or the start of a first name.
func calls(word string, p Person, staff []Person) bool {
	fits := func(q Person) bool {
		names := tokens(q.Name)
		return slices.Contains(names, word) || len(names) > 0 && len(word) >= domain.PasuMeetingShortName && strings.HasPrefix(names[0], word)
	}
	if !fits(p) {
		return false
	}
	for _, q := range staff {
		if q.ID != p.ID && fits(q) {
			return false
		}
	}
	return true
}

// Named reports whether a text says p's name out loud.
func Named(text string, p Person, staff []Person) bool {
	words := tokens(text)
	if full := plain(p.Name); full != "" && strings.Contains(" "+strings.Join(words, " ")+" ", " "+full+" ") &&
		!slices.ContainsFunc(staff, func(q Person) bool { return q.ID != p.ID && plain(q.Name) == full }) {
		return true
	}
	return slices.ContainsFunc(words, func(w string) bool { return calls(w, p, staff) })
}

// myName is how people say who they are.
var myName = regexp.MustCompile(`(?i)\b(?:i am|i['’]m|this is|my name is|my name['’]s|it['’]s|here is|here['’]s)\s+(.{1,60})`)

// whoIs reads whose voice it is from what it said about itself. Somebody who also names a
// colleague is still the first one named after "I'm".
func whoIs(said string, staff []Person) domain.ID {
	named := func(text string) domain.ID {
		var found domain.ID
		for _, p := range staff {
			if Named(text, p, staff) {
				if found != "" {
					return ""
				}
				found = p.ID
			}
		}
		return found
	}
	for _, m := range myName.FindAllStringSubmatch(said, len(said)) {
		words := strings.Fields(m[one])
		for n := range min(one+one, len(words)) { // the first name, or it with the last
			if id := named(strings.Join(words[:n+1], " ")); id != "" {
				return id
			}
		}
	}
	return named(said)
}

// Introductions reads the round in which each person says who they are.
func Introductions(round []Heard, staff []Person) ([]Span, []Voice) {
	var spans []Span
	var voices []Voice
	for _, h := range round {
		if h.Speaker == "" || strings.TrimSpace(h.Text) == "" {
			continue
		}
		spans = append(spans, Span{Voice: h.Speaker, From: h.Start, To: max(h.End, h.Start)})
		at := slices.IndexFunc(voices, func(v Voice) bool { return v.Voice == h.Speaker })
		if at < none {
			at = len(voices)
			voices = append(voices, Voice{Voice: h.Speaker})
		}
		voices[at].Said = strings.TrimSpace(voices[at].Said + " " + strings.TrimSpace(h.Text))
	}
	for i := range voices {
		if voices[i].UserID = whoIs(voices[i].Said, staff); voices[i].UserID != "" {
			voices[i].By = "name"
		}
	}
	return spans, voices
}

// Place turns the answer about one piece of a meeting into lines. The piece was sent with the
// introduction round in front, lead seconds long with the pause after it, so whoever speaks
// there under some name is, under the same name, the one who speaks in the piece. at is when
// the piece began.
func Place(answer []Heard, round []Span, lead, at float64) []Line {
	shared := map[string]map[string]float64{} // the answer's voice, the round's, and for how long both
	for _, h := range answer {
		if h.Speaker == "" || h.Start >= lead {
			continue
		}
		for _, s := range round {
			if both := min(h.End, s.To) - max(h.Start, s.From); both > float64(none) {
				if shared[h.Speaker] == nil {
					shared[h.Speaker] = map[string]float64{}
				}
				shared[h.Speaker][s.Voice] += both
			}
		}
	}
	known := map[string]string{}
	for name, voices := range shared {
		best, second := 0.0, 0.0
		for voice, long := range voices {
			if long > best {
				best, second = long, best
				known[name] = voice
			} else if long > second {
				second = long
			}
		}
		if second*2 > best { // the model took two people for one, so it is nobody's
			delete(known, name)
		}
	}
	var out []Line
	for _, h := range answer {
		text := strings.Join(strings.Fields(h.Text), " ")
		if h.Start < lead || text == "" {
			continue
		}
		voice := known[h.Speaker]
		start := at + h.Start - lead
		if n := len(out) - 1; n >= none && voice != "" && out[n].Voice == voice && len(out[n].Text)+len(text) < domain.PasuMeetingLineChars {
			out[n].Text += " " + text
			continue
		}
		out = append(out, Line{At: start, Voice: voice, Text: text})
	}
	return out
}
