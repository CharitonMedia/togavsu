package calsync

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

// PullResult counts what one pull of a linked calendar did.
type PullResult struct {
	Added    int `json:"added"`
	Changed  int `json:"changed"`
	Removed  int `json:"removed"`
	PutBack  int `json:"put_back"`
	Outside  int `json:"outside_window"`
	Sent     int `json:"sent"`
	Unneeded int `json:"unchanged"`
}

// UntitledEvent is the title an outside event with none comes in with.
const UntitledEvent = "Untitled event"

// SyncLink pulls one linked calendar now (PRD 6.5): changes made outside come into
// Togavsu, and on the first pull Togavsu's events in the window go out to it. An
// outside calendar refusing a write the pull makes (a protected event put back, or a
// change passed on to another linked calendar) is recorded on that one copy, which
// waits in the queue and is marked failed after calendar.sync_retry_limit tries; the
// rest of the list still comes in and the sync token is saved. Only an error in
// Togavsu's own store stops a pull.
func (e *Engine) SyncLink(ctx context.Context, id domain.ID) (PullResult, error) {
	e.pullMu.Lock()
	defer e.pullMu.Unlock()
	var res PullResult
	if e.cal == nil {
		return res, errors.New("calsync: no calendar service attached")
	}
	link, err := e.d.Store.Link(ctx, id)
	if err != nil {
		return res, err
	}
	eligible, err := e.activeLinkOwner(ctx, link)
	if err != nil || !eligible {
		return res, err
	}
	lk, err := e.open(ctx, link)
	if err != nil {
		return res, e.failed(ctx, link, "", err)
	}
	win, err := e.window(ctx)
	if err != nil {
		return res, err
	}
	limit, err := e.number(ctx, SettingRetryLimit)
	if err != nil {
		return res, err
	}
	lk.run = &pullRun{limit: limit, link: link.ID}
	// Whoever made the changes this pull writes is looked up once it ends, however it ends.
	defer e.findEditors(lk)
	if link.LastSyncAt.IsZero() {
		if err := e.backfill(ctx, lk, win, &res); err != nil {
			return res, err
		}
	}
	ch, err := lk.provider.ListChanges(ctx, link.ExternalCalendarID, link.SyncToken, win)
	if errors.Is(err, ErrSyncTokenExpired) {
		ch, err = lk.provider.ListChanges(ctx, link.ExternalCalendarID, "", win)
	}
	if err != nil {
		return res, e.failed(ctx, link, "", err)
	}
	seen := map[string]bool{}
	for _, r := range ch.Events {
		seen[r.ID] = true
		if err := e.applyRemote(ctx, lk, r, win, &res); err != nil {
			return res, e.failed(ctx, link, domain.ID(r.TogavsuID), err)
		}
	}
	if ch.Full {
		if err := e.sweep(ctx, lk, seen, win, &res); err != nil {
			return res, e.failed(ctx, link, "", err)
		}
	}
	if err := e.refreshBusyCopies(ctx, lk, win, &res); err != nil {
		return res, e.failed(ctx, link, "", err)
	}
	if link, err = e.d.Store.Link(ctx, id); err != nil {
		return res, err
	}
	link.SyncToken, link.LastSyncAt, link.LastError = ch.NextToken, e.now(), lk.run.lastError
	if err := e.d.Store.PutLink(ctx, link); err != nil {
		return res, err
	}
	return res, e.auditNote(ctx, auditNote{link: link.ID, field: "pull", text: fmt.Sprintf("Read %s: %d added, %d changed, %d removed, %d put back",
		lk.label(), res.Added, res.Changed, res.Removed, res.PutBack)})
}

// refreshBusyCopies replaces stale Busy placeholders on still-eligible links.
func (e *Engine) refreshBusyCopies(ctx context.Context, lk linked, win Window, res *PullResult) error {
	detail, err := e.setting(ctx, SettingDetail)
	if err != nil || detail == DetailBusy {
		return err
	}
	paused, err := e.Paused(ctx)
	if err != nil || paused {
		return err
	}
	copies, err := e.d.Store.LinkCopies(ctx, lk.link.ID)
	if err != nil {
		return err
	}
	for _, c := range copies {
		if !c.Busy || c.State != StateSent || c.Pending != "" || c.ExternalID == "" || c.ETag == "" {
			continue
		}
		row, err := e.cal.StoredEvent(ctx, c.EventID)
		if isMissing(err) {
			continue
		}
		if err != nil {
			return err
		}
		if row.IsExternal() || !win.Contains(row.Start(), row.End()) {
			continue
		}
		targets, err := e.targets(ctx, row, nil)
		if err != nil {
			return err
		}
		for _, t := range targets {
			if t.link.ID != lk.link.ID || t.detail == DetailBusy {
				continue
			}
			// This is a refresh of an existing copy, never a new event or a
			// queued edit. The next pull re-evaluates it after any outside changes.
			pay, err := e.render(ctx, row, t.detail)
			if err != nil {
				return err
			}
			pay.IfMatch, pay.RestoreVisibility = c.ETag, true
			before := c
			remote, err := lk.provider.Patch(ctx, lk.link.ExternalCalendarID, c.ExternalID, pay)
			if errors.Is(err, ErrNotFound) || errors.Is(err, ErrPrecondition) {
				break
			}
			if err != nil {
				lk.run.lastError = plainError(e.failed(ctx, lk.link, c.EventID, err))
				// A refresh has no pending operation. SyncNow resets its retry budget
				// for the next pull, leaving it outside the pre-pull write queue.
				c.LastError = plainError(err)
				c.Attempts++
				if c.Attempts >= lk.run.limit {
					c.State = StateFailed
				}
				saved, err := e.d.Store.SaveRefresh(ctx, before, c)
				if err != nil {
					return err
				}
				if saved && c.State == StateFailed {
					if err := e.auditNote(ctx, gaveUp(c)); err != nil {
						return err
					}
				}
				break
			}
			c.ExternalID, c.ETag, c.ExternalUpdated, c.LastPushed, c.Busy = remote.ID, remote.ETag, remote.Updated, e.now(), false
			c.LastError, c.Attempts = "", noTries
			saved, err := e.d.Store.SaveRefresh(ctx, before, c)
			if err != nil {
				return err
			}
			if !saved {
				// The next pull must recognize our own write without consuming a
				// local edit that was queued while the provider call was in flight.
				if err := e.d.Store.AckQueuedRefresh(ctx, before, c); err != nil {
					return err
				}
				break
			}
			if err := e.auditNote(ctx, auditNote{link: lk.link.ID, field: "push", text: fmt.Sprintf("Refreshed calendar event %s", c.EventID)}); err != nil {
				return err
			}
			res.Sent++
			break
		}
	}
	return nil
}

// backfill sends Togavsu's events in the window to a calendar linked for the first time.
func (e *Engine) backfill(ctx context.Context, lk linked, win Window, res *PullResult) error {
	rows, err := e.cal.ListEvents(ctx, system(), calendar.EventFilter{From: win.From, To: win.To, Origin: calendar.OriginTogavsu})
	if err != nil {
		return err
	}
	for _, row := range rows {
		copies, err := e.d.Store.Copies(ctx, row.ID)
		if err != nil {
			return err
		}
		has := false
		for _, c := range copies {
			has = has || c.LinkID == lk.link.ID
		}
		if has {
			continue
		}
		targets, err := e.targets(ctx, row, copies)
		if err != nil {
			return err
		}
		for _, t := range targets {
			if t.link.ID != lk.link.ID {
				continue
			}
			w := &write{e: e, pull: lk.run}
			c, err := e.newCopy(row.ID, t.link.ID)
			if err != nil {
				return err
			}
			paused, err := e.Paused(ctx)
			if err != nil {
				return err
			}
			if paused {
				err = e.queue(ctx, w, c, OpCreate)
			} else {
				err = e.pushOne(ctx, w, c, t, calendar.Event{}, row)
			}
			if err != nil {
				return err
			}
			if err := w.Save(ctx); err != nil {
				return err
			}
			if paused || len(w.steps) > 0 {
				// A refused copy waits in the queue instead.
				res.Sent++
			}
		}
	}
	return nil
}

// local finds the Togavsu event an outside event stands for, and its copy on this link.
// An outside event with no copy here is matched by its private Togavsu id only when
// this link is one Togavsu sends that event to, or already holds a copy of it waiting
// for its first outside id. Anyone who can write the outside calendar can set that
// property, so an id this link has no claim to, or one whose copy here already stands
// for another outside event, is dropped from r: the event then counts as made outside
// on this calendar (PRD 6.5) and the Togavsu event it names is never read from it.
func (e *Engine) local(ctx context.Context, lk linked, r *Remote) (calendar.Event, Copy, bool, error) {
	c, err := e.d.Store.CopyByExternal(ctx, lk.link.ID, r.ID)
	switch {
	case err == nil:
		row, err := e.cal.StoredEvent(ctx, c.EventID)
		if isMissing(err) {
			return calendar.Event{}, c, false, nil
		}
		return row, c, err == nil, err
	case !errors.Is(err, repository.ErrNotFound):
		return calendar.Event{}, Copy{}, false, err
	case r.TogavsuID == "":
		return calendar.Event{}, Copy{}, false, nil
	}
	row, err := e.cal.StoredEvent(ctx, domain.ID(r.TogavsuID))
	if isMissing(err) {
		return calendar.Event{}, Copy{}, false, nil
	}
	if err != nil {
		return calendar.Event{}, Copy{}, false, err
	}
	copies, err := e.d.Store.Copies(ctx, row.ID)
	if err != nil {
		return calendar.Event{}, Copy{}, false, err
	}
	for _, c := range copies {
		if c.LinkID != lk.link.ID {
			continue
		}
		if c.ExternalID != "" {
			// This link's copy is another outside event; it is never repointed.
			r.TogavsuID = ""
			return calendar.Event{}, Copy{}, false, nil
		}
		c.ExternalID = r.ID
		return row, c, true, nil
	}
	targets, err := e.targets(ctx, row, copies)
	if err != nil {
		return calendar.Event{}, Copy{}, false, err
	}
	for _, t := range targets {
		if t.link.ID != lk.link.ID {
			continue
		}
		c, err := e.newCopy(row.ID, lk.link.ID)
		c.ExternalID, c.Busy = r.ID, t.detail == DetailBusy
		return row, c, err == nil, err
	}
	// Togavsu doesn't send this event here.
	r.TogavsuID = ""
	return calendar.Event{}, Copy{}, false, nil
}

// applyRemote brings one outside change into Togavsu.
func (e *Engine) applyRemote(ctx context.Context, lk linked, r Remote, win Window, res *PullResult) error {
	row, c, have, err := e.local(ctx, lk, &r)
	if err != nil {
		return err
	}
	if !have && c.ID.IsZero() && !r.Deleted && !win.Contains(r.Start, r.End) {
		// An outside event, or a recurring series' instance, comes in only inside the
		// window. A Togavsu event moved out of it still follows the move.
		res.Outside++
		return nil
	}
	switch {
	case have && c.Pending == OpDelete:
		return nil
	case have && r.Deleted:
		return e.outsideDeleted(ctx, lk, c, row, r, res)
	case have:
		return e.outsideChanged(ctx, lk, c, row, r, res)
	case !c.ID.IsZero():
		// The copy's event is gone from Togavsu; the copy goes too.
		return e.d.Store.DeleteCopy(ctx, c.ID)
	case r.Deleted || r.TogavsuID != "":
		return nil
	}
	return e.outsideAdded(ctx, lk, r, res)
}

// who names the person a provider gives for a change, or says why it names no one.
func who(r Remote) string {
	switch {
	case r.ChangedBy != "":
		return " by " + r.ChangedBy
	case r.ChangedByWhy != "":
		return " (no email is shown because " + r.ChangedByWhy + ")"
	}
	return ""
}

// noteEditor keeps a history line the pull wrote for r, when the provider names who
// made the change only after the pull (Remote.FindEditor).
func noteEditor(lk linked, row calendar.Event, prefix string, r Remote) {
	if !r.FindEditor || lk.run == nil {
		return
	}
	lk.run.editors = append(lk.run.editors, editorNote{event: row.ID, matter: row.MatterID, prefix: prefix,
		change: EditorChange{EventID: r.ID, Changed: r.Updated}})
}

// findEditors asks the provider in the background who made the changes a pull wrote
// without a name, and adds a line to each event's history with the email, or with the
// reason none is shown, such as "Changed in Google Calendar by riley@example.test"
// (PRD 6.5, CAL-05). The pull has already saved its changes and its token, so a slow
// or refused lookup holds nothing up, and the lookup adds no time limit of its own.
func (e *Engine) findEditors(lk linked) {
	if lk.run == nil || len(lk.run.editors) == 0 || e.cal == nil {
		return
	}
	finder, ok := lk.provider.(EditorFinder)
	if !ok {
		return
	}
	notes, calendarID := lk.run.editors, lk.link.ExternalCalendarID
	lk.run.editors = nil
	ctx := e.bg
	if ctx.Err() != nil {
		return
	}
	e.pulls.Add(pgTrue)
	started := e.spawn(func() {
		defer e.pulls.Done()
		changes := make([]EditorChange, len(notes))
		for i, n := range notes {
			changes[i] = n.change
		}
		found := finder.FindEditors(ctx, calendarID, changes)
		for i, n := range notes {
			if i >= len(found) || (found[i].Email == "" && found[i].Why == "") {
				continue
			}
			line := n.prefix + who(Remote{ChangedBy: found[i].Email, ChangedByWhy: found[i].Why})
			// The change and its first history line are saved already; a line that
			// can't be added loses only the name.
			_ = e.cal.SyncNote(ctx, system(), n.event, n.matter, line)
		}
	})
	if !started {
		// The core is stopping: the changes are saved, and only the names are lost.
		e.pulls.Done()
	}
}

// outsideAdded brings in an event that exists only outside (PRD 6.5 Events made
// outside): from a user's calendar, an external event owned by that user that others
// see as busy with no title; from the firm calendar, a firm event of kind other with no
// matter, visible to staff.
func (e *Engine) outsideAdded(ctx context.Context, lk linked, r Remote, res *PullResult) error {
	id, err := e.d.IDs()
	if err != nil {
		return err
	}
	now := e.now()
	owner := lk.link.OwnerUserID
	by := owner
	if by.IsZero() {
		by = domain.SystemUserID
	}
	title := strings.TrimSpace(r.Title)
	if title == "" {
		title = UntitledEvent
	}
	start, end := e.times(ctx, r)
	row := calendar.Event{CalendarEvent: domain.CalendarEvent{
		Meta: domain.Meta{ID: id, CreatedAt: now, UpdatedAt: now, CreatedBy: by}, Title: title, Kind: calendar.KindOther,
		StartsAt: domain.UnixMicroUTC(start), EndsAt: domain.UnixMicroUTC(end), AllDay: r.AllDay, Location: r.Location,
	}, Origin: calendar.OriginExternal}
	if !owner.IsZero() {
		row.ExternalOwner, row.BusyOnly, row.Attendees = owner, true, []domain.ID{owner}
	}
	c, err := e.newCopy(id, lk.link.ID)
	if err != nil {
		return err
	}
	c.ExternalID, c.ETag, c.ExternalUpdated, c.LastPushed, c.State, c.Source = r.ID, r.ETag, r.Updated, now, StateSent, true
	w := &write{e: e, saves: []Copy{c}}
	if err := e.cal.SyncApply(ctx, system(), calendar.Event{}, row, "Added in "+lk.label()+who(r), w); err != nil {
		return err
	}
	res.Added++
	return nil
}

// outsideChanged applies a new time, title or location made outside when its outside
// update time is newer than Togavsu's (PRD 6.5). Notes and matter links never change
// from outside. When both sides changed since the last sync, the later change wins and
// the history says so.
func (e *Engine) outsideChanged(ctx context.Context, lk linked, c Copy, row calendar.Event, r Remote, res *PullResult) error {
	if c.ETag != "" && r.ETag == c.ETag {
		res.Unneeded++
		return nil
	}
	now := e.now()
	// Togavsu changed it since it was last sent or read.
	localChanged := !c.Source && (c.State != StateSent || row.UpdatedAt.After(c.LastPushed))
	next := row
	start, end := e.times(ctx, r)
	next.StartsAt, next.EndsAt, next.AllDay = domain.UnixMicroUTC(start), domain.UnixMicroUTC(end), r.AllDay
	if !c.Busy {
		if t := strings.TrimSpace(r.Title); t != "" {
			next.Title = t
		}
		next.Location = r.Location
	}
	c.ETag, c.ExternalUpdated, c.LastPushed, c.State, c.Pending, c.LastError, c.Attempts = r.ETag, r.Updated, now, StateSent, "", "", noTries
	if sameFields(row, next) {
		res.Unneeded++
		return e.d.Store.PutCopy(ctx, c)
	}
	if localChanged && row.UpdatedAt.After(r.Updated) {
		// Togavsu's change is the later one: it stays and goes back out.
		w, err := e.reconcile(ctx, row, row, "", lk.run)
		if err != nil {
			return err
		}
		summary := "Changed in " + lk.label() + who(r) + "; the later change made in Togavsu stays"
		if err := e.cal.SyncApply(ctx, system(), row, row, summary, w); err != nil {
			return err
		}
		noteEditor(lk, row, "Changed in "+lk.label(), r)
		return nil
	}
	summary := "Changed in " + lk.label() + who(r)
	if localChanged {
		summary += "; it was later than the change made in Togavsu"
	}
	next.UpdatedAt = now
	w, err := e.reconcile(ctx, row, next, lk.link.ID, lk.run)
	if err != nil {
		return err
	}
	w.saves = append(w.saves, c)
	if err := e.cal.SyncApply(ctx, system(), row, next, summary, w); err != nil {
		return err
	}
	noteEditor(lk, row, "Changed in "+lk.label(), r)
	res.Changed++
	return nil
}

// sameFields reports whether the fields an outside change can touch are unchanged.
func sameFields(a, b calendar.Event) bool {
	return a.StartsAt == b.StartsAt && a.EndsAt == b.EndsAt && a.AllDay == b.AllDay && a.Title == b.Title && a.Location == b.Location
}

// outsideDeleted handles an event deleted outside (PRD 6.5). A kind in
// calendar.sync_protected_kinds is written back out and its owner and responsible
// attorney get an in-app notice; any other kind is deleted in Togavsu and kept so it
// can be restored from its history.
func (e *Engine) outsideDeleted(ctx context.Context, lk linked, c Copy, row calendar.Event, r Remote, res *PullResult) error {
	label := lk.label()
	if row.IsExternal() {
		w := &write{e: e, drops: []domain.ID{c.ID}}
		if err := e.cal.SyncRemove(ctx, system(), row, "Deleted in "+label+who(r), w); err != nil {
			return err
		}
		noteEditor(lk, row, "Deleted in "+label, r)
		res.Removed++
		return nil
	}
	protected, err := e.protected(ctx, row.Kind)
	if err != nil {
		return err
	}
	if !protected {
		summary := "Deleted in " + label + who(r)
		w, err := e.reconcile(ctx, row, calendar.Event{}, lk.link.ID, lk.run)
		if err != nil {
			return err
		}
		w.drops = append(w.drops, c.ID)
		w.deleted = &Deleted{Event: row, Summary: summary, DeletedAt: e.now()}
		if err := e.cal.SyncRemove(ctx, system(), row, summary, w); err != nil {
			return err
		}
		noteEditor(lk, row, "Deleted in "+label, r)
		res.Removed++
		return nil
	}
	// Put it back only if this is still one of the event's targets.
	var destination target
	copies, err := e.d.Store.Copies(ctx, row.ID)
	if err != nil {
		return err
	}
	targets, err := e.targets(ctx, row, copies)
	if err != nil {
		return err
	}
	for _, t := range targets {
		if t.link.ID == lk.link.ID {
			destination = t
			break
		}
	}
	if destination.link.ID.IsZero() {
		return e.d.Store.DeleteCopy(ctx, c.ID)
	}
	w := &write{e: e, pull: lk.run}
	c.ExternalID, c.ETag = "", ""
	paused, err := e.Paused(ctx)
	if err != nil {
		return err
	}
	if paused {
		err = e.queue(ctx, w, c, OpCreate)
	} else {
		err = e.pushOne(ctx, w, c, destination, calendar.Event{}, row)
	}
	if err != nil {
		return err
	}
	kind := strings.ToLower(calendar.KindLabel(row.Kind))
	notice := fmt.Sprintf("A %s was deleted in %s and Togavsu put it back.", kind, label)
	summary := "Deleted in " + label + who(r) + "; Togavsu put it back"
	refused := !paused && len(w.steps) == 0
	if refused {
		// The calendar refused the put-back: the copy waits in the queue to be sent
		// again, and the event stays in Togavsu.
		notice = fmt.Sprintf("A %s was deleted in %s. Togavsu kept it but couldn't put it back on that calendar yet.", kind, label)
		summary = "Deleted in " + label + who(r) + "; Togavsu couldn't put it back yet"
	}
	if err := e.cal.SyncApply(ctx, system(), row, row, summary, w); err != nil {
		return err
	}
	noteEditor(lk, row, "Deleted in "+label, r)
	if err := e.notifyPutBack(ctx, row, notice); err != nil {
		return err
	}
	if !refused {
		res.PutBack++
	}
	return nil
}

// notifyPutBack tells the event's owner and the matter's responsible attorney.
func (e *Engine) notifyPutBack(ctx context.Context, row calendar.Event, body string) error {
	people := []domain.ID{row.CreatedBy}
	if !row.MatterID.IsZero() {
		m, err := e.d.Matter(ctx, row.MatterID)
		if err != nil {
			return err
		}
		people = append(people, m.ResponsibleAttorney)
	}
	sent := map[domain.ID]bool{}
	for _, id := range people {
		if id.IsZero() || id == domain.SystemUserID || sent[id] {
			continue
		}
		sent[id] = true
		if err := e.cal.Notify(ctx, id, row.Title+" was put back", body, "/calendar/events/"+string(row.ID), row.MatterID, row.ID); err != nil {
			return err
		}
	}
	return nil
}

// sweep treats a copy missing from a full list as deleted outside, for events inside
// the window the list covered.
func (e *Engine) sweep(ctx context.Context, lk linked, seen map[string]bool, win Window, res *PullResult) error {
	copies, err := e.d.Store.LinkCopies(ctx, lk.link.ID)
	if err != nil {
		return err
	}
	for _, c := range copies {
		if c.ExternalID == "" || seen[c.ExternalID] || c.Pending != "" {
			continue
		}
		row, err := e.cal.StoredEvent(ctx, c.EventID)
		if isMissing(err) {
			if err := e.d.Store.DeleteCopy(ctx, c.ID); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if !win.Contains(row.Start(), row.End()) {
			continue
		}
		if err := e.outsideDeleted(ctx, lk, c, row, Remote{ID: c.ExternalID, Deleted: true}, res); err != nil {
			return err
		}
	}
	return nil
}

// --- schedule and push notices ---

// Tick is one scheduled run: send what waited while writes were paused, keep push
// registrations current, then pull every linked calendar. A failing calendar is
// recorded on its link and the others still run.
func (e *Engine) Tick(ctx context.Context) error {
	var errs []error
	if err := e.Flush(ctx); err != nil {
		errs = append(errs, err)
	}
	if err := e.watches(ctx); err != nil {
		errs = append(errs, err)
	}
	links, err := e.d.Store.Links(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, l := range links {
		if _, err := e.SyncLink(ctx, l.ID); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Run ticks every calendar.sync_poll_minutes until ctx ends. A changed setting takes
// effect on the next wait; if the setting can't be read, the last good wait is kept.
func (e *Engine) Run(ctx context.Context, logf func(string, ...any)) {
	var every time.Duration
	for {
		next, err := e.PollEvery(ctx)
		switch {
		case err == nil && next > time.Duration(pgFalse):
			every = next
		case every <= time.Duration(pgFalse):
			if logf != nil {
				logf("calendar sync: stopped, calendar.sync_poll_minutes can't be read: %v", err)
			}
			return
		default:
			if logf != nil {
				logf("calendar sync: reading calendar.sync_poll_minutes: %v", err)
			}
		}
		t := time.NewTimer(every)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		if err := e.Tick(ctx); err != nil && logf != nil {
			logf("calendar sync: %s", plainError(err))
		}
	}
}

// PushPath is where providers send push notices for one link.
func PushPath(link domain.ID) string { return "/calendar-sync/push/" + string(link) }

// watches registers push notices when calendar.sync_push is on and the firm's public
// address is set, renews them before they run out, and stops them otherwise.
func (e *Engine) watches(ctx context.Context) error {
	on, err := e.flag(ctx, SettingPush)
	if err != nil {
		return err
	}
	on = on && e.d.PublicURL != ""
	every, err := e.PollEvery(ctx)
	if err != nil {
		return err
	}
	links, err := e.d.Store.Links(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, l := range links {
		lk, err := e.open(ctx, l)
		if err != nil {
			errs = append(errs, e.failed(ctx, l, "", err))
			continue
		}
		if !on {
			if l.WatchID != "" {
				if err := lk.provider.StopWatch(ctx, l.ExternalCalendarID, Watch{ID: l.WatchID, ResourceID: l.WatchResource, Expires: l.WatchExpires}); err != nil && !errors.Is(err, ErrNotFound) {
					errs = append(errs, e.failed(ctx, l, "", err))
					continue
				}
				l.WatchID, l.WatchResource, l.WatchExpires, l.WatchTokenHash = "", "", time.Time{}, ""
				errs = append(errs, e.d.Store.PutLink(ctx, l))
			}
			continue
		}
		if l.WatchID != "" && l.WatchExpires.After(e.now().Add(every)) {
			continue
		}
		token, err := newToken()
		if err != nil {
			return err
		}
		w, err := lk.provider.Watch(ctx, l.ExternalCalendarID, strings.TrimRight(e.d.PublicURL, "/")+PushPath(l.ID), token)
		if err != nil {
			errs = append(errs, e.failed(ctx, l, "", err))
			continue
		}
		if l.WatchID != "" {
			_ = lk.provider.StopWatch(ctx, l.ExternalCalendarID, Watch{ID: l.WatchID, ResourceID: l.WatchResource, Expires: l.WatchExpires})
		}
		l.WatchID, l.WatchResource, l.WatchExpires, l.WatchTokenHash = w.ID, w.ResourceID, w.Expires, hashToken(token)
		errs = append(errs, e.d.Store.PutLink(ctx, l))
	}
	return errors.Join(errs...)
}

// Pushed handles one push notice for a link: a token that matches the stored hash
// starts a pull of that calendar in the background and returns, so the provider gets
// its answer at once: the pull sends the waiting changes, in order, and then reads the
// calendar. A wrong token is refused and changes nothing. Nothing from the notice is
// kept; the pull reads the changes from the provider.
func (e *Engine) Pushed(ctx context.Context, link domain.ID, token string) error {
	l, err := e.d.Store.Link(ctx, link)
	if err != nil || l.WatchTokenHash == "" || token == "" ||
		subtle.ConstantTimeCompare([]byte(hashToken(token)), []byte(l.WatchTokenHash)) != pgTrue {
		return domain.NotFound("push channel")
	}
	e.startPull(link)
	return nil
}

// startPull pulls link in the background, unless a pull of it already waits to start
// or the core is stopping.
// The waiting changes go out first, the way the scheduled run and Sync now do. Flush
// records a refused send on its copy, and SyncLink records a failed pull on the link
// and in the audit log.
func (e *Engine) startPull(link domain.ID) {
	ctx := e.bg
	if ctx.Err() != nil {
		return
	}
	e.pendMu.Lock()
	if e.pending[link] {
		e.pendMu.Unlock()
		return
	}
	e.pending[link] = true
	e.pendMu.Unlock()
	e.pulls.Add(pgTrue)
	started := e.spawn(func() {
		defer e.pulls.Done()
		e.unpend(link)
		_ = e.Flush(ctx)
		_, _ = e.SyncLink(ctx, link)
	})
	if !started {
		// The core is stopping: drop the notice, and the next poll reads the changes.
		e.unpend(link)
		e.pulls.Done()
	}
}

func (e *Engine) unpend(link domain.ID) {
	e.pendMu.Lock()
	delete(e.pending, link)
	e.pendMu.Unlock()
}

// ReadPush asks the link's provider to read a push notice's token and handshake text.
func (e *Engine) ReadPush(ctx context.Context, link domain.ID) (PushReader, error) {
	l, err := e.d.Store.Link(ctx, link)
	if err != nil {
		return nil, domain.NotFound("push channel")
	}
	lk, err := e.open(ctx, l)
	if err != nil {
		return nil, err
	}
	pr, ok := lk.provider.(PushReader)
	if !ok {
		return nil, domain.NotFound("push channel")
	}
	return pr, nil
}

func newToken() (string, error) {
	b := make([]byte, sha256.Size)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
