package calsync_test

import (
	"context"
	"testing"
	"time"

	. "github.com/CharitonMedia/togavsu/internal/calsync"
	"github.com/CharitonMedia/togavsu/internal/calsync/calfake"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// slowFinder is the in-memory provider with an EditorFinder that answers only when
// the test lets it, so a test can see that a pull doesn't wait for it.
type slowFinder struct {
	*calfake.Fake
	asked   chan []EditorChange
	release chan []Editor
}

func (s *slowFinder) FindEditors(_ context.Context, _ string, changes []EditorChange) []Editor {
	s.asked <- changes
	return <-s.release
}

// useFinder signs the fixture's accounts in to the fake through a slowFinder.
func useFinder(f *fixture) *slowFinder {
	s := &slowFinder{Fake: f.fake, asked: make(chan []EditorChange, 1), release: make(chan []Editor)}
	f.provider = s
	f.sync.Forget(f.acct.ID)
	return s
}

// movedOutside moves the fixture's hearing in the outside calendar with no editor named,
// the way Google's Events API reports a change, and marks it for the provider's lookup.
func movedOutside(f *fixture) (string, time.Time) {
	e := f.hearing("Motion hearing")
	r := f.remote(firmCal, e)
	f.clock.Add(time.Minute)
	moved := f.at(22, 14)
	if err := f.fake.OutsideEdit(firmCal, r.ID, "", func(x *Remote) {
		x.Start, x.End = moved, moved.Add(time.Hour)
		x.FindEditor = true
	}); err != nil {
		f.t.Fatal(err)
	}
	return r.ID, moved
}

// CAL-05: when the provider names who made a change only after the pull, such as from
// Google's Workspace audit log, the pull writes the change and saves its token without
// waiting for the lookup. The lookup then adds a history line with the email, or with
// the reason none is shown, and the pull's results are the same whatever it answers.
func TestCAL05EditorLookupNeverHoldsThePull(t *testing.T) {
	for _, c := range []struct {
		name   string
		answer Editor
		line   string
	}{
		{"email found", Editor{Email: "riley@example-law.test"}, "Changed in Google Calendar by riley@example-law.test"},
		{"no email", Editor{Why: "the Google Workspace audit log couldn't be read just now"},
			"Changed in Google Calendar (no email is shown because the Google Workspace audit log couldn't be read just now)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			s := useFinder(f)
			id, moved := movedOutside(f)
			spawned := 0
			f.sync.UseBackground(func(fn func()) { spawned++; go fn() })
			res := f.pull(f.firm)
			// The pull is back while the lookup still waits for its answer.
			asked := <-s.asked
			if res != (PullResult{Changed: 1}) {
				t.Fatalf("pull %+v", res)
			}
			got, _ := f.cal.StoredEvent(f.ctx, f.eventOf(id))
			if !got.Start().Equal(moved) {
				t.Fatalf("event %v", got.Start())
			}
			link, _ := f.mem.Link(f.ctx, f.firm.ID)
			if link.SyncToken == "" || link.LastError != "" {
				t.Fatalf("link %+v", link)
			}
			if len(asked) != 1 || asked[0].EventID != id || asked[0].Changed.IsZero() {
				t.Fatalf("lookup %+v", asked)
			}
			if !contains(f.history(), "Changed in Google Calendar") || contains(f.history(), c.line) {
				t.Fatalf("history before the lookup %v", f.history())
			}
			s.release <- []Editor{c.answer}
			f.sync.WaitPulls()
			h := f.history()
			if h[len(h)-1] != c.line {
				t.Fatalf("history %v", h)
			}
			// The next pull has nothing new and looks nothing up.
			if res := f.pull(f.firm); res.Changed != 0 || spawned != 1 {
				t.Fatalf("second pull %+v, %d lookups", res, spawned)
			}
		})
	}
}

// eventOf is the Togavsu event an outside event on the firm calendar stands for.
func (f *fixture) eventOf(outsideID string) domain.ID {
	f.t.Helper()
	for _, r := range f.fake.Events(firmCal) {
		if r.ID == outsideID {
			return domain.ID(r.TogavsuID)
		}
	}
	f.t.Fatalf("no outside event %s", outsideID)
	return ""
}
