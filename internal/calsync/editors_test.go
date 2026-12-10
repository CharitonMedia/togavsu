package calsync_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calendar"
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
			f.sync.UseBackground(context.Background(), func(fn func()) bool { spawned++; go fn(); return true })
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

// stallingList is the in-memory provider with a change list that waits until its
// context ends, like a provider that stopped answering.
type stallingList struct {
	*calfake.Fake
	listing chan struct{}
}

func (s *stallingList) ListChanges(ctx context.Context, _, _ string, _ Window) (Changes, error) {
	s.listing <- struct{}{}
	<-ctx.Done()
	return Changes{}, ctx.Err()
}

// A pull a push notice started stops when the core's background context ends, and the
// stop is no failure on the link. Once the background group takes no more work, a
// notice is dropped and leaves nothing waiting, so a later notice still pulls.
func TestPushPullStopsWithTheCore(t *testing.T) {
	f := newFixture(t)
	f.set(SettingPush, "true")
	if err := f.sync.Tick(f.ctx); err != nil {
		t.Fatal(err)
	}
	l, _ := f.mem.Link(f.ctx, f.firm.ID)
	token := f.fake.WatchToken(l.WatchID)
	s := &stallingList{Fake: f.fake, listing: make(chan struct{}, 1)}
	f.provider = s
	f.sync.Forget(f.acct.ID)
	bg, stop := context.WithCancel(context.Background())
	var mu sync.Mutex
	closed := false
	f.sync.UseBackground(bg, func(fn func()) bool {
		mu.Lock()
		defer mu.Unlock()
		if closed {
			return false
		}
		go fn()
		return true
	})
	if err := f.sync.Pushed(f.ctx, l.ID, token); err != nil {
		t.Fatal(err)
	}
	<-s.listing
	stop()
	f.sync.WaitPulls()
	if l, _ := f.mem.Link(f.ctx, f.firm.ID); l.LastError != "" {
		t.Fatalf("the stop left a failure: %q", l.LastError)
	}
	for _, h := range f.history() {
		if strings.Contains(h, "canceled") {
			t.Fatalf("the stop reached the history: %v", f.history())
		}
	}
	// A notice after the stop starts nothing.
	if err := f.sync.Pushed(f.ctx, l.ID, token); err != nil {
		t.Fatal(err)
	}
	f.sync.WaitPulls()
	// The group no longer takes work: the notice is dropped, not left waiting.
	f.sync.UseBackground(context.Background(), nil)
	mu.Lock()
	closed = true
	mu.Unlock()
	if err := f.sync.Pushed(f.ctx, l.ID, token); err != nil {
		t.Fatal(err)
	}
	f.sync.WaitPulls()
	select {
	case <-s.listing:
		t.Fatal("a notice after close read the calendar")
	default:
	}
	// A later notice on an open group pulls as before.
	f.provider = nil
	f.sync.Forget(f.acct.ID)
	f.sync.UseBackground(context.Background(), func(fn func()) bool { go fn(); return true })
	f.fake.OutsideAdd(firmCal, Remote{Title: "Office closed", Start: f.at(24, 0), End: f.at(25, 0), AllDay: true}, "jordan@example-law.test")
	if err := f.sync.Pushed(f.ctx, l.ID, token); err != nil {
		t.Fatal(err)
	}
	f.sync.WaitPulls()
	if rows, _ := f.cal.ListEvents(f.ctx, f.riley, calendar.EventFilter{Origin: calendar.OriginExternal}); len(rows) != 1 || rows[0].Title != "Office closed" {
		t.Fatalf("the later notice didn't pull: %+v", rows)
	}
}
