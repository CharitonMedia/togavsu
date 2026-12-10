package core

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestCalendarMatterEventsInBatches covers the matter filter that ListEvents pushes into
// Postgres.EventsAfter (AC-017, the matter page's events and upcoming panels): with the
// matter and the after cursor in one query, every batch holds only that matter's events,
// in start then id order, with none skipped or repeated across batches, attendees intact,
// the window still applied, and a matter the caller can't read still not found.
func TestCalendarMatterEventsInBatches(t *testing.T) {
	f := newFin(t)
	ctx := context.Background()
	alpha, _ := f.matter("Alder Batch Matter", "", nil)
	beta, _ := f.matter("Birch Batch Matter", "", nil)
	walled, _ := f.matter("Cedar Walled Matter", "", nil)
	f.admin.must(http.StatusOK, "PUT", "/api/v1/matters/"+walled+"/wall", map[string]any{"user_ids": []string{f.adminID, f.attyID}})
	staffID := str(t, f.staff.must(http.StatusOK, "GET", "/api/v1/me", nil).json, "id")
	admin := domain.Principal{UserID: domain.ID(f.adminID), Roles: []domain.Role{domain.RoleAdmin, domain.RoleAttorney}, Source: domain.SourceUI}
	staff := domain.Principal{UserID: domain.ID(staffID), Roles: []domain.Role{domain.RoleStaff}, Source: domain.SourceUI}
	store := calendar.NewPostgres(f.app.Pool)

	// Hourly slots from a base day well in the future, so no fixture event shares them.
	base := time.Now().UTC().AddDate(0, 0, 40).Truncate(24 * time.Hour)
	slot := func(h int) time.Time { return base.Add(time.Duration(h) * time.Hour) }
	atty, adminU := domain.ID(f.attyID), domain.ID(f.adminID)
	type seed struct {
		matter    string
		hour      int
		attendees []domain.ID
	}
	// alpha and beta interleave; hours 2, 5 and 9 hold two alpha events, and hours 2,
	// 5 and 7 hold events of both matters. Hour 0 and hour 12 fall outside the window
	// used below; the walled matter shares slots too.
	seeds := []seed{
		{alpha, 0, []domain.ID{atty}},
		{beta, 1, []domain.ID{atty}},
		{alpha, 2, []domain.ID{atty}}, {alpha, 2, nil}, {beta, 2, []domain.ID{atty, adminU}},
		{alpha, 3, []domain.ID{adminU}},
		{walled, 3, []domain.ID{atty}},
		{beta, 4, nil},
		{alpha, 5, []domain.ID{atty, adminU}}, {alpha, 5, []domain.ID{atty}}, {beta, 5, nil}, {walled, 5, nil},
		{alpha, 6, nil},
		{alpha, 7, []domain.ID{atty}}, {beta, 7, []domain.ID{atty}},
		{beta, 8, nil},
		{alpha, 9, []domain.ID{adminU}}, {alpha, 9, []domain.ID{atty}},
		{alpha, 10, []domain.ID{atty}},
		{beta, 11, []domain.ID{atty}},
		{alpha, 12, []domain.ID{atty}},
	}
	type want struct {
		ID        domain.ID
		Start     int64
		Matter    domain.ID
		Attendees []domain.ID
	}
	var all []want
	for i, s := range seeds {
		id, err := domain.NewID()
		if err != nil {
			t.Fatal(err)
		}
		start := slot(s.hour)
		row := calendar.Event{CalendarEvent: domain.CalendarEvent{
			Title: "Batch event", Kind: "client_meeting", StartsAt: start.UnixMicro(), EndsAt: start.Add(time.Hour).UnixMicro(),
			MatterID: domain.ID(s.matter),
		}, Attendees: s.attendees}
		row.ID, row.CreatedBy = id, adminU
		row.CreatedAt, row.UpdatedAt = time.Now().UTC().Add(time.Duration(i)*time.Microsecond), time.Now().UTC()
		if err := store.PutEvent(ctx, row); err != nil {
			t.Fatal(err)
		}
		all = append(all, want{ID: id, Start: row.StartsAt, Matter: row.MatterID, Attendees: s.attendees})
	}
	// Start then id: the order of the start index the SQL reads through.
	sort.Slice(all, func(i, j int) bool {
		return all[i].Start < all[j].Start || all[i].Start == all[j].Start && all[i].ID < all[j].ID
	})
	// The window keeps hours 1 to 11: hour 0 ends as it opens, hour 12 starts as it closes.
	from, to := slot(1), slot(12)
	inWindow := func(w want) bool { return w.Start >= from.UnixMicro() && w.Start < to.UnixMicro() }
	expect := func(matter string, keep func(want) bool) []want {
		var out []want
		for _, w := range all {
			if string(w.Matter) == matter && inWindow(w) && (keep == nil || keep(w)) {
				out = append(out, w)
			}
		}
		return out
	}
	hasAtty := func(w want) bool {
		for _, u := range w.Attendees {
			if u == atty {
				return true
			}
		}
		return false
	}
	sameUsers := func(a, b []domain.ID) bool {
		x, y := append([]domain.ID{}, a...), append([]domain.ID{}, b...)
		sort.Slice(x, func(i, j int) bool { return x[i] < x[j] })
		sort.Slice(y, func(i, j int) bool { return y[i] < y[j] })
		return len(x) == len(y) && (len(x) == 0 || reflect.DeepEqual(x, y))
	}
	check := func(what string, got []calendar.Event, exp []want) {
		t.Helper()
		seen := map[domain.ID]bool{}
		for i, e := range got {
			if seen[e.ID] {
				t.Fatalf("%s: event %s listed twice", what, e.ID)
			}
			seen[e.ID] = true
			if i >= len(exp) {
				t.Fatalf("%s: %d events, want %d; extra %s on matter %s", what, len(got), len(exp), e.ID, e.MatterID)
			}
			w := exp[i]
			if e.ID != w.ID || e.MatterID != w.Matter || e.StartsAt != w.Start {
				t.Fatalf("%s: row %d is %s (matter %s, start %d), want %s (matter %s, start %d)", what, i, e.ID, e.MatterID, e.StartsAt, w.ID, w.Matter, w.Start)
			}
			if !sameUsers(e.Attendees, w.Attendees) {
				t.Fatalf("%s: event %s attendees %v, want %v", what, e.ID, e.Attendees, w.Attendees)
			}
		}
		if len(got) != len(exp) {
			t.Fatalf("%s: %d events, want %d", what, len(got), len(exp))
		}
	}

	alphaAll, betaAll := expect(alpha, nil), expect(beta, nil)
	if len(alphaAll) < 9 || len(betaAll) < 7 {
		t.Fatalf("seed too small: %d alpha, %d beta in the window", len(alphaAll), len(betaAll))
	}

	t.Run("ListEvents with a matter and Max", func(t *testing.T) {
		for _, m := range []struct {
			name, id string
			all      []want
		}{{"alpha", alpha, alphaAll}, {"beta", beta, betaAll}} {
			// Max at, above and below the matter's count: the whole list, or its first Max.
			for _, max := range []int{len(m.all), len(m.all) + 5, 2, 3} {
				got, err := f.app.Calendar.ListEvents(ctx, admin, calendar.EventFilter{MatterID: domain.ID(m.id), From: from, To: to, Max: max})
				if err != nil {
					t.Fatal(err)
				}
				check(m.name+" batched", got, m.all[:min(max, len(m.all))])
			}
			// The unbatched read (Max zero) agrees with the batched one.
			got, err := f.app.Calendar.ListEvents(ctx, admin, calendar.EventFilter{MatterID: domain.ID(m.id), From: from, To: to})
			if err != nil {
				t.Fatal(err)
			}
			check(m.name+" unbatched", got, m.all)
		}
		// A filter the SQL doesn't apply (the attendee) leaves gaps in each batch of
		// Max 2, so the read crosses several batches through the after cursor.
		for _, max := range []int{2, 3} {
			exp := expect(alpha, hasAtty)
			got, err := f.app.Calendar.ListEvents(ctx, admin, calendar.EventFilter{MatterID: domain.ID(alpha), UserID: atty, From: from, To: to, Max: max})
			if err != nil {
				t.Fatal(err)
			}
			check("alpha with the attorney, first Max", got, exp[:min(max, len(exp))])
			got, err = f.app.Calendar.ListEvents(ctx, admin, calendar.EventFilter{MatterID: domain.ID(alpha), UserID: atty, From: from, To: to, Max: len(exp)})
			if err != nil {
				t.Fatal(err)
			}
			check("alpha with the attorney, all", got, exp)
		}
		// The window: the hour-0 and hour-12 alpha events are left out.
		got, err := f.app.Calendar.ListEvents(ctx, admin, calendar.EventFilter{MatterID: domain.ID(alpha), From: slot(4), To: slot(8), Max: 2})
		if err != nil {
			t.Fatal(err)
		}
		var mid []want
		for _, w := range alphaAll {
			if w.Start >= slot(4).UnixMicro() && w.Start < slot(8).UnixMicro() {
				mid = append(mid, w)
			}
		}
		check("alpha hours 4 to 8", got, mid[:2])
		// A matter the caller can't read is not found, as before.
		_, err = f.app.Calendar.ListEvents(ctx, staff, calendar.EventFilter{MatterID: domain.ID(walled), From: from, To: to, Max: 2})
		var api *domain.APIError
		if !errors.As(err, &api) || api.Code != domain.CodeNotFound {
			t.Fatalf("staff listing the walled matter's events: %v, want not found", err)
		}
		// Staff still read the open matter's events.
		got, err = f.app.Calendar.ListEvents(ctx, staff, calendar.EventFilter{MatterID: domain.ID(beta), From: from, To: to, Max: len(betaAll)})
		if err != nil {
			t.Fatal(err)
		}
		check("beta as staff", got, betaAll)
	})

	t.Run("Postgres.EventsAfter with a matter and the after cursor", func(t *testing.T) {
		walk := func(matter domain.ID, limit int) []calendar.Event {
			t.Helper()
			var out []calendar.Event
			var after calendar.Event
			for batches := 0; ; batches++ {
				if batches > 100 {
					t.Fatal("EventsAfter did not finish")
				}
				rows, err := store.EventsAfter(ctx, from, to, matter, after, limit)
				if err != nil {
					t.Fatal(err)
				}
				if len(rows) > limit {
					t.Fatalf("batch of %d rows, limit %d", len(rows), limit)
				}
				for _, r := range rows {
					if !matter.IsZero() && r.MatterID != matter {
						t.Fatalf("matter %s batch held matter %s's event %s", matter, r.MatterID, r.ID)
					}
				}
				out = append(out, rows...)
				if len(rows) < limit {
					return out
				}
				after = rows[len(rows)-1]
			}
		}
		for _, limit := range []int{1, 2, 3} {
			check("alpha batches", walk(domain.ID(alpha), limit), alphaAll)
			check("beta batches", walk(domain.ID(beta), limit), betaAll)
		}
		// Without a matter the cursor's parameters keep their old numbers: every
		// seeded event in the window, in order, once.
		var seeded []want
		for _, w := range all {
			if inWindow(w) {
				seeded = append(seeded, w)
			}
		}
		ours := map[domain.ID]bool{}
		for _, w := range all {
			ours[w.ID] = true
		}
		var got []calendar.Event
		for _, e := range walk("", 2) {
			if ours[e.ID] {
				got = append(got, e)
			}
		}
		check("every matter's batches", got, seeded)
	})
}
