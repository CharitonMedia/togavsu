package msgraph_test

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calsync/msgraph"
	"github.com/CharitonMedia/togavsu/internal/calsync/msgraph/msgraphfake"
)

func deltaRequests(f *msgraphfake.Server) []msgraphfake.Request {
	var out []msgraphfake.Request
	for _, r := range f.Requests() {
		if strings.HasSuffix(r.Path, "/calendarView/delta") {
			out = append(out, r)
		}
	}
	return out
}

// CAL-06: a time change made in Outlook comes back through delta links,
// along with outside deletions and outside-only events.
func TestCAL06DeltaPagingAndDeltaLink(t *testing.T) {
	f := msgraphfake.New(t)
	c := newClient(t, f)
	ctx := context.Background()
	cal := f.DefaultCalendar(jordan)
	w := msgraph.WindowAround(f.Now(), 30, 365)

	var pushed []msgraph.Event
	for i := range 5 {
		in := hearing(f)
		in.TogavsuID = "evt-" + string(rune('a'+i))
		in.Start = in.Start.Add(time.Duration(i) * 24 * time.Hour)
		in.End = in.Start.Add(time.Hour)
		ev, err := c.CreateEvent(ctx, jordan, cal, in)
		if err != nil {
			t.Fatal(err)
		}
		pushed = append(pushed, ev)
	}

	// Page by page: two, two, one, then a deltaLink.
	opt := msgraph.DeltaOptions{PageSize: 2}
	link, pages, seen := "", 0, 0
	for {
		p, err := c.Delta(ctx, jordan, cal, w, link, opt)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		seen += len(p.Events)
		if p.DeltaLink != "" {
			link = p.DeltaLink
			break
		}
		link = p.NextLink
	}
	if pages != 3 || seen != 5 || !strings.Contains(link, "$deltatoken=") {
		t.Fatalf("pages %d seen %d link %s", pages, seen, link)
	}
	reqs := deltaRequests(f)
	first, _ := url.ParseQuery(reqs[0].RawQuery)
	if first.Get("startDateTime") != w.Start.Format(time.RFC3339) || first.Get("endDateTime") != w.End.Format(time.RFC3339) {
		t.Fatalf("first call window %s", reqs[0].RawQuery)
	}
	for _, r := range reqs[1:] {
		q, _ := url.ParseQuery(r.RawQuery)
		if q.Has("startDateTime") || !q.Has("$skiptoken") && !q.Has("$deltatoken") {
			t.Fatalf("later call %s", r.RawQuery)
		}
	}
	for _, r := range reqs {
		if p := strings.Join(r.Header.Values("Prefer"), ","); !strings.Contains(p, `outlook.timezone="UTC"`) || !strings.Contains(p, "odata.maxpagesize=2") {
			t.Fatalf("prefer %q", p)
		}
	}

	// Nothing changed: an empty round with a new link.
	res, err := c.SyncDelta(ctx, jordan, cal, w, link, opt)
	if err != nil || len(res.Events) != 0 || res.DeltaLink == "" {
		t.Fatalf("quiet round %+v %v", res, err)
	}
	link = res.DeltaLink

	// Changes in Outlook: a new time, a deletion, an outside-only event.
	f.Advance(10 * time.Minute)
	newStart := pushed[0].Start.Add(3 * time.Hour)
	f.OutsideUpdate(jordan, cal, pushed[0].ID, func(e *msgraphfake.Event) {
		e.Start, e.End = newStart, newStart.Add(time.Hour)
	})
	f.OutsideDelete(jordan, cal, pushed[1].ID)
	outside := f.OutsideCreate(jordan, cal, msgraphfake.Event{Subject: "Dentist", Start: f.Now().Add(48 * time.Hour), End: f.Now().Add(49 * time.Hour)})

	res, err = c.SyncDelta(ctx, jordan, cal, w, link, msgraph.DeltaOptions{ResolveTogavsuIDs: true})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]msgraph.Event{}
	for _, e := range res.Events {
		byID[e.ID] = e
	}
	if len(res.Events) != 3 || res.DeltaLink == "" || res.DeltaLink == link {
		t.Fatalf("round %+v", res)
	}
	moved := byID[pushed[0].ID]
	if !moved.Start.Equal(newStart) || moved.TogavsuID != "evt-a" || !moved.LastModified.Equal(f.Now()) || moved.Body.Content != "Bring exhibit binder." {
		t.Fatalf("moved %+v", moved)
	}
	if !byID[pushed[1].ID].Removed {
		t.Fatalf("deleted %+v", byID[pushed[1].ID])
	}
	if e := byID[outside]; e.TogavsuID != "" || e.Subject != "Dentist" || e.Organizer.Address != jordan || e.Removed {
		t.Fatalf("outside %+v", e)
	}
	for _, r := range deltaRequests(f) {
		if strings.Contains(r.RawQuery, "expand") {
			t.Fatal("delta must not send $expand")
		}
	}
}

// A token that expires between pages is replaced and paging carries on.
func TestDeltaSurvivesTokenExpiryBetweenPages(t *testing.T) {
	f := msgraphfake.New(t)
	c := newClient(t, f)
	ctx := context.Background()
	cal := f.DefaultCalendar(jordan)
	for i := range 3 {
		f.OutsideCreate(jordan, cal, msgraphfake.Event{Subject: "Call", Start: f.Now().Add(time.Duration(i+1) * time.Hour), End: f.Now().Add(time.Duration(i+2) * time.Hour)})
	}
	w := msgraph.WindowAround(f.Now(), 30, 365)
	p, err := c.Delta(ctx, jordan, cal, w, "", msgraph.DeltaOptions{PageSize: 1})
	if err != nil || p.NextLink == "" {
		t.Fatal(err)
	}
	f.Advance(2 * time.Hour)
	p, err = c.Delta(ctx, jordan, cal, w, p.NextLink, msgraph.DeltaOptions{PageSize: 1})
	if err != nil || len(p.Events) != 1 || f.TokenRequests() != 2 {
		t.Fatalf("%+v %v tokens %d", p, err, f.TokenRequests())
	}
}

// Microsoft can drop a stored sync state; the client says so with a
// distinct error and a fresh full sync works.
func TestDeltaResyncRequiredIsDistinct(t *testing.T) {
	f := msgraphfake.New(t)
	c := newClient(t, f)
	ctx := context.Background()
	cal := f.DefaultCalendar(jordan)
	f.OutsideCreate(jordan, cal, msgraphfake.Event{Subject: "Call", Start: f.Now().Add(time.Hour), End: f.Now().Add(2 * time.Hour)})
	w := msgraph.WindowAround(f.Now(), 30, 365)
	res, err := c.SyncDelta(ctx, jordan, cal, w, "", msgraph.DeltaOptions{})
	if err != nil {
		t.Fatal(err)
	}
	f.InvalidateSyncState()
	_, err = c.SyncDelta(ctx, jordan, cal, w, res.DeltaLink, msgraph.DeltaOptions{})
	var e *msgraph.Error
	if !errors.Is(err, msgraph.ErrResyncRequired) || !errors.As(err, &e) || e.Status != 410 || e.Code != "SyncStateNotFound" || errors.Is(err, msgraph.ErrNotFound) {
		t.Fatalf("resync: %#v", err)
	}
	res, err = c.SyncDelta(ctx, jordan, cal, w, "", msgraph.DeltaOptions{})
	if err != nil || len(res.Events) != 1 {
		t.Fatalf("full sync after resync %+v %v", res, err)
	}
	// Graph's 400 SyncStateInvalid reads the same way.
	f.Fail(msgraphfake.Fault{PathContains: "/delta", Status: 400, Code: "SyncStateInvalid", Message: "The sync state is invalid.", Times: 1})
	if _, err := c.SyncDelta(ctx, jordan, cal, w, res.DeltaLink, msgraph.DeltaOptions{}); !errors.Is(err, msgraph.ErrResyncRequired) {
		t.Fatal(err)
	}
	if _, err := c.Delta(ctx, jordan, cal, msgraph.Window{Start: w.End, End: w.Start}, "", msgraph.DeltaOptions{}); kindOf(err) != msgraph.KindConfig {
		t.Fatal(err)
	}
}

// CAL-11: a recurring series made in Outlook comes in as its occurrences
// inside the window and none outside it.
func TestCAL11RecurringSeriesExpandedInsideWindowOnly(t *testing.T) {
	f := msgraphfake.New(t)
	c := newClient(t, f)
	ctx := context.Background()
	cal := f.DefaultCalendar(riley)
	now := f.Now()
	first := now.AddDate(0, 0, -60).Truncate(24 * time.Hour).Add(14 * time.Hour)
	series := f.OutsideCreate(riley, cal, msgraphfake.Event{
		Subject: "Staff meeting", Start: first, End: first.Add(30 * time.Minute),
		Recurrence: &msgraphfake.Recurrence{Pattern: "weekly", Interval: 1, Count: 80},
	})
	w := msgraph.WindowAround(now, 30, 365)
	res, err := c.SyncDelta(ctx, riley, cal, w, "", msgraph.DeltaOptions{PageSize: 7, ResolveTogavsuIDs: true})
	if err != nil {
		t.Fatal(err)
	}
	want := 0
	for i := range 80 {
		s := first.AddDate(0, 0, 7*i)
		if s.Add(30*time.Minute).After(w.Start) && s.Before(w.End) {
			want++
		}
	}
	if want == 0 || want == 80 || len(res.Events) != want {
		t.Fatalf("got %d occurrences, want %d", len(res.Events), want)
	}
	for _, e := range res.Events {
		if e.Type != "occurrence" || e.SeriesMasterID != series || e.Start.Before(w.Start.Add(-30*time.Minute)) || !e.Start.Before(w.End) || e.Removed {
			t.Fatalf("occurrence %+v", e)
		}
	}
	// Deleting the series in Outlook removes each occurrence.
	f.OutsideDelete(riley, cal, series)
	res2, err := c.SyncDelta(ctx, riley, cal, w, res.DeltaLink, msgraph.DeltaOptions{})
	if err != nil || len(res2.Events) != want || !res2.Events[0].Removed || res2.Events[0].ID != res.Events[0].ID {
		t.Fatalf("series delete %d %v", len(res2.Events), err)
	}
}

func TestDeltaWithoutPreferUTCWouldBeCaught(t *testing.T) {
	// The fake answers in the mailbox's own Windows zone when Prefer is
	// missing, which the client can't read. This proves every read sends it.
	f := msgraphfake.New(t)
	c := newClient(t, f)
	cal := f.DefaultCalendar(jordan)
	f.OutsideCreate(jordan, cal, msgraphfake.Event{Subject: "Call", Start: f.Now().Add(time.Hour), End: f.Now().Add(2 * time.Hour)})
	if _, err := c.SyncDelta(context.Background(), jordan, cal, msgraph.WindowAround(f.Now(), 30, 365), "", msgraph.DeltaOptions{}); err != nil {
		t.Fatal(err)
	}
}

// An event deleted between the delta page and the read that resolves its
// Togavsu id comes back as removed.
func TestResolveTogavsuIDsTreatsAMissingEventAsRemoved(t *testing.T) {
	f := msgraphfake.New(t)
	c := newClient(t, f)
	cal := f.DefaultCalendar(jordan)
	id := f.OutsideCreate(jordan, cal, msgraphfake.Event{Subject: "Call", Start: f.Now().Add(time.Hour), End: f.Now().Add(2 * time.Hour)})
	f.Fail(msgraphfake.Fault{Method: "GET", PathContains: "/events/" + id, Status: 404, Code: "ErrorItemNotFound", Message: "The specified object was not found in the store.", Times: 1})
	res, err := c.SyncDelta(context.Background(), jordan, cal, msgraph.WindowAround(f.Now(), 30, 365), "", msgraph.DeltaOptions{ResolveTogavsuIDs: true})
	if err != nil || len(res.Events) != 1 || !res.Events[0].Removed || res.Events[0].ID != id {
		t.Fatalf("%+v %v", res, err)
	}
}

// A bare 410 from delta, with no error code, still means a full sync.
func TestDelta410WithoutCodeIsResync(t *testing.T) {
	f := msgraphfake.New(t)
	c := newClient(t, f)
	cal := f.DefaultCalendar(jordan)
	f.Fail(msgraphfake.Fault{PathContains: "/calendarView/delta", Status: 410, Times: 1})
	_, err := c.SyncDelta(context.Background(), jordan, cal, msgraph.WindowAround(f.Now(), 30, 365), "", msgraph.DeltaOptions{})
	if !errors.Is(err, msgraph.ErrResyncRequired) {
		t.Fatal(err)
	}
}
