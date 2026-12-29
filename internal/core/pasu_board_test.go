package core

import (
	"slices"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasutasks"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// The words carry the meaning, so they have to be right without the color.
func TestPasuDueInWords(t *testing.T) {
	tuesday := time.Date(2026, 12, 29, 23, 30, 0, 0, time.FixedZone("Central", -6*3600))
	for raw, want := range map[string]pasuDue{
		"":           {},
		"2026-12-19": {Label: "10 days late", Tone: "late"},
		"2026-12-28": {Label: "1 day late", Tone: "late"},
		"2026-12-29": {Label: "Today", Tone: "soon", Week: true},
		"2026-12-30": {Label: "Tomorrow", Tone: "soon", Week: true},
		"2027-01-03": {Label: "Sun, Jan 3", Tone: "later", Week: true},
		"2027-01-04": {Label: "Mon, Jan 4", Tone: "later"},
		"2028-01-04": {Label: "Jan 4, 2028", Tone: "later"},
	} {
		if got := pasuDueOn(raw, tuesday); got != want {
			t.Errorf("%q: %+v, want %+v", raw, got, want)
		}
	}
	sunday := time.Date(2027, 1, 3, 8, 0, 0, 0, time.UTC)
	if !pasuDueOn("2027-01-03", sunday).Week || pasuDueOn("2027-01-04", sunday).Week {
		t.Error("the week ends on Sunday")
	}
}

func TestPasuPeopleKeepTheirColor(t *testing.T) {
	staff := []practice.StaffChoice{{ID: "03", Name: "Zoe"}, {ID: "01", Name: "Dana van der Reyes"}, {ID: "02", Name: "éloise whitlock"}}
	people := pasuPeople(staff)
	if people["01"].Initials != "DR" || people["02"].Initials != "ÉW" || people["03"].Initials != "Z" {
		t.Fatalf("initials: %+v", people)
	}
	if people["01"].Tint != "0" || people["02"].Tint != "1" || people["03"].Tint != "2" {
		t.Fatalf("two people share a color: %+v", people)
	}
	if again := pasuPeople(append(staff, practice.StaffChoice{ID: "04", Name: "New Hire"})); again["01"].Tint != "0" || again["03"].Tint != "2" {
		t.Fatalf("a new hire changed somebody's color: %+v", again)
	}
}

func TestPasuCardOrder(t *testing.T) {
	card := func(id, due, priority, updated string) pasuCard {
		return pasuCard{Task: pasutasks.Task{ID: domain.ID(id), DueOn: due, Priority: priority, UpdatedAt: updated}}
	}
	order := func(state string) string {
		cards := []pasuCard{card("a", "", "urgent", "3"), card("b", "2027-01-04", "low", "1"), card("c", "2027-01-04", "high", "2"), card("d", "2026-12-28", "low", "4")}
		sortPasuCards(state, cards)
		return string(slices.Concat([]byte(cards[0].ID), []byte(cards[1].ID), []byte(cards[2].ID), []byte(cards[3].ID)))
	}
	if got := order("open"); got != "dcba" {
		t.Fatalf("open cards in order %s, want what is due first, then how urgent, then no date", got)
	}
	if got := order("done"); got != "dacb" {
		t.Fatalf("done cards in order %s, want the latest change first", got)
	}
}
