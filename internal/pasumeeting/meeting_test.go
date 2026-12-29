package pasumeeting

import (
	"strings"
	"testing"
	"time"
)

var staff = []Person{{ID: "u-dana", Name: "Dana Reyes"}, {ID: "u-sam", Name: "Sam Okoye"}, {ID: "u-pat", Name: "Patricia Reyes"}}

func TestIntroductionsGiveEachVoiceItsName(t *testing.T) {
	spans, voices := Introductions([]Heard{
		{0, 2, "Speaker 1", "Okay, let's go around. I'm Dana, and Sam is late."},
		{3, 4, "Speaker 2", "Hi, this is Pat."},
		{5, 6, "Speaker 3", "Hello, glad to be here."},
		{7, 8, "Speaker 4", "Sam Okoye."},
		{9, 9, "", "cough"},
	}, staff)
	if len(spans) != 4 {
		t.Fatalf("spans %v", spans)
	}
	want := []string{"u-dana", "u-pat", "", "u-sam"}
	for i, v := range voices {
		if string(v.UserID) != want[i] {
			t.Errorf("%s said %q and is %q, not %q", v.Voice, v.Said, v.UserID, want[i])
		}
	}
	// Two people share a last name, so it names neither.
	if _, voices := Introductions([]Heard{{0, 1, "Speaker 1", "I'm Reyes."}}, staff); voices[0].UserID != "" {
		t.Errorf("a shared last name named %q", voices[0].UserID)
	}
}

func TestPlaceFollowsVoicesAcrossPieces(t *testing.T) {
	round := []Span{{"Speaker 1", 0, 3}, {"Speaker 2", 4, 7}}
	// This answer counts the voices the other way round, and hears a third one.
	lines := Place([]Heard{
		{0, 3, "Speaker 2", "I'm Dana."}, {4, 7, "Speaker 1", "I'm Sam."},
		{10, 12, "Speaker 1", "Who files the motion?"}, {13, 15, "Speaker 2", "I'll do it."}, {15.5, 17, "Speaker 2", "By Friday."}, {18, 19, "Speaker 3", "Thanks."},
	}, round, 9, 60)
	if len(lines) != 3 || lines[0].Voice != "Speaker 2" || lines[1].Voice != "Speaker 1" || lines[2].Voice != "" {
		t.Fatalf("lines %+v", lines)
	}
	if lines[0].At != 61 || lines[1].Text != "I'll do it. By Friday." {
		t.Fatalf("lines %+v", lines)
	}
	// Two people that the model took for one are nobody.
	if lines := Place([]Heard{{0, 7, "Speaker 1", "I'm Dana. I'm Sam."}, {10, 11, "Speaker 1", "I'll do it."}}, round, 9, 0); lines[0].Voice != "" {
		t.Fatalf("a voice for two people is %q", lines[0].Voice)
	}
	// Without a round, every voice is unknown and nothing is lost.
	if lines := Place([]Heard{{0, 1, "Speaker 1", "Good morning."}}, nil, 0, 0); len(lines) != 1 || lines[0].Voice != "" {
		t.Fatalf("lines %+v", lines)
	}
}

func testMeeting() (Meeting, []Line) {
	return Meeting{
		Title: "Staff meeting", Day: time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC), Staff: staff,
		Voices: []Voice{{Voice: "Speaker 1", UserID: "u-dana"}, {Voice: "Speaker 2", UserID: "u-sam"}, {Voice: "Speaker 3"}},
		Cards:  []Card{{Title: "Order toner", Who: "u-sam"}},
		Open:   []Known{{Ref: "abcd1234", Title: "Renew the lease"}},
	}, []Line{
		{At: 10, Voice: "Speaker 1", Text: "Sam, can you call the clerk about the Miller hearing by Monday?"},
		{At: 20, Voice: "Speaker 2", Text: "Sure. And I'll send the Alvarez letter."},
		{At: 30, Voice: "Speaker 3", Text: "I'll scan the old files."},
		{At: 40, Voice: "Speaker 1", Text: "We never renewed the lease. The toner can wait for Patricia."},
	}
}

func TestCheckTakesNothingOnTrust(t *testing.T) {
	m, lines := testMeeting()
	a, err := Parse("Here you go:\n```json\n" + `{"tasks": [
		{"title": "Call the clerk about the Miller hearing", "who": "Sam Okoye", "how": "named", "due": "2027-01-04", "quote": "can you call the clerk about the Miller hearing by Monday", "sure": true},
		{"title": "Send the Alvarez letter", "who": "Sam Okoye", "how": "speaker", "due": "", "quote": "I'll send the Alvarez letter.", "sure": true},
		{"title": "Scan the old files", "who": "Dana Reyes", "how": "speaker", "due": "", "quote": "I'll scan the old files", "sure": true},
		{"title": "Buy a boat", "who": "Sam Okoye", "how": "named", "due": "2020-01-01", "quote": "Buy a boat, Sam", "sure": true},
		{"title": "order TONER!", "who": "", "how": "", "due": "", "quote": "The toner can wait", "sure": true}],
		"changes": [{"ref": "C1", "who": "Patricia Reyes", "how": "named", "quote": "The toner can wait for Patricia"}, {"ref": "C1", "dropped": true, "quote": "forget the toner"}, {"ref": "C9", "dropped": true, "quote": "The toner can wait"}],
		"same": [{"ref": "abcd1234", "quote": "We never renewed the lease"}, {"ref": "made-up", "quote": "x"}], "summary": ["The lease is still open."]}` + "\n```")
	if err != nil {
		t.Fatal(err)
	}
	got := m.Check(a, lines)
	if len(got.Cards) != 5 {
		t.Fatalf("cards %+v", got.Cards)
	}
	for i, want := range []struct {
		who, due string
		maybe    bool
		why      string
	}{{"u-sam", "2027-01-04", false, ""}, {"u-sam", "", false, ""}, {"", "", true, "It may be for Dana Reyes."}, {"u-sam", "", true, "The exact words were not found"}, {"", "", false, "abcd1234"}} {
		c := got.Cards[i]
		if string(c.Who) != want.who || c.Due != want.due || c.Maybe() != want.maybe || !strings.Contains(c.Doubt()+c.Ref, want.why) {
			t.Errorf("card %d is %+v, not %+v", i, c, want)
		}
	}
	if c := got.Cards[2]; !c.Took || c.By != "Speaker 3" {
		t.Errorf("%+v isn't what Speaker 3 took on", c)
	}
	if !got.Cards[4].Again || got.Cards[4].Title != "Renew the lease" {
		t.Errorf("the open task came back as %+v", got.Cards[4])
	}
	if len(got.Changes) != 1 || got.Changes[0].Who != "u-pat" || got.Changes[0].Dropped {
		t.Errorf("changes %+v", got.Changes)
	}
	if len(got.Summary) != 1 {
		t.Errorf("summary %v", got.Summary)
	}
}

// What a person took off the board stays off, whatever a later reading says.
func TestATaskTakenOffStaysOff(t *testing.T) {
	m, lines := testMeeting()
	m.Cards[0].Off = true
	a, err := Parse(`{"tasks": [{"title": "Order toner", "quote": "The toner can wait", "sure": true}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Check(a, lines); len(got.Cards) != 0 {
		t.Errorf("it came back as %+v", got.Cards)
	}
	if ask := m.Ask(nil, lines); !strings.Contains(ask, "never to be put down again:\nOrder toner\n") || strings.Contains(ask, "C1 |") {
		t.Errorf("the model isn't told:\n%s", ask)
	}
}

func TestAskShowsWhoSpoke(t *testing.T) {
	m, lines := testMeeting()
	ask := m.Ask(lines[:1], lines[1:])
	for _, want := range []string{"Tuesday 2026-12-29", "Monday 2027-01-04", "C1 | Order toner | Sam Okoye", "abcd1234 | Renew the lease", "[0:20] Sam Okoye: Sure.", "[0:30] Speaker 3: I'll scan", "--- NEW LINES ---"} {
		if !strings.Contains(ask, want) {
			t.Errorf("no %q in\n%s", want, ask)
		}
	}
	if _, err := Parse("I can't do that."); err == nil {
		t.Error("an answer without a list was read")
	}
	if Clock(3725) != "1:02:05" || Clock(65) != "1:05" {
		t.Error("clock")
	}
}
