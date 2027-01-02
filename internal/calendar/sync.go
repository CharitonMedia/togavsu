package calendar

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Event origins (batch 3 PRD 6.6). An external event came in from a connected outside
// calendar and was never linked to a matter.
const (
	OriginTogavsu  = "togavsu"
	OriginExternal = "external"
)

// BusyTitle is what anyone but its owner sees for an event that came from a user's own
// outside calendar, and what a busy_only sync detail sends to outside calendars.
const BusyTitle = "Busy"

// Sync sends calendar writes to connected outside calendars (batch 3 PRD 6.2). The
// calsync package implements it. A nil Sync keeps every write inside Togavsu.
//
// The order is Unified's: a create writes outside first and the returned SyncWrite's
// Undo deletes those copies when the database save fails; an update changes the row
// inside its transaction, then writes outside last, so an outside failure rolls the
// transaction back; a delete deletes outside first, then the row.
type Sync interface {
	// PushCreate writes row's outside copies before the row is saved.
	PushCreate(ctx context.Context, row Event) (SyncWrite, error)
	// PushUpdate writes next's outside copies. It runs last inside the update's
	// transaction, so an error rolls the update back.
	PushUpdate(ctx context.Context, prev, next Event) (SyncWrite, error)
	// PushDelete deletes row's outside copies before the row is deleted. Not found and
	// gone count as deleted.
	PushDelete(ctx context.Context, row Event) (SyncWrite, error)
}

type keepHere struct{}

// KeepHere marks writes whose new events aren't sent to outside calendars: records moved
// in from an old program, which those calendars most likely have already.
func KeepHere(ctx context.Context) context.Context { return context.WithValue(ctx, keepHere{}, true) }

// SyncWrite is one pushed change. Save records the outside copies inside the calendar
// write's transaction; Undo puts the outside calendars back when that write fails.
type SyncWrite interface {
	Save(ctx context.Context) error
	Undo(ctx context.Context) error
}

// syncErr wraps an outside calendar's refusal so the person sees the provider's message.
func syncErr(err error) error {
	var api *domain.APIError
	if errors.As(err, &api) {
		return err
	}
	return domain.Conflict(fmt.Sprintf("the outside calendar refused the change, so nothing was saved: %v. Try again, or ask an admin to check Connected calendars", err))
}

// busyOnlyFor reports whether p sees row as busy with no title: an event from a user's
// own outside calendar, read by anyone but that user (PRD 6.5).
func busyOnlyFor(p domain.Principal, row Event) bool {
	return row.BusyOnly && p.Source != domain.SourceSystem && p.UserID != row.ExternalOwner
}

// redact strips a busy-only event to its time for a viewer other than its owner.
func redact(row Event) Event {
	row.Title, row.Location, row.Notes, row.Video, row.TravelMinutes = BusyTitle, "", "", nil, none
	return row
}

// summaryOf is the activity line for a write to row. The activity feed reaches every
// staff user, so an event from a user's own outside calendar is only Busy there.
func summaryOf(row Event) string {
	if row.BusyOnly {
		return BusyTitle
	}
	return row.Title
}

// viewFor is row as p may see it.
func viewFor(p domain.Principal, row Event) Event {
	if busyOnlyFor(p, row) {
		return redact(row)
	}
	return row
}

// ownsExternal refuses a change to a busy-only external event by anyone but its owner.
func ownsExternal(p domain.Principal, row Event) error {
	if busyOnlyFor(p, row) {
		return domain.Forbidden("this event is on another user's own calendar; only they can change it")
	}
	return nil
}

// StoredEvent reads one event as stored, with no access check. calsync uses it for
// events it already holds a copy of; nothing it reads reaches a person unchecked.
func (s *Service) StoredEvent(ctx context.Context, id domain.ID) (Event, error) {
	row, err := s.d.Store.Event(ctx, id)
	return row, missing(err, "calendar event")
}

// SyncApply saves row as a change that came in from an outside calendar: it writes the
// row with its audit and history rows, and runs w.Save in the same transaction. prev
// is the stored row, or a zero Event for a new external event. summary is the history
// line, such as "Changed in Google Calendar by riley@example.test".
func (s *Service) SyncApply(ctx context.Context, p domain.Principal, prev, row Event, summary string, w SyncWrite) error {
	action := "calendar_event.updated"
	if prev.ID.IsZero() {
		action = "calendar_event.created"
	}
	return s.commit(ctx, p,
		func(ctx context.Context) error {
			if err := s.d.Store.PutEvent(ctx, row); err != nil {
				return err
			}
			if w != nil {
				return w.Save(ctx)
			}
			return nil
		},
		func(ctx context.Context) error {
			if prev.ID.IsZero() {
				return s.d.Store.DeleteEvent(ctx, row.ID)
			}
			return s.d.Store.PutEvent(ctx, prev)
		},
		"calendar_event", row.ID, row.MatterID, action, summary, eventChanges(prev, row))
}

// SyncNote adds a line to an event's history without changing the event, for what a
// sync learns after it saved a change, such as who made a change in Google Calendar
// (PRD 6.5, CAL-05). The event may have been deleted since; its history stays.
func (s *Service) SyncNote(ctx context.Context, p domain.Principal, id, matter domain.ID, summary string) error {
	action := "calendar_event.change_named"
	none := func(context.Context) error { return nil }
	return s.commit(ctx, p, none, none, "calendar_event", id, matter, action, summary, nil)
}

// SyncRemove deletes an event because it was deleted in an outside calendar. The audit
// rows keep every value, so RestoreEvent can bring it back from the event's history.
func (s *Service) SyncRemove(ctx context.Context, p domain.Principal, prev Event, summary string, w SyncWrite) error {
	changes := eventChanges(prev, Event{CalendarEvent: domain.CalendarEvent{Meta: domain.Meta{ID: prev.ID}}})
	changes = append(changes, change{"deleted", "false", "true"})
	return s.commit(ctx, p,
		func(ctx context.Context) error {
			if err := missing(s.d.Store.DeleteEvent(ctx, prev.ID), "calendar event"); err != nil {
				return err
			}
			if w != nil {
				return w.Save(ctx)
			}
			return nil
		},
		func(ctx context.Context) error { return s.d.Store.PutEvent(ctx, prev) },
		"calendar_event", prev.ID, prev.MatterID, "calendar_event.deleted", summary, changes)
}

// RestoreEvent puts back an event deleted from an outside calendar, as it was, under
// its own id. The caller must be able to write on its matter; calsync pushes it out
// again through PushCreate.
func (s *Service) RestoreEvent(ctx context.Context, p domain.Principal, row Event) (Event, error) {
	if err := s.gate(ctx, p, domain.ActionWrite, row.MatterID); err != nil {
		return Event{}, err
	}
	if err := ownsExternal(p, row); err != nil {
		return Event{}, err
	}
	if _, err := s.d.Store.Event(ctx, row.ID); err == nil {
		return Event{}, domain.Conflict("this event is already on the calendar")
	}
	row.UpdatedAt = s.now()
	var w SyncWrite
	if s.d.Sync != nil {
		var err error
		if w, err = s.d.Sync.PushCreate(ctx, row); err != nil {
			return Event{}, syncErr(err)
		}
	}
	err := s.commit(ctx, p,
		func(ctx context.Context) error {
			if err := s.d.Store.PutEvent(ctx, row); err != nil {
				return err
			}
			if w != nil {
				return w.Save(ctx)
			}
			return nil
		},
		func(ctx context.Context) error { return s.d.Store.DeleteEvent(ctx, row.ID) },
		"calendar_event", row.ID, row.MatterID, "calendar_event.restored", summaryOf(row),
		append(eventChanges(Event{}, row), change{"deleted", "true", "false"}))
	if err != nil {
		if w != nil {
			if uerr := w.Undo(context.WithoutCancel(ctx)); uerr != nil {
				return Event{}, errors.Join(err, uerr)
			}
		}
		return Event{}, err
	}
	addUndo(ctx, w)
	return row, nil
}

// LinkExternal turns an external event into an ordinary Togavsu event on matter with
// kind (PRD 6.5 Linking). The owner of an event from their own calendar, or staff for
// an event from the firm calendar, may link it; the matter must be one the caller can
// write. It is then sent back out with its Togavsu id through PushUpdate.
func (s *Service) LinkExternal(ctx context.Context, p domain.Principal, id, matter domain.ID, kind string) (Event, error) {
	if err := s.gate(ctx, p, domain.ActionWrite, ""); err != nil {
		return Event{}, err
	}
	if matter.IsZero() {
		return Event{}, domain.Invalid("matter_id", "pick a matter")
	}
	if !validKind(kind) {
		return Event{}, domain.Invalid("kind", "kind must be court_date, client_meeting, deadline, block, or other")
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	var next Event
	err := s.d.Store.WithEventLock(ctx, id, func(ctx context.Context) error {
		prev, err := s.d.Store.Event(ctx, id)
		if err != nil {
			return missing(err, "calendar event")
		}
		if prev.Origin != OriginExternal {
			return domain.Invalid("calendar_event_id", "only an event that came in from an outside calendar can be linked")
		}
		if err := ownsExternal(p, prev); err != nil {
			return err
		}
		if err := s.checkMatter(ctx, p, matter); err != nil {
			return err
		}
		next = prev
		next.Origin, next.BusyOnly, next.MatterID, next.Kind, next.UpdatedAt = OriginTogavsu, false, matter, kind, s.now()
		step := s.pushStep(prev, next)
		return step.done(ctx, s.commitLocked(ctx, p, step.write,
			func(ctx context.Context) error { return s.d.Store.PutEvent(ctx, prev) },
			"calendar_event", next.ID, next.MatterID, "calendar_event.linked", next.Title,
			append(eventChanges(prev, next), change{"origin", prev.Origin, next.Origin})))
	})
	if err != nil {
		return Event{}, err
	}
	return next, nil
}

// updatePush is an update's write step: the row, then the outside copies last, inside
// the same transaction (Unified's update order). done puts the outside copies back
// when the transaction fails after they were written.
type updatePush struct {
	s          *Service
	prev, next Event
	w          SyncWrite
}

func (s *Service) pushStep(prev, next Event) *updatePush {
	return &updatePush{s: s, prev: prev, next: next}
}

func (u *updatePush) write(ctx context.Context) error {
	if err := u.s.d.Store.PutEvent(ctx, u.next); err != nil {
		return err
	}
	if u.s.d.Sync == nil {
		return nil
	}
	w, err := u.s.d.Sync.PushUpdate(ctx, u.prev, u.next)
	if err != nil {
		// Postgres rolls the row back with the transaction; a store that doesn't join
		// it (Memory) gets the stored row back here.
		if _, joined := u.s.d.Store.(txStore); !joined {
			if perr := u.s.d.Store.PutEvent(context.WithoutCancel(ctx), u.prev); perr != nil {
				return errors.Join(syncErr(err), perr)
			}
		}
		return syncErr(err)
	}
	u.w = w
	return w.Save(ctx)
}

// done returns err, first undoing the outside writes when err ends the transaction.
func (u *updatePush) done(ctx context.Context, err error) error {
	if err == nil {
		addUndo(ctx, u.w)
		return nil
	}
	if u.w == nil {
		return err
	}
	if uerr := u.w.Undo(context.WithoutCancel(ctx)); uerr != nil {
		return errors.Join(err, uerr)
	}
	return err
}

// undoKey carries the outside-calendar undos of writes made inside an outer
// transaction (a bulk save or an Idempotency-Key request). When that transaction fails
// after an inner write succeeded, the outer caller runs them, so no outside copy
// outlives a rolled-back save.
type undoKey struct{}

type undoList struct {
	mu  sync.Mutex
	fns []func(context.Context) error
}

// collectUndo returns ctx carrying a fresh undo list, unless ctx already carries one.
func collectUndo(ctx context.Context) (context.Context, *undoList) {
	if l, ok := ctx.Value(undoKey{}).(*undoList); ok {
		return ctx, l
	}
	l := &undoList{}
	return context.WithValue(ctx, undoKey{}, l), l
}

// CollectUndo returns ctx carrying an undo list for an outer transaction that wraps
// calendar writes, and finish, which the caller runs with the transaction's error: on
// an error it puts back the outside writes those calendar writes made.
func CollectUndo(ctx context.Context) (context.Context, func(error) error) {
	ctx, l := collectUndo(ctx)
	return ctx, func(err error) error { return l.finish(ctx, err) }
}

// addUndo records fn on ctx's undo list, if it carries one.
func addUndo(ctx context.Context, w SyncWrite) {
	l, ok := ctx.Value(undoKey{}).(*undoList)
	if !ok || w == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fns = append(l.fns, w.Undo)
}

// finish runs the undos, newest first, when err ended the outer transaction.
func (l *undoList) finish(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	l.mu.Lock()
	fns := l.fns
	l.fns = nil
	l.mu.Unlock()
	for i := len(fns) - 1; i >= 0; i-- {
		if uerr := fns[i](context.WithoutCancel(ctx)); uerr != nil {
			err = errors.Join(err, uerr)
		}
	}
	return err
}

// NoticeSync is an in-app notice from calendar sync, such as a court date put back
// after it was deleted in an outside calendar.
const NoticeSync = "calendar_sync"

// Notify puts one in-app calendar notice in user's reminders panel.
func (s *Service) Notify(ctx context.Context, user domain.ID, title, body, path string, matter, record domain.ID) error {
	id, err := s.d.IDs()
	if err != nil {
		return err
	}
	return s.d.Store.PutNotice(ctx, Notice{ID: id, UserID: user, Kind: NoticeSync, Title: title, Body: body, Path: path,
		MatterID: matter, RecordID: record, At: s.now()})
}

// KindLabel is an event kind in plain words, such as "Court date".
func KindLabel(kind string) string { return kindLabel(kind) }
