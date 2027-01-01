package calsync

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// Setting keys (batch 3 PRD 6.2 to 6.5), in the Calendar tab's Connected calendars group.
const (
	SettingPaused         = "calendar.sync_writes_paused"
	SettingPollMinutes    = "calendar.sync_poll_minutes"
	SettingFreshSeconds   = "calendar.sync_fresh_seconds"
	SettingPush           = "calendar.sync_push"
	SettingUsersChoose    = "calendar.sync_users_choose"
	SettingDetail         = "calendar.sync_detail"
	SettingProtectedKinds = "calendar.sync_protected_kinds"
	SettingWindowAhead    = "calendar.sync_window_days"
	SettingWindowBack     = "calendar.sync_window_back_days"
	SettingRetryLimit     = "calendar.sync_retry_limit"
	SecretGoogle          = "calendar.google_service_account_key"
	SecretMicrosoft       = "calendar.microsoft_client_secret"
)

// Detail levels of calendar.sync_detail.
const (
	DetailBusy  = "busy_only"
	DetailTitle = "title_and_matter"
	DetailFull  = "full"
)

// MatterFacts is what the engine reads about a matter: its number for the outside copy
// and its responsible attorney for the protected-kind notice.
type MatterFacts struct {
	Number              string
	ResponsibleAttorney domain.ID
}

// Deps wires the engine.
type Deps struct {
	Store    Store
	Settings *settings.Registry
	Audit    *audit.Service
	// Policy carries the practice matter reader; restoring a deleted event applies it.
	Policy domain.Policy
	Users  calendar.Users
	// Matter reads a matter's number and responsible attorney, as the system.
	Matter func(ctx context.Context, id domain.ID) (MatterFacts, error)
	// Providers signs in to each provider by name (ProviderGoogle, ProviderMicrosoft).
	Providers map[string]Connector
	// PublicURL is the firm's public address, such as https://firm.example. Push
	// notices need it; empty leaves calendar.sync_push without effect.
	PublicURL string
	Now       func() time.Time
	IDs       func() (domain.ID, error)
}

// Engine is the two-way calendar sync. It implements calendar.Sync for pushes and pulls
// each linked calendar on the poll schedule.
type Engine struct {
	d   Deps
	cal *calendar.Service
	// flushMu keeps one replay of not-sent copies at a time, in order.
	flushMu sync.Mutex
	// pullMu keeps one pull of a linked calendar at a time.
	pullMu sync.Mutex
	// readMu keeps one read-before-offering at a time, and refused is when a read of a
	// link last failed (Current).
	readMu  sync.Mutex
	refused map[domain.ID]time.Time
	// conns caches each account's signed-in provider; Forget drops one.
	connMu sync.Mutex
	conns  map[domain.ID]Provider
	// A push notice starts a pull in the background: pending holds the links whose
	// pull waits to start, so a burst of notices runs one pull, and pulls counts them.
	pendMu  sync.Mutex
	pending map[domain.ID]bool
	pulls   sync.WaitGroup
	// bg and spawn are where that background work runs (UseBackground).
	bg    context.Context
	spawn func(func()) bool
}

var _ calendar.Sync = (*Engine)(nil)

// New checks the dependencies. Attach the calendar service with UseCalendar before the
// first pull.
func New(d Deps) (*Engine, error) {
	switch {
	case d.Store == nil:
		return nil, errors.New("calsync: store is required")
	case d.Settings == nil:
		return nil, errors.New("calsync: settings registry is required")
	case d.Audit == nil:
		return nil, errors.New("calsync: audit service is required")
	case d.Policy.Matters == nil:
		return nil, errors.New("calsync: policy matter reader is required")
	case d.Users == nil:
		return nil, errors.New("calsync: user reader is required")
	case d.Matter == nil:
		return nil, errors.New("calsync: matter reader is required")
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.IDs == nil {
		d.IDs = domain.NewID
	}
	if d.Providers == nil {
		d.Providers = map[string]Connector{}
	}
	return &Engine{d: d, conns: map[domain.ID]Provider{}, refused: map[domain.ID]time.Time{}, pending: map[domain.ID]bool{}, bg: context.Background(),
		spawn: func(f func()) bool { go f(); return true }}, nil
}

// UseBackground runs the pulls push notices start, and the lookups of who made an
// outside change, on the core's background group under ctx. A stopping core cancels
// ctx, which ends a call to a provider that is still waiting, and then waits for the
// group. spawn returns false once the group no longer takes work; the notice or lookup
// is then dropped, and the next poll or full read picks up the changes.
func (e *Engine) UseBackground(ctx context.Context, spawn func(func()) bool) {
	if ctx != nil {
		e.bg = ctx
	}
	if spawn != nil {
		e.spawn = spawn
	}
}

// WaitPulls waits for the pulls push notices started and the lookups of who made
// outside changes that pulls started.
func (e *Engine) WaitPulls() { e.pulls.Wait() }

// UseCalendar attaches the calendar service the engine writes pulled changes through.
// The calendar service takes the engine as its Sync, so each needs the other.
func (e *Engine) UseCalendar(cal *calendar.Service) { e.cal = cal }

// Calendar is the attached calendar service.
func (e *Engine) Calendar() *calendar.Service { return e.cal }

func (e *Engine) now() time.Time { return e.d.Now().UTC() }

// system is the actor for sync work no person started.
func system() domain.Principal {
	return domain.Principal{UserID: domain.SystemUserID, Source: domain.SourceSystem}
}

// --- settings ---

func (e *Engine) setting(ctx context.Context, key string) (string, error) {
	return e.d.Settings.Get(ctx, key)
}

func (e *Engine) flag(ctx context.Context, key string) (bool, error) {
	v, err := e.setting(ctx, key)
	if err != nil {
		return false, err
	}
	return strconv.ParseBool(strings.TrimSpace(v))
}

func (e *Engine) number(ctx context.Context, key string) (int, error) {
	v, err := e.setting(ctx, key)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(v))
}

// Paused reports calendar.sync_writes_paused.
func (e *Engine) Paused(ctx context.Context) (bool, error) { return e.flag(ctx, SettingPaused) }

// PollEvery is calendar.sync_poll_minutes as a duration.
func (e *Engine) PollEvery(ctx context.Context) (time.Duration, error) {
	n, err := e.number(ctx, SettingPollMinutes)
	if err != nil {
		return 0, err
	}
	return time.ParseDuration(strconv.Itoa(n) + "m")
}

// window is the span pulled events and recurring instances must fall in.
func (e *Engine) window(ctx context.Context) (Window, error) {
	ahead, err := e.number(ctx, SettingWindowAhead)
	if err != nil {
		return Window{}, err
	}
	back, err := e.number(ctx, SettingWindowBack)
	if err != nil {
		return Window{}, err
	}
	now := e.now()
	var zero int
	return Window{From: now.AddDate(zero, zero, -back), To: now.AddDate(zero, zero, ahead)}, nil
}

func (e *Engine) protected(ctx context.Context, kind string) (bool, error) {
	v, err := e.setting(ctx, SettingProtectedKinds)
	if err != nil {
		return false, err
	}
	for _, k := range strings.Split(v, ",") {
		if strings.TrimSpace(k) == kind {
			return true, nil
		}
	}
	return false, nil
}

// --- providers ---

// provider signs in to the account's provider with its sealed secret.
func (e *Engine) provider(ctx context.Context, a Account) (Provider, error) {
	e.connMu.Lock()
	p, ok := e.conns[a.ID]
	e.connMu.Unlock()
	if ok {
		return p, nil
	}
	connect, ok := e.d.Providers[a.Provider]
	if !ok {
		return nil, fmt.Errorf("%s isn't available in this install", ProviderLabel(a.Provider))
	}
	secret, err := e.d.Settings.Get(ctx, a.SecretRef)
	if err != nil {
		return nil, err
	}
	if secret == "" {
		return nil, fmt.Errorf("the %s credential isn't set", ProviderLabel(a.Provider))
	}
	p, err = connect(ctx, a, secret)
	if err != nil {
		return nil, err
	}
	e.connMu.Lock()
	e.conns[a.ID] = p
	e.connMu.Unlock()
	return p, nil
}

// Forget drops the cached sign-in of an account whose credential or details changed.
func (e *Engine) Forget(id domain.ID) {
	e.connMu.Lock()
	defer e.connMu.Unlock()
	delete(e.conns, id)
}

// linked is one linked calendar with its account and signed-in provider.
type linked struct {
	link     Link
	account  Account
	provider Provider
	// run is set on the calendar a pull is reading: outside writes the pull makes
	// record a refusal on the one copy and go on (see write.refused).
	run *pullRun
}

// pullRun is what one pull keeps about outside writes refused along the way.
type pullRun struct {
	// limit is calendar.sync_retry_limit.
	limit int
	// link is the calendar being pulled, and lastError the last refusal of a write to
	// it, which stays on the link after the pull.
	link      domain.ID
	lastError string
	// editors are the changes the pull wrote whose maker the provider's EditorFinder
	// names afterwards (Remote.FindEditor).
	editors []editorNote
}

// editorNote is one history line a pull wrote for an outside change whose maker is
// looked up after the pull: the event, its matter, the line's start ("Changed in Google
// Calendar") and the change to look up.
type editorNote struct {
	event, matter domain.ID
	prefix        string
	change        EditorChange
}

func (l linked) label() string { return ProviderLabel(l.account.Provider) }

func (e *Engine) open(ctx context.Context, link Link) (linked, error) {
	a, err := e.d.Store.Account(ctx, link.AccountID)
	if err != nil {
		return linked{}, err
	}
	p, err := e.provider(ctx, a)
	if err != nil {
		return linked{}, err
	}
	return linked{link: link, account: a, provider: p}, nil
}

// --- what goes where (PRD 6.4) ---

// target is one linked calendar an event goes to, and how much of it goes.
type target struct {
	link   Link
	detail string
}

// targets lists where row goes: the firm calendar gets every Togavsu event; a user's
// calendar gets the events they attend or own. An external event goes back only to the
// calendar it came from. Every Togavsu event goes out at calendar.sync_detail.
func (e *Engine) targets(ctx context.Context, row calendar.Event, copies []Copy) ([]target, error) {
	if row.ID.IsZero() {
		return nil, nil
	}
	links, err := e.d.Store.Links(ctx)
	if err != nil {
		return nil, err
	}
	if row.IsExternal() {
		var out []target
		for _, c := range copies {
			if !c.Source {
				continue
			}
			for _, l := range links {
				if l.ID != c.LinkID {
					continue
				}
				active, err := e.activeLinkOwner(ctx, l)
				if err != nil {
					return nil, err
				}
				if active {
					out = append(out, target{link: l, detail: DetailTitle})
				}
			}
		}
		return out, nil
	}
	detail, err := e.setting(ctx, SettingDetail)
	if err != nil {
		return nil, err
	}
	people := map[domain.ID]bool{}
	for _, id := range row.Attendees {
		people[id] = true
	}
	if !row.CreatedBy.IsZero() && row.CreatedBy != domain.SystemUserID {
		people[row.CreatedBy] = true
	}
	var out []target
	for _, l := range links {
		if !l.Firm() && !people[l.OwnerUserID] {
			continue
		}
		active, err := e.activeLinkOwner(ctx, l)
		if err != nil {
			return nil, err
		}
		if active {
			out = append(out, target{link: l, detail: detail})
		}
	}
	return out, nil
}

// activeLinkOwner keeps personal calendar delivery tied to an active account.
func (e *Engine) activeLinkOwner(ctx context.Context, link Link) (bool, error) {
	if link.Firm() {
		return true, nil
	}
	user, err := e.d.Users.Get(ctx, link.OwnerUserID)
	if errors.Is(err, repository.ErrNotFound) {
		return false, nil
	}
	if err != nil || !user.Active {
		return false, err
	}
	roles, err := domain.ParseRoles(user.Roles)
	return err == nil && staff(domain.Principal{UserID: user.ID, Roles: roles}) == nil, nil
}

// render cuts row to what one outside calendar may hold (calendar.sync_detail).
// title_and_matter sends the title, matter number, time, location and the video link
// (the location carries it), never notes or attendees; full adds the notes.
func (e *Engine) render(ctx context.Context, row calendar.Event, detail string) (Payload, error) {
	p := Payload{Start: row.Start(), End: row.End(), AllDay: row.AllDay, TogavsuID: string(row.ID), TimeZone: e.zone(ctx).String()}
	if detail == DetailBusy {
		p.Title, p.Busy = calendar.BusyTitle, true
		return p, nil
	}
	p.Title, p.Location = row.Title, row.Location
	var lines []string
	if !row.MatterID.IsZero() {
		m, err := e.d.Matter(ctx, row.MatterID)
		if err != nil {
			return Payload{}, err
		}
		lines = append(lines, "Matter "+m.Number)
	}
	if detail == DetailFull && row.Notes != "" {
		lines = append(lines, row.Notes)
	}
	p.Description = strings.Join(lines, "\n\n")
	return p, nil
}

// fromTogavsu starts what Togavsu adds under the notes of an event made outside.
const fromTogavsu = "From Togavsu:"

// keep puts back what held, the event in the calendar it began in, says of its own: its
// notes, with Togavsu's lines below them, and whether its time counts as busy.
func (p *Payload) keep(held Remote) {
	notes, _, _ := strings.Cut(held.Description, fromTogavsu)
	if p.Description == "" {
		p.Description = strings.TrimSpace(notes)
	} else {
		p.Description = strings.TrimSpace(strings.TrimSpace(notes) + "\n\n" + fromTogavsu + "\n" + p.Description)
	}
	p.Free = held.Free
}

// zone is the firm's time zone, which all-day dates are in.
func (e *Engine) zone(ctx context.Context) *time.Location {
	if e.cal == nil {
		return time.UTC
	}
	return e.cal.Zone(ctx)
}

// times is an outside event's start and end as Togavsu stores them: an all-day event's
// dates (sent as midnight UTC, end exclusive) become firm-local midnights.
func (e *Engine) times(ctx context.Context, r Remote) (time.Time, time.Time) {
	if !r.AllDay {
		return r.Start, r.End
	}
	loc := e.zone(ctx)
	day := func(t time.Time) time.Time {
		t = t.UTC()
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc).UTC()
	}
	start, end := day(r.Start), day(r.End)
	if !end.After(start) {
		end = day(r.Start.UTC().AddDate(0, 0, 1))
	}
	return start, end
}

// --- push (calendar.Sync) ---

// PushCreate writes a new event to its outside calendars before it is saved.
// A restored event is created under its own id, so the same write drops its
// deleted-outside snapshot (PRD 6.5): the event and the list of deleted events never
// disagree.
func (e *Engine) PushCreate(ctx context.Context, row calendar.Event) (calendar.SyncWrite, error) {
	w, err := e.reconcile(ctx, calendar.Event{}, row, "", nil)
	if err != nil {
		return nil, err
	}
	w.undelete = row.ID
	return w, nil
}

// PushUpdate brings an event's outside copies in line with next, last inside the
// update's transaction.
func (e *Engine) PushUpdate(ctx context.Context, prev, next calendar.Event) (calendar.SyncWrite, error) {
	return e.reconcile(ctx, prev, next, "", nil)
}

// PushDelete deletes an event's outside copies before the event is deleted.
func (e *Engine) PushDelete(ctx context.Context, row calendar.Event) (calendar.SyncWrite, error) {
	return e.reconcile(ctx, row, calendar.Event{}, "", nil)
}

// step is one outside write of a reconcile, kept so it can be undone.
type step struct {
	op      string
	target  linked
	copy    Copy
	remote  Remote
	prevPay *Payload
	detail  string
}

// write is the result of a reconcile: copy rows to save in the calendar write's
// transaction, and the outside writes to undo if that transaction fails.
type write struct {
	e     *Engine
	saves []Copy
	drops []domain.ID
	steps []step
	notes []auditNote
	// deleted keeps an event deleted outside so it can be restored.
	deleted *Deleted
	// undelete drops the deleted-outside snapshot of an event created again.
	undelete domain.ID
	// pull is set when a pull makes these writes; nil for a person's own write.
	pull *pullRun
}

// Save records the copies (and their audit rows, which never carry notes).
func (w *write) Save(ctx context.Context) error {
	if !w.undelete.IsZero() {
		if err := w.e.d.Store.DropDeleted(ctx, w.undelete); err != nil {
			return err
		}
	}
	for _, id := range w.drops {
		if err := w.e.d.Store.DeleteCopy(ctx, id); err != nil {
			return err
		}
	}
	for _, c := range w.saves {
		if err := w.e.d.Store.PutCopy(ctx, c); err != nil {
			return err
		}
	}
	if w.deleted != nil {
		if err := w.e.d.Store.PutDeleted(ctx, *w.deleted); err != nil {
			return err
		}
	}
	for _, n := range w.notes {
		if err := w.e.auditNote(ctx, n); err != nil {
			return err
		}
	}
	return nil
}

// Undo puts the outside calendars back: an inserted copy is deleted and a patched copy
// gets its earlier fields again. A delete already made outside stays, as in Unified.
func (w *write) Undo(ctx context.Context) error {
	var errs []error
	for i := len(w.steps) - 1; i >= 0; i-- {
		s := w.steps[i]
		switch s.op {
		case OpCreate:
			if err := s.target.provider.Delete(ctx, s.target.link.ExternalCalendarID, s.remote.ID); err != nil && !errors.Is(err, ErrNotFound) {
				errs = append(errs, err)
			}
		case OpUpdate:
			if s.prevPay != nil {
				if _, err := s.target.provider.Patch(ctx, s.target.link.ExternalCalendarID, s.remote.ID, *s.prevPay); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}
	return errors.Join(errs...)
}

// reconcile works out the outside writes that take an event from prev to next (a zero
// next ID deletes it) and, unless writes are paused, makes them now in Unified's
// order. skip names a link left alone: the one a pulled change came from. run is set
// when a pull makes the change: an outside calendar refusing its copy then doesn't stop
// the change (see write.refused).
func (e *Engine) reconcile(ctx context.Context, prev, next calendar.Event, skip domain.ID, run *pullRun) (*write, error) {
	id := next.ID
	if id.IsZero() {
		id = prev.ID
	}
	w := &write{e: e, pull: run}
	if id.IsZero() {
		return w, nil
	}
	copies, err := e.d.Store.Copies(ctx, id)
	if err != nil {
		return nil, err
	}
	targets, err := e.targets(ctx, next, copies)
	if err != nil {
		return nil, err
	}
	paused, err := e.Paused(ctx)
	if err != nil {
		return nil, err
	}
	if !paused && run == nil {
		// Changes made while paused go first, in the order they were made. The replay
		// commits on its own, outside this write's transaction, because what it sends
		// outside stays sent whatever happens to this write. A pull doesn't replay here:
		// whatever starts a pull replays the queue once first (Tick, SyncNow, Pushed),
		// so a change the pull itself left waiting gets one try per run.
		if err := e.Flush(detached(ctx)); err != nil {
			return nil, err
		}
		if copies, err = e.d.Store.Copies(ctx, id); err != nil {
			return nil, err
		}
	}
	byLink := map[domain.ID]Copy{}
	for _, c := range copies {
		byLink[c.LinkID] = c
	}
	wanted := map[domain.ID]bool{}
	for _, t := range targets {
		wanted[t.link.ID] = true
		if t.link.ID == skip {
			continue
		}
		c, have := byLink[t.link.ID]
		if !have {
			if c, err = e.newCopy(id, t.link.ID); err != nil {
				return nil, err
			}
		}
		if paused {
			if err := e.queue(ctx, w, c, OpUpdate, t.detail == DetailBusy); err != nil {
				return nil, err
			}
			continue
		}
		if err := e.pushOne(ctx, w, c, t, prev, next); err != nil {
			return nil, errors.Join(err, w.Undo(context.WithoutCancel(ctx)))
		}
	}
	for _, c := range copies {
		if wanted[c.LinkID] || c.LinkID == skip || (next.IsExternal() && c.Source) {
			continue
		}
		if paused {
			if err := e.queue(ctx, w, c, OpDelete, c.Busy); err != nil {
				return nil, err
			}
			continue
		}
		if err := e.deleteOne(ctx, w, c); err != nil {
			return nil, errors.Join(err, w.Undo(context.WithoutCancel(ctx)))
		}
	}
	return w, nil
}

func (e *Engine) newCopy(event, link domain.ID) (Copy, error) {
	id, err := e.d.IDs()
	if err != nil {
		return Copy{}, err
	}
	return Copy{ID: id, EventID: event, LinkID: link, State: StateNotSent}, nil
}

// queue marks a copy not sent while writes are paused. A copy never sent stays a create;
// a delete of a copy never sent drops it.
func (e *Engine) queue(ctx context.Context, w *write, c Copy, op string, busy bool) error {
	switch {
	case op == OpDelete && c.ExternalID == "":
		w.drops = append(w.drops, c.ID)
		return nil
	case op == OpUpdate && c.ExternalID == "":
		op = OpCreate
	}
	seq, err := e.d.Store.NextSeq(ctx)
	if err != nil {
		return err
	}
	c.State, c.Pending, c.Seq, c.Busy, c.LastError, c.Attempts = StateNotSent, op, seq, busy, "", noTries
	w.saves = append(w.saves, c)
	return nil
}

// pushOne inserts or patches one copy.
func (e *Engine) pushOne(ctx context.Context, w *write, c Copy, t target, prev, next calendar.Event) error {
	busy := t.detail == DetailBusy
	lk, err := e.open(ctx, t.link)
	if err != nil {
		return w.refused(ctx, c, createOrUpdate(c), busy, t.link, next.ID, err)
	}
	pay, err := e.render(ctx, next, t.detail)
	if err != nil {
		return err
	}
	if c.Source && next.IsExternal() {
		// An outside-only event goes back to its own calendar with no Togavsu id.
		pay.TogavsuID = ""
	}
	cal := t.link.ExternalCalendarID
	var own *Remote
	if c.Source && c.ExternalID != "" && !busy {
		// The event began in this calendar, so what it says there of its own stays.
		held, err := lk.provider.Get(ctx, cal, c.ExternalID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return w.refused(ctx, c, createOrUpdate(c), busy, t.link, next.ID, err)
		}
		if err == nil {
			own = &held
			pay.keep(held)
		}
	}
	var r Remote
	op := OpUpdate
	if c.ExternalID == "" {
		op = OpCreate
		r, err = lk.provider.Insert(ctx, cal, pay)
	} else {
		r, err = lk.provider.Patch(ctx, cal, c.ExternalID, pay)
		if errors.Is(err, ErrNotFound) {
			op = OpCreate
			r, err = lk.provider.Insert(ctx, cal, pay)
		}
	}
	if err != nil {
		return w.refused(ctx, c, createOrUpdate(c), busy, t.link, next.ID, err)
	}
	s := step{op: op, target: lk, copy: c, remote: r, detail: t.detail}
	if op == OpUpdate && !prev.ID.IsZero() {
		was := t.detail
		if c.Busy {
			was = DetailBusy
		}
		if before, err := e.render(ctx, prev, was); err == nil {
			if c.Source && prev.IsExternal() {
				before.TogavsuID = ""
			}
			if own != nil {
				before.keep(*own)
			}
			s.prevPay = &before
		}
	}
	w.steps = append(w.steps, s)
	c.ExternalID, c.ETag, c.ExternalUpdated, c.LastPushed = r.ID, r.ETag, r.Updated, e.now()
	c.State, c.Pending, c.LastError, c.Busy, c.Attempts = StateSent, "", "", t.detail == DetailBusy, noTries
	w.saves = append(w.saves, c)
	w.notes = append(w.notes, auditNote{link: t.link.ID, field: "push", text: fmt.Sprintf("Sent event %s to %s", next.ID, lk.label())})
	return nil
}

// deleteOne deletes one copy outside; not found and gone count as deleted.
func (e *Engine) deleteOne(ctx context.Context, w *write, c Copy) error {
	if c.ExternalID != "" {
		link, err := e.d.Store.Link(ctx, c.LinkID)
		if err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				w.drops = append(w.drops, c.ID)
				return nil
			}
			return err
		}
		lk, err := e.open(ctx, link)
		if err != nil {
			return w.refused(ctx, c, OpDelete, c.Busy, link, c.EventID, err)
		}
		if err := lk.provider.Delete(ctx, link.ExternalCalendarID, c.ExternalID); err != nil && !errors.Is(err, ErrNotFound) {
			return w.refused(ctx, c, OpDelete, c.Busy, link, c.EventID, err)
		}
		w.steps = append(w.steps, step{op: OpDelete, target: lk, copy: c})
		w.notes = append(w.notes, auditNote{link: link.ID, field: "push", text: fmt.Sprintf("Deleted event %s from %s", c.EventID, lk.label())})
	}
	w.drops = append(w.drops, c.ID)
	return nil
}

// createOrUpdate is the waiting change a copy's insert or patch leaves when it is refused.
func createOrUpdate(c Copy) string {
	if c.ExternalID == "" {
		return OpCreate
	}
	return OpUpdate
}

// refused handles an outside calendar refusing one copy's write. The refusal is
// recorded on the link and in the audit log. In a person's own write it is returned, so
// the write rolls back with the provider's message (PRD 6.2). In a pull it belongs to
// that one copy alone, the way a refused change in the queue does (Flush): the copy
// waits in the queue with the try counted, is marked failed after
// calendar.sync_retry_limit tries, and the pull goes on with the rest of the list. Only
// an error in Togavsu's own store is returned then.
func (w *write) refused(ctx context.Context, c Copy, op string, busy bool, link Link, event domain.ID, err error) error {
	err = w.e.failed(ctx, link, event, err)
	if w.pull == nil {
		return err
	}
	if c.Pending == "" {
		seq, serr := w.e.d.Store.NextSeq(ctx)
		if serr != nil {
			return serr
		}
		c.Seq = seq
	}
	c.State, c.Pending, c.Busy, c.LastError = StateNotSent, op, busy, plainError(err)
	c.Attempts++
	if c.Attempts >= w.pull.limit {
		c.State = StateFailed
		w.notes = append(w.notes, gaveUp(c))
	}
	w.saves = append(w.saves, c)
	if link.ID == w.pull.link {
		w.pull.lastError = c.LastError
	}
	return nil
}

// gaveUp is the audit row for a copy marked failed.
func gaveUp(c Copy) auditNote {
	return auditNote{link: c.LinkID, field: "failure",
		text: fmt.Sprintf("Event %s: gave up after %d tries and marked it failed: %s", c.EventID, c.Attempts, c.LastError)}
}

// failed records a provider failure on the link and in the audit log, outside the
// calendar write's transaction so the record outlives its rollback, and returns err.
func (e *Engine) failed(ctx context.Context, link Link, event domain.ID, err error) error {
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		// The work was stopped (a stopping core), not refused: nothing to record.
		return err
	}
	bg := detached(ctx)
	if l, rerr := e.d.Store.Link(bg, link.ID); rerr == nil {
		l.LastError = plainError(err)
		_ = e.d.Store.PutLink(bg, l)
	}
	_ = e.auditNote(bg, auditNote{link: link.ID, field: "failure", text: fmt.Sprintf("Event %s: %s", event, plainError(err))})
	return err
}

// plainError is an error's text for a page or the audit log.
func plainError(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// --- paused changes ---

// Flush sends the copies marked not sent, in the order they were changed (PRD 6.2:
// turning calendar.sync_writes_paused off sends them in order). A copy the outside
// calendar refuses keeps its place and is tried again on the next flush; after
// calendar.sync_retry_limit tries it is marked failed, shown on the Connected calendars
// page, and left out of the queue. Either way the rest of the queue still goes out, so
// one refused change never holds up other events' writes or the pulls. Only a failure
// of Togavsu's own store stops the flush.
func (e *Engine) Flush(ctx context.Context) error {
	e.flushMu.Lock()
	defer e.flushMu.Unlock()
	paused, err := e.Paused(ctx)
	if err != nil || paused {
		return err
	}
	limit, err := e.number(ctx, SettingRetryLimit)
	if err != nil {
		return err
	}
	pending, err := e.d.Store.Pending(ctx)
	if err != nil {
		return err
	}
	for _, c := range pending {
		if err := e.flushOne(ctx, c, limit); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) flushOne(ctx context.Context, c Copy, limit int) error {
	w := &write{e: e}
	if c.Pending == OpDelete {
		if err := e.deleteOne(ctx, w, c); err != nil {
			return e.markFailed(ctx, c, limit, err)
		}
		return w.Save(ctx)
	}
	if e.cal == nil {
		return errors.New("calsync: no calendar service attached")
	}
	row, err := e.cal.StoredEvent(ctx, c.EventID)
	if err != nil {
		if isMissing(err) {
			// The event is gone and its delete was queued on its own row.
			return e.d.Store.DeleteCopy(ctx, c.ID)
		}
		return err
	}
	targets, err := e.targets(ctx, row, []Copy{c})
	if err != nil {
		return err
	}
	for _, t := range targets {
		if t.link.ID != c.LinkID {
			continue
		}
		if err := e.pushOne(ctx, w, c, t, calendar.Event{}, row); err != nil {
			return e.markFailed(ctx, c, limit, err)
		}
		return w.Save(ctx)
	}
	// A queued update may outlive its intended recipient. Keep the mapping for
	// an existing remote copy, but cancel the pending write.
	_, err = e.d.Store.Link(ctx, c.LinkID)
	if errors.Is(err, repository.ErrNotFound) || (err == nil && c.ExternalID == "") {
		return e.d.Store.DeleteCopy(ctx, c.ID)
	}
	if err != nil {
		return err
	}
	c.State, c.Pending, c.LastError, c.Attempts = StateSent, "", "", noTries
	return e.d.Store.PutCopy(ctx, c)
}

// markFailed records one refused try on a waiting copy, with the provider's message.
// The copy keeps waiting until it has been refused limit times; then it is marked
// failed and the audit log says so. The refusal itself is not returned: it belongs to
// this copy alone. Only an error saving the copy is.
func (e *Engine) markFailed(ctx context.Context, c Copy, limit int, err error) error {
	c.LastError = plainError(err)
	c.Attempts++
	if c.Attempts >= limit {
		c.State = StateFailed
	}
	if perr := e.d.Store.PutCopy(ctx, c); perr != nil {
		return errors.Join(err, perr)
	}
	if c.State == StateFailed {
		return e.auditNote(ctx, gaveUp(c))
	}
	return nil
}

// retryFailed puts one linked calendar's failed copies back in the queue with fresh tries,
// in the order they were changed. Sync now calls it before it flushes.
func (e *Engine) retryFailed(ctx context.Context, link domain.ID) error {
	copies, err := e.d.Store.LinkCopies(ctx, link)
	if err != nil {
		return err
	}
	for _, c := range copies {
		if c.State != StateFailed {
			continue
		}
		c.State, c.Attempts = StateNotSent, noTries
		if err := e.d.Store.PutCopy(ctx, c); err != nil {
			return err
		}
	}
	return nil
}

// failedCopies lists one linked calendar's copies marked failed, in the order they were
// changed.
func (e *Engine) failedCopies(ctx context.Context, link domain.ID) ([]Copy, error) {
	copies, err := e.d.Store.LinkCopies(ctx, link)
	if err != nil {
		return nil, err
	}
	var out []Copy
	for _, c := range copies {
		if c.State == StateFailed {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out, nil
}

func isMissing(err error) bool {
	if errors.Is(err, repository.ErrNotFound) {
		return true
	}
	var api *domain.APIError
	return errors.As(err, &api) && api.Code == domain.CodeNotFound
}

// --- audit ---

// auditNote is one sync audit row. Its text names events by id and never holds notes.
type auditNote struct {
	link  domain.ID
	field string
	text  string
}

func (e *Engine) auditNote(ctx context.Context, n auditNote) error {
	_, err := e.d.Audit.Record(ctx, system(), audit.Change{Entity: "calendar_link", EntityID: n.link, Field: n.field, New: n.text})
	return err
}

// detached is a context with none of ctx's values or cancellation: no open audit
// transaction rides along, so what it writes commits on its own.
func detached(context.Context) context.Context { return context.Background() }
