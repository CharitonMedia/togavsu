package calsync_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/calendar"
	. "github.com/CharitonMedia/togavsu/internal/calsync"
	"github.com/CharitonMedia/togavsu/internal/calsync/calfake"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

type quiet struct{}

func (quiet) SettingChanged(context.Context, settings.Change) error { return nil }

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// breakable is the calendar Memory store with a save that can be made to fail, the
// way the database write fails in CAL-01.
type breakable struct {
	*calendar.Memory
	mu        sync.Mutex
	failTitle string
	onPut     func(calendar.Event)
	onDelete  func(domain.ID)
}

func (b *breakable) PutEvent(ctx context.Context, row calendar.Event) error {
	b.mu.Lock()
	fail, on := b.failTitle, b.onPut
	b.mu.Unlock()
	if on != nil {
		on(row)
	}
	if fail != "" && row.Title == fail {
		return errors.New("synthetic database write failure")
	}
	return b.Memory.PutEvent(ctx, row)
}

func (b *breakable) DeleteEvent(ctx context.Context, id domain.ID) error {
	b.mu.Lock()
	on := b.onDelete
	b.mu.Unlock()
	if on != nil {
		on(id)
	}
	return b.Memory.DeleteEvent(ctx, id)
}

// fixture is Example Law LLC: Jordan Testwell (admin and attorney) and Riley
// Placeholder (staff), matter 2026-0001 Sample v. Placeholder, the firm calendar and
// each person's own calendar on the Google fake.
type fixture struct {
	t      *testing.T
	ctx    context.Context
	clock  *clock
	reg    *settings.Registry
	pm     *practice.Memory
	ps     *practice.Service
	cal    *calendar.Service
	store  *breakable
	sync   *Engine
	mem    *Memory
	fake   *calfake.Fake
	audit  *audit.Memory
	n      uint64
	jordan domain.Principal
	riley  domain.Principal
	matter domain.Matter
	area   domain.ID
	firm   Link
	acct   Account
	// provider, when set, is what the accounts sign in to in place of fake.
	provider Provider
}

const (
	firmCal   = "firm@example-law.test"
	jordanCal = "jordan@example-law.test"
	rileyCal  = "riley@example-law.test"
)

func tid(n uint64) domain.ID {
	id, err := domain.ComposeV7(1_767_000_000_000, uint16(n), n+77)
	if err != nil {
		panic(err)
	}
	return id
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	reg, err := settings.New(settings.NewMemory(), quiet{})
	if err != nil {
		t.Fatal(err)
	}
	pm := practice.NewMemory()
	ps := practice.New(pm, reg)
	am := audit.NewMemory()
	f := &fixture{t: t, ctx: ctx, reg: reg, pm: pm, ps: ps, audit: am, clock: &clock{t: time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)}, n: 100}
	aud, err := audit.New(am, f.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	f.jordan = f.user(1, "Jordan Testwell", "jordan@example-law.test", domain.RoleAdmin, domain.RoleAttorney)
	f.riley = f.user(2, "Riley Placeholder", "riley@example-law.test", domain.RoleStaff)
	if _, err := reg.Set(ctx, "firm.time_zone", "America/Chicago", f.jordan); err != nil {
		t.Fatal(err)
	}
	ids := func() (domain.ID, error) { f.n++; return tid(f.n), nil }
	f.store = &breakable{Memory: calendar.NewMemory(calendar.UsersFunc(pm.User))}
	f.mem = NewMemory()
	f.fake = calfake.New()
	f.fake.Now = f.clock.Now
	f.sync, err = New(Deps{
		Store: f.mem, Settings: reg, Audit: aud, Policy: ps.Policy, Users: calendar.UsersFunc(pm.User),
		Matter: func(ctx context.Context, id domain.ID) (MatterFacts, error) {
			m, err := ps.GetMatter(ctx, domain.Principal{UserID: domain.SystemUserID, Source: domain.SourceSystem}, id)
			if err != nil {
				return MatterFacts{}, err
			}
			return MatterFacts{Number: m.Matter.Number, ResponsibleAttorney: m.Matter.ResponsibleAttorneyID}, nil
		},
		Providers: map[string]Connector{ProviderGoogle: f.connect, ProviderMicrosoft: f.connect},
		PublicURL: "https://firm.example-law.test", Now: f.clock.Now, IDs: ids,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.cal, err = calendar.New(calendar.Deps{
		Store: f.store, Policy: ps.Policy, Matters: calendar.PracticeMatters{Svc: ps}, Users: calendar.UsersFunc(pm.User),
		Settings: reg, Audit: aud, Sync: f.sync, Now: f.clock.Now, IDs: ids,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.sync.UseCalendar(f.cal)
	area, err := ps.CreateArea(ctx, f.jordan, "Litigation", "", []string{"Intake"})
	if err != nil {
		t.Fatal(err)
	}
	f.area = area.ID
	f.matter = f.newMatter("Sample v. Placeholder")
	f.acct, err = f.sync.SaveAccount(ctx, f.jordan, AccountInput{Provider: ProviderGoogle,
		Secret: `{"type":"service_account","client_email":"togavsu@example-law.iam.test","private_key":"synthetic-not-a-key"}`, DelegatedAdmin: "jordan@example-law.test"})
	if err != nil {
		t.Fatal(err)
	}
	f.firm = f.link(LinkInput{AccountID: f.acct.ID, CalendarID: firmCal})
	return f
}

// connect signs an account in to the fake, or to f.provider when a test set one.
func (f *fixture) connect(context.Context, Account, string) (Provider, error) {
	if f.provider != nil {
		return f.provider, nil
	}
	return f.fake, nil
}

func (f *fixture) user(n uint64, name, email string, roles ...domain.Role) domain.Principal {
	f.t.Helper()
	p := domain.Principal{UserID: tid(n), Roles: roles, Source: domain.SourceUI}
	enc, err := domain.MarshalRoles(roles)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.pm.PutUser(f.ctx, domain.User{Meta: domain.Meta{ID: p.UserID}, Name: name, Email: email, Roles: enc, Active: true}); err != nil {
		f.t.Fatal(err)
	}
	return p
}

func (f *fixture) newMatter(name string) domain.Matter {
	f.t.Helper()
	m, err := f.ps.CreateMatter(f.ctx, f.jordan, practice.MatterInput{Name: name, PracticeAreaID: f.area, BillingType: practice.BillingHourly,
		ResponsibleAttorneyID: f.jordan.UserID})
	if err != nil {
		f.t.Fatal(err)
	}
	return m
}

func (f *fixture) link(in LinkInput) Link {
	f.t.Helper()
	l, err := f.sync.SaveLink(f.ctx, f.jordan, in)
	if err != nil {
		f.t.Fatal(err)
	}
	// The first pull backfills; later ones only read changes.
	if _, err := f.sync.SyncLink(f.ctx, l.ID); err != nil {
		f.t.Fatal(err)
	}
	return l
}

func (f *fixture) set(key, value string) {
	f.t.Helper()
	if _, err := f.reg.Set(f.ctx, key, value, f.jordan); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) at(day int, hour int) time.Time {
	return time.Date(2026, 12, day, hour, 0, 0, 0, time.UTC)
}

func (f *fixture) event(p domain.Principal, in calendar.EventInput) calendar.Event {
	f.t.Helper()
	e, err := f.cal.CreateEvent(f.ctx, p, in)
	if err != nil {
		f.t.Fatalf("create %q: %v", in.Title, err)
	}
	return e
}

func (f *fixture) hearing(title string) calendar.Event {
	return f.event(f.jordan, calendar.EventInput{Title: title, Kind: calendar.KindCourtDate, MatterID: f.matter.ID,
		StartsAt: f.at(15, 15), EndsAt: f.at(15, 16), Location: "Testcounty Courthouse", Notes: "Bring the work product binder",
		Attendees: []domain.ID{f.jordan.UserID}})
}

func (f *fixture) pull(l Link) PullResult {
	f.t.Helper()
	res, err := f.sync.SyncLink(f.ctx, l.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return res
}

func (f *fixture) remote(cal string, e calendar.Event) calsync_Remote {
	f.t.Helper()
	r, ok := f.fake.Find(cal, string(e.ID))
	if !ok {
		f.t.Fatalf("%s has no copy of %q", cal, e.Title)
	}
	return r
}

type calsync_Remote = Remote

func (f *fixture) history() []string {
	var out []string
	for _, row := range f.store.Stream() {
		out = append(out, row.Summary)
	}
	return out
}

func ops(calls []calfake.Call) []string {
	var out []string
	for _, c := range calls {
		if c.Op != "list" && c.Op != "test" {
			out = append(out, c.Op)
		}
	}
	return out
}

func code(err error) string {
	var api *domain.APIError
	if errors.As(err, &api) {
		return api.Code
	}
	if err == nil {
		return ""
	}
	return "other"
}

// CAL-01: creating an event writes the outside calendar first; when the database write
// then fails, the outside event is deleted and nothing is saved.
func TestCAL01CreateWritesOutsideFirstAndRollsBack(t *testing.T) {
	f := newFixture(t)
	e := f.hearing("Motion hearing")
	r := f.remote(firmCal, e)
	if r.TogavsuID != string(e.ID) {
		t.Fatalf("private Togavsu id %q, want %q", r.TogavsuID, e.ID)
	}
	before := len(f.fake.Calls())
	var outsideFirst bool
	f.store.onPut = func(row calendar.Event) {
		for _, c := range f.fake.Calls()[before:] {
			outsideFirst = outsideFirst || c.Op == "insert" && c.Payload.Title == row.Title
		}
	}
	f.store.failTitle = "Breaks the save"
	_, err := f.cal.CreateEvent(f.ctx, f.jordan, calendar.EventInput{Title: "Breaks the save", Kind: calendar.KindClientMeeting,
		StartsAt: f.at(16, 15), EndsAt: f.at(16, 16)})
	if err == nil {
		t.Fatal("create with a failing database write succeeded")
	}
	if !outsideFirst {
		t.Fatal("the database was written before Google")
	}
	if got := ops(f.fake.Calls()[before:]); strings.Join(got, ",") != "insert,delete" {
		t.Fatalf("Google calls %v, want insert then delete", got)
	}
	for _, r := range f.fake.Events(firmCal) {
		if r.Title == "Breaks the save" {
			t.Fatal("the Google event outlived the failed save")
		}
	}
	rows, _ := f.store.Events(f.ctx)
	if len(rows) != 1 {
		t.Fatalf("%d events saved, want only the first", len(rows))
	}
	pending, _ := f.mem.Pending(f.ctx)
	copies, _ := f.mem.Copies(f.ctx, rows[0].ID)
	if len(pending) != 0 || len(copies) != 1 {
		t.Fatalf("copies %d pending %d", len(copies), len(pending))
	}
}

// CAL-02: when Google refuses a patch, the update rolls back and the person sees the
// provider's message.
func TestCAL02PatchFailureRollsBackWithProviderMessage(t *testing.T) {
	f := newFixture(t)
	e := f.hearing("Status hearing")
	f.fake.FailNext("patch", calfake.Errorf("Rate Limit Exceeded"))
	moved := f.at(17, 15)
	_, err := f.cal.UpdateEvent(f.ctx, f.jordan, e.ID, calendar.EventPatch{StartsAt: &moved, EndsAt: ptr(f.at(17, 16))})
	if err == nil || !strings.Contains(err.Error(), "Rate Limit Exceeded") {
		t.Fatalf("update error %v, want Google's message", err)
	}
	got, _ := f.cal.StoredEvent(f.ctx, e.ID)
	if got.StartsAt != e.StartsAt {
		t.Fatal("the update was kept after Google refused it")
	}
	if r := f.remote(firmCal, e); !r.Start.Equal(e.Start()) {
		t.Fatal("Google's copy moved")
	}
	// A later update goes through and moves both.
	if _, err := f.cal.UpdateEvent(f.ctx, f.jordan, e.ID, calendar.EventPatch{StartsAt: &moved, EndsAt: ptr(f.at(17, 16))}); err != nil {
		t.Fatal(err)
	}
	if r := f.remote(firmCal, e); !r.Start.Equal(moved) {
		t.Fatalf("Google copy at %v, want %v", r.Start, moved)
	}
}

func ptr[T any](v T) *T { return &v }

// CAL-03: deleting deletes in Google first; 404 and 410 count as success.
func TestCAL03DeleteOutsideFirstNotFoundIsSuccess(t *testing.T) {
	f := newFixture(t)
	e := f.hearing("Pretrial conference")
	r := f.remote(firmCal, e)
	var goneFirst bool
	f.store.onDelete = func(id domain.ID) {
		if id == e.ID {
			_, still := f.fake.Find(firmCal, string(e.ID))
			goneFirst = !still
		}
	}
	if err := f.cal.DeleteEvent(f.ctx, f.jordan, e.ID); err != nil {
		t.Fatal(err)
	}
	if !goneFirst {
		t.Fatal("the Togavsu row was deleted before Google's copy")
	}
	// Already gone outside (404): the delete still succeeds.
	e2 := f.hearing("Second conference")
	r2 := f.remote(firmCal, e2)
	if err := f.fake.OutsideDelete(firmCal, r2.ID, "riley@example-law.test"); err != nil {
		t.Fatal(err)
	}
	if err := f.cal.DeleteEvent(f.ctx, f.jordan, e2.ID); err != nil {
		t.Fatalf("delete of an event already gone outside: %v", err)
	}
	// A provider that reports 410 Gone as ErrNotFound also counts as deleted.
	e3 := f.hearing("Third conference")
	f.fake.FailNext("delete", ErrNotFound)
	if err := f.cal.DeleteEvent(f.ctx, f.jordan, e3.ID); err != nil {
		t.Fatalf("delete with 410 from Google: %v", err)
	}
	// Any other failure keeps the event.
	e4 := f.hearing("Fourth conference")
	f.fake.FailNext("delete", calfake.Errorf("Backend Error"))
	if err := f.cal.DeleteEvent(f.ctx, f.jordan, e4.ID); err == nil || !strings.Contains(err.Error(), "Backend Error") {
		t.Fatalf("delete with a Google failure: %v", err)
	}
	if _, err := f.cal.StoredEvent(f.ctx, e4.ID); err != nil {
		t.Fatal("the event was deleted though Google refused")
	}
	_ = r
}

// CAL-04: with writes paused, saves succeed locally and are marked not sent; turning it
// off sends them in the order they were changed.
func TestCAL04PausedWritesQueueAndReplayInOrder(t *testing.T) {
	f := newFixture(t)
	sent := f.hearing("Sent before the pause")
	f.set(SettingPaused, "true")
	before := len(f.fake.Calls())
	a := f.event(f.jordan, calendar.EventInput{Title: "First while paused", Kind: calendar.KindClientMeeting, StartsAt: f.at(18, 15), EndsAt: f.at(18, 16)})
	b := f.event(f.jordan, calendar.EventInput{Title: "Second while paused", Kind: calendar.KindClientMeeting, StartsAt: f.at(19, 15), EndsAt: f.at(19, 16)})
	title := "Renamed while paused"
	if _, err := f.cal.UpdateEvent(f.ctx, f.jordan, sent.ID, calendar.EventPatch{Title: &title}); err != nil {
		t.Fatal(err)
	}
	if err := f.cal.DeleteEvent(f.ctx, f.jordan, a.ID); err != nil {
		t.Fatal(err)
	}
	if got := ops(f.fake.Calls()[before:]); len(got) != 0 {
		t.Fatalf("Google got %v while writes were paused", got)
	}
	pending, _ := f.mem.Pending(f.ctx)
	var order []string
	for _, c := range pending {
		if c.State != StateNotSent {
			t.Fatalf("copy %s state %s", c.ID, c.State)
		}
		order = append(order, c.Pending)
	}
	// a's create was dropped when a was deleted before it was ever sent.
	if strings.Join(order, ",") != "create,update" {
		t.Fatalf("pending %v", order)
	}
	f.set(SettingPaused, "false")
	if err := f.sync.Tick(f.ctx); err != nil {
		t.Fatal(err)
	}
	var replay []string
	for _, c := range f.fake.Calls()[before:] {
		if c.Op == "insert" || c.Op == "patch" {
			replay = append(replay, c.Op+":"+c.Payload.Title)
		}
	}
	if strings.Join(replay, ",") != "insert:Second while paused,patch:Renamed while paused" {
		t.Fatalf("replay %v", replay)
	}
	if r := f.remote(firmCal, b); r.Title != "Second while paused" {
		t.Fatal(r.Title)
	}
	if pending, _ := f.mem.Pending(f.ctx); len(pending) != 0 {
		t.Fatalf("%d still pending", len(pending))
	}
	// A delete of an event that was sent waits too, and goes out on replay.
	f.set(SettingPaused, "true")
	if err := f.cal.DeleteEvent(f.ctx, f.jordan, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.fake.Find(firmCal, string(b.ID)); !ok {
		t.Fatal("deleted in Google while paused")
	}
	f.set(SettingPaused, "false")
	if err := f.sync.Flush(f.ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.fake.Find(firmCal, string(b.ID)); ok {
		t.Fatal("the paused delete was never sent")
	}
}

// CAL-05: a time change made in Google comes in on the next poll with a history entry
// naming Google and the email; notes are unchanged.
func TestCAL05OutsideTimeChangeComesIn(t *testing.T) {
	f := newFixture(t)
	e := f.hearing("Motion hearing")
	r := f.remote(firmCal, e)
	f.clock.Add(time.Minute)
	moved := f.at(22, 14)
	if err := f.fake.OutsideEdit(firmCal, r.ID, "riley@example-law.test", func(x *Remote) {
		x.Start, x.End = moved, moved.Add(time.Hour)
		x.Description = "Outside notes never come in"
	}); err != nil {
		t.Fatal(err)
	}
	res := f.pull(f.firm)
	if res.Changed != 1 {
		t.Fatalf("pull %+v", res)
	}
	got, _ := f.cal.StoredEvent(f.ctx, e.ID)
	if !got.Start().Equal(moved) || got.Notes != e.Notes || got.MatterID != e.MatterID {
		t.Fatalf("event %v notes %q matter %s", got.Start(), got.Notes, got.MatterID)
	}
	if !contains(f.history(), "Changed in Google Calendar by riley@example-law.test") {
		t.Fatalf("history %v", f.history())
	}
	// The next pull has nothing new: Togavsu's own echo is not a change.
	if res := f.pull(f.firm); res.Changed != 0 {
		t.Fatalf("second pull %+v", res)
	}
}

// CAL-05 when the provider can't name the person: the history names the outside
// calendar, shows no email and says why, and the change still comes in.
func TestCAL05HistorySaysWhyNoEmail(t *testing.T) {
	f := newFixture(t)
	e := f.hearing("Motion hearing")
	r := f.remote(firmCal, e)
	f.clock.Add(time.Minute)
	moved := f.at(22, 14)
	why := "the Google Workspace audit log has no record of who made this change yet"
	if err := f.fake.OutsideEdit(firmCal, r.ID, "", func(x *Remote) {
		x.Start, x.End = moved, moved.Add(time.Hour)
		x.ChangedByWhy = why
	}); err != nil {
		t.Fatal(err)
	}
	if res := f.pull(f.firm); res.Changed != 1 {
		t.Fatalf("pull %+v", res)
	}
	if !contains(f.history(), "Changed in Google Calendar (no email is shown because "+why+")") {
		t.Fatalf("history %v", f.history())
	}
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// Both sides changed since the last sync: the later change wins and history says so.
func TestBothChangedLaterWins(t *testing.T) {
	f := newFixture(t)
	e := f.hearing("Motion hearing")
	r := f.remote(firmCal, e)
	f.set(SettingPaused, "true")
	f.clock.Add(time.Minute)
	title := "Renamed in Togavsu"
	if _, err := f.cal.UpdateEvent(f.ctx, f.jordan, e.ID, calendar.EventPatch{Title: &title}); err != nil {
		t.Fatal(err)
	}
	f.clock.Add(time.Minute)
	if err := f.fake.OutsideEdit(firmCal, r.ID, "riley@example-law.test", func(x *Remote) { x.Title = "Renamed in Google" }); err != nil {
		t.Fatal(err)
	}
	f.pull(f.firm)
	got, _ := f.cal.StoredEvent(f.ctx, e.ID)
	if got.Title != "Renamed in Google" {
		t.Fatalf("title %q, want the later outside change", got.Title)
	}
	if !contains(f.history(), "Changed in Google Calendar by riley@example-law.test; it was later than the change made in Togavsu") {
		t.Fatalf("history %v", f.history())
	}
}

// CAL-07: a court date deleted outside is put back with a notice to the owner and the
// responsible attorney; a client meeting deleted outside is deleted in Togavsu and can
// be restored from history.
func TestCAL07ProtectedKindsPutBackOthersRestorable(t *testing.T) {
	f := newFixture(t)
	f.set(SettingPaused, "false")
	court := f.event(f.riley, calendar.EventInput{Title: "Trial setting", Kind: calendar.KindCourtDate, MatterID: f.matter.ID,
		StartsAt: f.at(20, 15), EndsAt: f.at(20, 16), Attendees: []domain.ID{f.riley.UserID}})
	meeting := f.event(f.jordan, calendar.EventInput{Title: "Client meeting with Avery Sample", Kind: calendar.KindClientMeeting,
		MatterID: f.matter.ID, StartsAt: f.at(21, 15), EndsAt: f.at(21, 16)})
	rc, rm := f.remote(firmCal, court), f.remote(firmCal, meeting)
	for _, id := range []string{rc.ID, rm.ID} {
		if err := f.fake.OutsideDelete(firmCal, id, "riley@example-law.test"); err != nil {
			t.Fatal(err)
		}
	}
	res := f.pull(f.firm)
	if res.PutBack != 1 || res.Removed != 1 {
		t.Fatalf("pull %+v", res)
	}
	back := f.remote(firmCal, court)
	if back.ID == rc.ID || back.Title != "Trial setting" {
		t.Fatalf("court date not put back: %+v", back)
	}
	if _, err := f.cal.StoredEvent(f.ctx, court.ID); err != nil {
		t.Fatal("the court date left Togavsu")
	}
	want := "A court date was deleted in Google Calendar and Togavsu put it back."
	for _, p := range []domain.Principal{f.riley, f.jordan} {
		notes, err := f.cal.Notices(f.ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, n := range notes {
			found = found || n.Body == want
		}
		if !found {
			t.Fatalf("%s got no notice: %+v", p.UserID, notes)
		}
	}
	if _, err := f.cal.StoredEvent(f.ctx, meeting.ID); err == nil {
		t.Fatal("the client meeting is still in Togavsu")
	}
	gone, err := f.sync.DeletedEvents(f.ctx, f.jordan)
	if err != nil || len(gone) != 1 || gone[0].Event.ID != meeting.ID || gone[0].Summary != "Deleted in Google Calendar by riley@example-law.test" {
		t.Fatalf("deleted list %+v %v", gone, err)
	}
	restored, err := f.sync.RestoreDeleted(f.ctx, f.jordan, meeting.ID)
	if err != nil {
		t.Fatal(err)
	}
	if restored.ID != meeting.ID || restored.Notes != meeting.Notes || restored.Title != meeting.Title {
		t.Fatalf("restored %+v", restored)
	}
	if r := f.remote(firmCal, meeting); r.Title != meeting.Title {
		t.Fatal("the restored meeting was not sent back out")
	}
	if gone, _ := f.sync.DeletedEvents(f.ctx, f.jordan); len(gone) != 0 {
		t.Fatal("restored event still listed as deleted")
	}
}

// CAL-08 and CORE-45: an event made only on Riley's calendar shows to others as busy
// with no title, counts against Riley's available dates and busy blocks, and Riley can
// link it to 2026-0001.
func TestCAL08OutsideOnlyEventIsBusyAndLinkable(t *testing.T) {
	f := newFixture(t)
	riley := f.link(LinkInput{AccountID: f.acct.ID, OwnerUserID: f.riley.UserID})
	if riley.ExternalCalendarID != "riley@example-law.test" {
		t.Fatalf("default calendar %q, want Riley's own email", riley.ExternalCalendarID)
	}
	day := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	r := f.fake.OutsideAdd(rileyCal, Remote{Title: "Dentist", Location: "Main Street", Start: day.Add(15 * time.Hour), End: day.Add(16 * time.Hour)}, "riley@example-law.test")
	if res := f.pull(riley); res.Added != 1 {
		t.Fatalf("pull %+v", res)
	}
	mine, err := f.cal.ListEvents(f.ctx, f.riley, calendar.EventFilter{Origin: calendar.OriginExternal})
	if err != nil || len(mine) != 1 || mine[0].Title != "Dentist" {
		t.Fatalf("Riley's view %+v %v", mine, err)
	}
	others, err := f.cal.ListEvents(f.ctx, f.jordan, calendar.EventFilter{Origin: calendar.OriginExternal})
	if err != nil || len(others) != 1 || others[0].Title != calendar.BusyTitle || others[0].Location != "" {
		t.Fatalf("Jordan's view %+v %v", others, err)
	}
	if all, _ := f.cal.ListEvents(f.ctx, f.jordan, calendar.EventFilter{Origin: calendar.OriginTogavsu}); len(all) != 0 {
		t.Fatalf("origin=togavsu listed %d", len(all))
	}
	if _, err := f.cal.UpdateEvent(f.ctx, f.jordan, mine[0].ID, calendar.EventPatch{Title: ptr("Peek")}); code(err) != domain.CodeForbidden {
		t.Fatalf("someone else changed Riley's own event: %v", err)
	}
	busy, err := f.cal.ListBusy(f.ctx, f.jordan, calendar.EventFilter{UserID: f.riley.UserID, From: day, To: day.AddDate(0, 0, 1)})
	if err != nil || len(busy) != 1 {
		t.Fatalf("busy blocks %+v %v", busy, err)
	}
	// Available dates are listed for attorneys, so Jordan's own outside event shows
	// that an imported event takes the day there too (CORE-45).
	f.link(LinkInput{AccountID: f.acct.ID, OwnerUserID: f.jordan.UserID})
	f.fake.OutsideAdd(jordanCal, Remote{Title: "Bar association lunch", Start: day.AddDate(0, 0, 1).Add(17 * time.Hour), End: day.AddDate(0, 0, 1).Add(18 * time.Hour)}, "jordan@example-law.test")
	links, _ := f.sync.Links(f.ctx, f.jordan)
	for _, l := range links {
		if l.OwnerUserID == f.jordan.UserID {
			f.pull(l)
		}
	}
	avail, err := f.cal.AvailableDates(f.ctx, f.jordan, calendar.AvailableRequest{UserID: f.jordan.UserID, StartDate: "2026-12-14", EndDate: "2026-12-18"})
	if err != nil {
		t.Fatal(err)
	}
	if len(avail.Dates) != 4 {
		t.Fatalf("available dates %+v", avail.Dates)
	}
	for _, d := range avail.Dates {
		if d.Date == "2026-12-17" {
			t.Fatalf("Jordan is busy on Dec 17 but it is listed available: %+v", avail.Dates)
		}
	}
	if strings.Contains(avail.Pleading+avail.Letter, "Bar association") {
		t.Fatal("available dates show the outside title")
	}
	linked, err := f.sync.LinkEvent(f.ctx, f.riley, mine[0].ID, f.matter.ID, calendar.KindClientMeeting)
	if err != nil {
		t.Fatal(err)
	}
	if linked.IsExternal() || linked.BusyOnly || linked.MatterID != f.matter.ID {
		t.Fatalf("linked %+v", linked)
	}
	if got, err := f.cal.GetEvent(f.ctx, f.jordan, linked.ID); err != nil || got.Title != "Dentist" {
		t.Fatalf("after linking Jordan sees %+v %v", got, err)
	}
	src, ok := f.fake.Find(rileyCal, string(linked.ID))
	if !ok || src.ID != r.ID || !strings.Contains(src.Description, "Matter "+f.matter.Number) {
		t.Fatalf("Riley's copy %+v", src)
	}
	if fr := f.remote(firmCal, linked); fr.Title != "Dentist" {
		t.Fatalf("firm copy %+v", fr)
	}
}

// CAL-09: an event on any matter goes in full, at calendar.sync_detail, to the firm
// calendar and to every attendee's calendar.
func TestCAL09MatterEventsGoOutAtTheSyncDetail(t *testing.T) {
	f := newFixture(t)
	f.link(LinkInput{AccountID: f.acct.ID, OwnerUserID: f.jordan.UserID})
	f.link(LinkInput{AccountID: f.acct.ID, OwnerUserID: f.riley.UserID})
	guardianship := f.newMatter("Guardianship")
	e := f.event(f.jordan, calendar.EventInput{Title: "Guardianship hearing", Kind: calendar.KindCourtDate, MatterID: guardianship.ID,
		StartsAt: f.at(23, 15), EndsAt: f.at(23, 16), Location: "Testcounty Courthouse", Notes: "Bring the file",
		Attendees: []domain.ID{f.jordan.UserID, f.riley.UserID}})
	for _, cal := range []string{firmCal, rileyCal, jordanCal} {
		r := f.remote(cal, e)
		if r.Title != "Guardianship hearing" || r.Location != "Testcounty Courthouse" || strings.Contains(r.Description, "Bring the file") {
			t.Fatalf("%s holds %+v", cal, r)
		}
	}
}

func TestDeactivatedCalendarOwnerReceivesNoQueuedOrNewUpdates(t *testing.T) {
	f := newFixture(t)
	link := f.link(LinkInput{AccountID: f.acct.ID, OwnerUserID: f.riley.UserID})
	f.set(SettingDetail, DetailFull)
	event := f.event(f.jordan, calendar.EventInput{Title: "Motion hearing", Kind: calendar.KindCourtDate, MatterID: f.matter.ID,
		StartsAt: f.at(23, 15), EndsAt: f.at(23, 16), Attendees: []domain.ID{f.riley.UserID}})
	remote := f.remote(rileyCal, event)
	f.set(SettingPaused, "true")
	title := "Queued hearing update"
	if _, err := f.cal.UpdateEvent(f.ctx, f.jordan, event.ID, calendar.EventPatch{Title: &title}); err != nil {
		t.Fatal(err)
	}
	user, err := f.pm.User(f.ctx, f.riley.UserID)
	if err != nil {
		t.Fatal(err)
	}
	user.Active = false
	if err := f.pm.PutUser(f.ctx, user); err != nil {
		t.Fatal(err)
	}
	before := len(f.fake.Calls())
	f.set(SettingPaused, "false")
	if err := f.sync.Flush(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.remote(firmCal, event)
	if err := f.fake.OutsideDelete(rileyCal, remote.ID, "riley@example-law.test"); err != nil {
		t.Fatal(err)
	}
	if res := f.pull(link); res.PutBack != 0 {
		t.Fatalf("protected event was recreated for an inactive calendar owner: %+v", res)
	}
	// Reactivating the account with a client role still gives it no calendar access.
	user.Active = true
	user.Roles, err = domain.MarshalRoles([]domain.Role{domain.RoleClient})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.pm.PutUser(f.ctx, user); err != nil {
		t.Fatal(err)
	}
	title = "New hearing update"
	if _, err := f.cal.UpdateEvent(f.ctx, f.jordan, event.ID, calendar.EventPatch{Title: &title}); err != nil {
		t.Fatal(err)
	}
	for _, call := range f.fake.Calls()[before:] {
		if call.Calendar == rileyCal && (call.Op == "insert" || call.Op == "patch") {
			t.Fatalf("event details reached an inactive user's calendar: %+v", call)
		}
	}
}

func TestSyncRefreshesAnExistingBusyCopy(t *testing.T) {
	f := newFixture(t)
	f.set(SettingDetail, DetailBusy)
	event := f.hearing("Calendar upgrade hearing")
	f.pull(f.firm)
	previous := f.remote(firmCal, event)
	if previous.Title != calendar.BusyTitle {
		t.Fatalf("expected Busy placeholder: %+v", previous)
	}
	f.set(SettingDetail, DetailTitle)
	f.set(SettingPaused, "true")
	f.pull(f.firm)
	f.clock.Add(time.Minute)
	moved := f.at(15, 16)
	if err := f.fake.OutsideEdit(firmCal, previous.ID, "riley@example-law.test", func(r *Remote) {
		r.Start, r.End = moved, moved.Add(time.Hour)
	}); err != nil {
		t.Fatal(err)
	}
	f.set(SettingPaused, "false")
	if err := f.sync.Flush(f.ctx); err != nil {
		t.Fatal(err)
	}
	if remote := f.remote(firmCal, event); remote.Title != calendar.BusyTitle || !remote.Start.Equal(moved) {
		t.Fatalf("resuming writes changed the outside event before its pull: %+v", remote)
	}
	f.pull(f.firm)
	stored, err := f.cal.StoredEvent(f.ctx, event.ID)
	if err != nil || stored.Title != event.Title || stored.Location != event.Location || !stored.Start().Equal(moved) {
		t.Fatalf("outside move of a Busy copy changed private details: %+v %v", stored, err)
	}
	current := f.remote(firmCal, event)
	if current.ID != previous.ID || current.Title != event.Title || current.Location != event.Location {
		t.Fatalf("copy after refresh: %+v", current)
	}
}

func TestSyncBusyRefreshStopsAtRetryLimit(t *testing.T) {
	f := newFixture(t)
	f.set(SettingRetryLimit, "2")
	f.set(SettingDetail, DetailBusy)
	event := f.hearing("Hearing calendar refresh")
	f.pull(f.firm)
	f.set(SettingDetail, DetailTitle)
	for i := 0; i < 2; i++ {
		f.fake.FailNext("patch", calfake.Errorf("provider refused refresh"))
		f.pull(f.firm)
	}
	copies, err := f.mem.Copies(f.ctx, event.ID)
	if err != nil || len(copies) != 1 || copies[0].State != StateFailed || copies[0].Pending != "" || copies[0].Attempts != 2 {
		t.Fatalf("refresh state: %+v %v", copies, err)
	}
	f.pull(f.firm)
	if copy := f.remote(firmCal, event); copy.Title != calendar.BusyTitle {
		t.Fatalf("automatic pull retried a failed refresh: %+v", copy)
	}
	if _, err := f.sync.SyncNow(f.ctx, f.jordan, f.firm.ID); err != nil {
		t.Fatal(err)
	}
	if copy := f.remote(firmCal, event); copy.Title != event.Title {
		t.Fatalf("manual sync did not retry the refresh: %+v", copy)
	}
}

func TestSyncRefreshesBusyCopyOfLinkedExternalEvent(t *testing.T) {
	f := newFixture(t)
	start := f.at(16, 15)
	outside := f.fake.OutsideAdd(firmCal, Remote{Title: "Imported appointment", Start: start, End: start.Add(time.Hour)}, "riley@example-law.test")
	f.pull(f.firm)
	rows, err := f.cal.ListEvents(f.ctx, f.jordan, calendar.EventFilter{Origin: calendar.OriginExternal})
	if err != nil || len(rows) != 1 {
		t.Fatalf("imported events: %+v %v", rows, err)
	}
	f.set(SettingDetail, DetailBusy)
	linked, err := f.sync.LinkEvent(f.ctx, f.jordan, rows[0].ID, f.matter.ID, calendar.KindClientMeeting)
	if err != nil {
		t.Fatal(err)
	}
	if old := f.remote(firmCal, linked); old.ID != outside.ID || old.Title != calendar.BusyTitle {
		t.Fatalf("expected original copy with Busy title: %+v", old)
	}
	f.set(SettingDetail, DetailTitle)
	f.pull(f.firm)
	if current := f.remote(firmCal, linked); current.ID != outside.ID || current.Title != linked.Title {
		t.Fatalf("linked imported copy after refresh: %+v", current)
	}
}

func TestSyncDoesNotRefreshAnOutOfWindowBusyCopy(t *testing.T) {
	f := newFixture(t)
	f.set(SettingDetail, DetailBusy)
	event := f.event(f.jordan, calendar.EventInput{Title: "Ordinary meeting", Kind: calendar.KindClientMeeting,
		StartsAt: f.at(15, 15), EndsAt: f.at(15, 16), MatterID: f.matter.ID})
	f.pull(f.firm)
	copy := f.remote(firmCal, event)
	f.clock.Add(90 * 24 * time.Hour)
	f.set(SettingWindowBack, "10")
	if err := f.fake.OutsideDelete(firmCal, copy.ID, "riley@example-law.test"); err != nil {
		t.Fatal(err)
	}
	f.fake.ExpireToken(firmCal)
	f.set(SettingDetail, DetailTitle)
	f.pull(f.firm)
	if _, found := f.fake.Find(firmCal, string(event.ID)); found {
		t.Fatal("sync recreated an ordinary meeting outside its window")
	}
}

// CAL-10: title_and_matter sends no notes, busy_only no title, full the notes.
func TestCAL10DetailLevels(t *testing.T) {
	f := newFixture(t)
	e := f.hearing("Motion hearing")
	r := f.remote(firmCal, e)
	if strings.Contains(r.Description, e.Notes) || r.Title != "Motion hearing" || !strings.Contains(r.Description, "Matter "+f.matter.Number) {
		t.Fatalf("title_and_matter sent %+v", r)
	}
	f.set(SettingDetail, DetailBusy)
	e2 := f.hearing("Busy only hearing")
	if r := f.remote(firmCal, e2); r.Title != calendar.BusyTitle || r.Location != "" || r.Description != "" {
		t.Fatalf("busy_only sent %+v", r)
	}
	f.set(SettingDetail, DetailFull)
	e3 := f.hearing("Full hearing")
	if r := f.remote(firmCal, e3); !strings.Contains(r.Description, e3.Notes) || r.Title != "Full hearing" {
		t.Fatalf("full sent %+v", r)
	}
	f.set(SettingDetail, DetailTitle)
	for _, c := range f.fake.Calls() {
		if c.Payload.Title == "Motion hearing" && strings.Contains(c.Payload.Description, e.Notes) {
			t.Fatal("notes went out at title_and_matter")
		}
	}
}

// CAL-11: a recurring series comes in as individual events inside the window and none
// outside it.
func TestCAL11RecurringSeriesInsideWindowOnly(t *testing.T) {
	f := newFixture(t)
	f.set(SettingWindowAhead, "60")
	f.set(SettingWindowBack, "10")
	first := f.clock.Now().AddDate(0, 0, -30)
	f.fake.OutsideSeries(firmCal, Remote{Title: "Weekly staff meeting", Start: first, End: first.Add(time.Hour)}, 7*24*time.Hour, 20, "jordan@example-law.test")
	res := f.pull(f.firm)
	from, to := f.clock.Now().AddDate(0, 0, -10), f.clock.Now().AddDate(0, 0, 60)
	rows, _ := f.store.Events(f.ctx)
	want := 0
	for i := range 20 {
		s := first.Add(time.Duration(i) * 7 * 24 * time.Hour)
		if s.Before(to) && s.Add(time.Hour).After(from) {
			want++
		}
	}
	if len(rows) != want || res.Added != want || res.Outside != 20-want {
		t.Fatalf("%d events came in (pull %+v), want %d", len(rows), res, want)
	}
	for _, row := range rows {
		if row.Start().Before(from) || !row.Start().Before(to) {
			t.Fatalf("instance outside the window came in: %v", row.Start())
		}
		if row.Kind != calendar.KindOther || !row.MatterID.IsZero() || row.BusyOnly {
			t.Fatalf("firm outside event %+v", row)
		}
	}
	// Togavsu pushes nothing back for them, recurring or not.
	for _, c := range f.fake.Calls() {
		if c.Op == "insert" && c.Payload.Title == "Weekly staff meeting" {
			t.Fatal("an outside series was pushed back")
		}
	}
}

// An expired sync token starts a full sync, which notices an event deleted meanwhile.
func TestExpiredTokenResyncs(t *testing.T) {
	f := newFixture(t)
	e := f.event(f.jordan, calendar.EventInput{Title: "Client call", Kind: calendar.KindClientMeeting, StartsAt: f.at(18, 15), EndsAt: f.at(18, 16)})
	r := f.remote(firmCal, e)
	if err := f.fake.OutsideDelete(firmCal, r.ID, "riley@example-law.test"); err != nil {
		t.Fatal(err)
	}
	f.fake.ExpireToken(firmCal)
	if res := f.pull(f.firm); res.Removed != 1 {
		t.Fatalf("pull %+v", res)
	}
}

// The Test button reads one event, writes and deletes a test event, and says so.
func TestTestLinkSaysWhatHappened(t *testing.T) {
	f := newFixture(t)
	f.hearing("Motion hearing")
	res, err := f.sync.TestLink(f.ctx, f.jordan, f.firm.ID)
	if err != nil || !res.OK || res.Message != "Google Calendar works. Read one event, then wrote and deleted a test event." {
		t.Fatalf("test %+v %v", res, err)
	}
	f.fake.FailNext("insert", calfake.Errorf("The caller does not have permission"))
	res, err = f.sync.TestLink(f.ctx, f.jordan, f.firm.ID)
	if err != nil || res.OK || res.Message != "Writing a test event failed: The caller does not have permission" {
		t.Fatalf("failed test %+v %v", res, err)
	}
	if a, _ := f.mem.Account(f.ctx, f.acct.ID); a.Status != StatusError {
		t.Fatalf("account status %s", a.Status)
	}
}

// Users pick their own calendar only while calendar.sync_users_choose is on; the firm
// calendar and other people's are the admin's.
func TestLinkPermissions(t *testing.T) {
	f := newFixture(t)
	if _, err := f.sync.SaveLink(f.ctx, f.riley, LinkInput{AccountID: f.acct.ID, OwnerUserID: f.riley.UserID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.sync.SaveLink(f.ctx, f.riley, LinkInput{AccountID: f.acct.ID, CalendarID: "other@example-law.test"}); code(err) != domain.CodeForbidden {
		t.Fatalf("staff set the firm calendar: %v", err)
	}
	if _, err := f.sync.SaveLink(f.ctx, f.riley, LinkInput{AccountID: f.acct.ID, OwnerUserID: f.jordan.UserID}); code(err) != domain.CodeForbidden {
		t.Fatalf("staff set Jordan's calendar: %v", err)
	}
	if _, err := f.sync.Accounts(f.ctx, f.riley); code(err) != domain.CodeForbidden {
		t.Fatalf("staff read accounts: %v", err)
	}
	links, err := f.sync.Links(f.ctx, f.riley)
	if err != nil || len(links) != 1 || links[0].OwnerUserID != f.riley.UserID {
		t.Fatalf("Riley's links %+v %v", links, err)
	}
	if _, err := f.sync.SyncNow(f.ctx, f.riley, f.firm.ID); code(err) != domain.CodeNotFound {
		t.Fatalf("staff synced the firm calendar: %v", err)
	}
	f.set(SettingUsersChoose, "false")
	if _, err := f.sync.SaveLink(f.ctx, f.riley, LinkInput{AccountID: f.acct.ID, OwnerUserID: f.riley.UserID, CalendarID: "x@example-law.test"}); code(err) != domain.CodeForbidden {
		t.Fatalf("users_choose off: %v", err)
	}
}

// Every firm user sees and may restore an event on any matter deleted outside.
func TestDeletedMatterEventReachesEveryFirmUser(t *testing.T) {
	f := newFixture(t)
	guardianship := f.newMatter("Guardianship")
	e := f.event(f.jordan, calendar.EventInput{Title: "Guardianship meeting", Kind: calendar.KindClientMeeting, MatterID: guardianship.ID,
		StartsAt: f.at(23, 15), EndsAt: f.at(23, 16)})
	r := f.remote(firmCal, e)
	if err := f.fake.OutsideDelete(firmCal, r.ID, "riley@example-law.test"); err != nil {
		t.Fatal(err)
	}
	f.pull(f.firm)
	for _, p := range []domain.Principal{f.riley, f.jordan} {
		if gone, _ := f.sync.DeletedEvents(f.ctx, p); len(gone) != 1 {
			t.Fatalf("%v sees %d deleted events", p.Roles, len(gone))
		}
	}
	if _, err := f.sync.RestoreDeleted(f.ctx, f.riley, e.ID); err != nil {
		t.Fatalf("Riley restore: %v", err)
	}
}

// Push notices: with calendar.sync_push on and a public address, each link gets a
// channel; a notice with the right token pulls the calendar, a wrong one is refused.
func TestPushChannels(t *testing.T) {
	f := newFixture(t)
	f.set(SettingPush, "true")
	if err := f.sync.Tick(f.ctx); err != nil {
		t.Fatal(err)
	}
	l, _ := f.mem.Link(f.ctx, f.firm.ID)
	token := f.fake.WatchToken(l.WatchID)
	if l.WatchID == "" || token == "" || l.WatchTokenHash == token || l.WatchTokenHash == "" {
		t.Fatalf("watch %+v", l)
	}
	if err := f.sync.Pushed(f.ctx, l.ID, "wrong"); code(err) != domain.CodeNotFound {
		t.Fatalf("wrong token: %v", err)
	}
	f.fake.OutsideAdd(firmCal, Remote{Title: "Office closed", Start: f.at(24, 0), End: f.at(25, 0), AllDay: true}, "jordan@example-law.test")
	if err := f.sync.Pushed(f.ctx, l.ID, token); err != nil {
		t.Fatal(err)
	}
	// The notice only starts the pull; wait for it.
	f.sync.WaitPulls()
	if rows, _ := f.cal.ListEvents(f.ctx, f.riley, calendar.EventFilter{Origin: calendar.OriginExternal}); len(rows) != 1 || rows[0].Title != "Office closed" {
		t.Fatalf("firm outside event %+v", rows)
	}
	f.set(SettingPush, "false")
	if err := f.sync.Tick(f.ctx); err != nil {
		t.Fatal(err)
	}
	if l, _ := f.mem.Link(f.ctx, f.firm.ID); l.WatchID != "" || l.WatchTokenHash != "" {
		t.Fatalf("watch not stopped %+v", l)
	}
}

// CAL-08 (PRD 6.3 and 6.7): a user who isn't an admin links only a calendar of their
// own. Another person's calendar and the firm calendar are the admin's, and no outside
// calendar can be linked twice.
func TestCAL08UserLinksOnlyTheirOwnCalendar(t *testing.T) {
	f := newFixture(t)
	refused := []struct{ name, cal string }{
		{"Jordan's calendar", jordanCal},
		{"the firm calendar", firmCal},
		{"a calendar the provider says is Jordan's", "litigation@group.example-law.test"},
		{"a calendar the provider names no owner for", "unknown@group.example-law.test"},
	}
	f.fake.SetOwner("litigation@group.example-law.test", "jordan@example-law.test")
	for _, c := range refused {
		_, err := f.sync.SaveLink(f.ctx, f.riley, LinkInput{AccountID: f.acct.ID, OwnerUserID: f.riley.UserID, CalendarID: c.cal})
		if code(err) != domain.CodeForbidden {
			t.Fatalf("Riley linked %s: %v", c.name, err)
		}
	}
	if links, _ := f.sync.Links(f.ctx, f.jordan); len(links) != 1 || !links[0].Firm() {
		t.Fatalf("a refused link was saved: %+v", links)
	}
	// Her own address in any case, and a calendar the provider says is hers, are fine.
	if _, err := f.sync.SaveLink(f.ctx, f.riley, LinkInput{AccountID: f.acct.ID, OwnerUserID: f.riley.UserID, CalendarID: "Riley@Example-Law.test"}); err != nil {
		t.Fatal(err)
	}
	f.fake.SetOwner("riley-court@group.example-law.test", "riley@example-law.test")
	l, err := f.sync.SaveLink(f.ctx, f.riley, LinkInput{AccountID: f.acct.ID, OwnerUserID: f.riley.UserID, CalendarID: "riley-court@group.example-law.test"})
	if err != nil || l.ExternalCalendarID != "riley-court@group.example-law.test" {
		t.Fatalf("Riley's own second calendar: %+v %v", l, err)
	}
	// On Microsoft, a calendar in her own mailbox is hers and one in Jordan's isn't.
	ms, err := f.sync.SaveAccount(f.ctx, f.jordan, AccountInput{Provider: ProviderMicrosoft, TenantID: "tenant-synthetic", ClientID: "client-synthetic",
		Secret: "synthetic-client-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.sync.SaveLink(f.ctx, f.riley, LinkInput{AccountID: ms.ID, OwnerUserID: f.riley.UserID, CalendarID: "jordan@example-law.test/AAMkCourt"}); code(err) != domain.CodeForbidden {
		t.Fatalf("Riley linked a calendar in Jordan's mailbox: %v", err)
	}
	if _, err := f.sync.SaveLink(f.ctx, f.riley, LinkInput{AccountID: ms.ID, OwnerUserID: f.riley.UserID, CalendarID: "riley@example-law.test/AAMkCourt"}); err != nil {
		t.Fatalf("Riley's own Outlook calendar: %v", err)
	}
	// An admin may link anyone's calendar, but not the firm calendar a second time.
	if _, err := f.sync.SaveLink(f.ctx, f.jordan, LinkInput{AccountID: f.acct.ID, OwnerUserID: f.jordan.UserID, CalendarID: firmCal}); code(err) != domain.CodeValidation {
		t.Fatalf("the firm calendar linked again as Jordan's: %v", err)
	}
	if _, err := f.sync.SaveLink(f.ctx, f.jordan, LinkInput{AccountID: f.acct.ID, OwnerUserID: f.jordan.UserID, CalendarID: jordanCal}); err != nil {
		t.Fatal(err)
	}
}

// CAL-04 (PRD 6.2): once the pause ends, a waiting change the outside calendar keeps
// refusing doesn't hold up other events' writes or the pulls. After
// calendar.sync_retry_limit tries it is marked failed and the rest go out; Sync now on
// that calendar tries it again.
func TestCAL04RefusedCopyDoesNotBlockTheQueue(t *testing.T) {
	f := newFixture(t)
	f.set(SettingRetryLimit, "2")
	riley, err := f.sync.SaveLink(f.ctx, f.jordan, LinkInput{AccountID: f.acct.ID, OwnerUserID: f.riley.UserID})
	if err != nil {
		t.Fatal(err)
	}
	f.pull(riley)
	f.set(SettingPaused, "true")
	team := f.event(f.jordan, calendar.EventInput{Title: "Team meeting", Kind: calendar.KindClientMeeting, StartsAt: f.at(18, 15), EndsAt: f.at(18, 16),
		Attendees: []domain.ID{f.riley.UserID}})
	solo := f.event(f.jordan, calendar.EventInput{Title: "Jordan alone", Kind: calendar.KindClientMeeting, StartsAt: f.at(19, 15), EndsAt: f.at(19, 16)})
	f.fake.Refuse(rileyCal, calfake.Errorf("Forbidden: the calendar is no longer shared"))
	f.set(SettingPaused, "false")
	// A new event with no tie to Riley's calendar saves, and the queue goes out around
	// the refused copy.
	later := f.event(f.jordan, calendar.EventInput{Title: "After the pause", Kind: calendar.KindClientMeeting, StartsAt: f.at(20, 15), EndsAt: f.at(20, 16)})
	for _, e := range []calendar.Event{team, solo, later} {
		f.remote(firmCal, e)
	}
	waiting, _ := f.mem.Pending(f.ctx)
	if len(waiting) != 1 || waiting[0].EventID != team.ID || waiting[0].LinkID != riley.ID || waiting[0].Attempts != 1 ||
		!strings.Contains(waiting[0].LastError, "no longer shared") {
		t.Fatalf("waiting %+v", waiting)
	}
	// Pulls run, and the second refusal marks it failed.
	if err := f.sync.Tick(f.ctx); err != nil {
		t.Fatal(err)
	}
	if waiting, _ := f.mem.Pending(f.ctx); len(waiting) != 0 {
		t.Fatalf("still queued after the retry limit: %+v", waiting)
	}
	copies, _ := f.mem.Copies(f.ctx, team.ID)
	failed := 0
	for _, c := range copies {
		if c.LinkID == riley.ID && c.State == StateFailed && c.Attempts == 2 {
			failed++
		}
	}
	if failed != 1 {
		t.Fatalf("copies %+v", copies)
	}
	// A failed copy isn't tried again on its own, and other writes and syncs work.
	before := len(f.fake.Calls())
	if err := f.sync.Tick(f.ctx); err != nil {
		t.Fatal(err)
	}
	title := "Jordan alone, moved"
	if _, err := f.cal.UpdateEvent(f.ctx, f.jordan, solo.ID, calendar.EventPatch{Title: &title}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.sync.SyncNow(f.ctx, f.jordan, f.firm.ID); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.fake.Calls()[before:] {
		if c.Calendar == rileyCal && c.Op != "list" {
			t.Fatalf("the failed copy was tried again: %+v", c)
		}
	}
	if r := f.remote(firmCal, solo); r.Title != title {
		t.Fatal(r.Title)
	}
	var shown []string
	rows, err := f.audit.Rows(f.ctx, audit.RowQuery{Entity: "calendar_link", EntityID: riley.ID, Field: "failure"})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		shown = append(shown, row.NewValue)
	}
	if !strings.Contains(strings.Join(shown, "\n"), "gave up after 2 tries") {
		t.Fatalf("no audit row for the failed copy: %v", shown)
	}
	// Once the calendar is shared again, Sync now on it sends the failed change.
	f.fake.Refuse(rileyCal, nil)
	if _, err := f.sync.SyncNow(f.ctx, f.jordan, riley.ID); err != nil {
		t.Fatal(err)
	}
	if r := f.remote(rileyCal, team); r.Title != "Team meeting" {
		t.Fatal(r.Title)
	}
	copies, _ = f.mem.Copies(f.ctx, team.ID)
	for _, c := range copies {
		if c.State != StateSent || c.Attempts != 0 {
			t.Fatalf("copy after retry %+v", c)
		}
	}
}

// CAL-05 and CAL-07 (PRD 6.5): an outside change the engine can't pass on doesn't stop
// the pull. The firm calendar refuses to take back a deleted court date and Riley's
// calendar refuses a time change made on the firm calendar; each copy waits in the
// queue with its try counted, the outside event listed after them still comes in, and
// the sync token is saved. After calendar.sync_retry_limit tries both are marked failed,
// and Sync now sends them once the calendars take writes again.
func TestCAL05RefusedWriteDoesNotStopThePull(t *testing.T) {
	f := newFixture(t)
	f.set(SettingPaused, "false")
	f.set(SettingRetryLimit, "2")
	riley := f.link(LinkInput{AccountID: f.acct.ID, OwnerUserID: f.riley.UserID})
	court := f.event(f.jordan, calendar.EventInput{Title: "Trial setting", Kind: calendar.KindCourtDate, MatterID: f.matter.ID,
		StartsAt: f.at(20, 15), EndsAt: f.at(20, 16)})
	team := f.event(f.jordan, calendar.EventInput{Title: "Team meeting", Kind: calendar.KindClientMeeting, StartsAt: f.at(18, 15), EndsAt: f.at(18, 16),
		Attendees: []domain.ID{f.riley.UserID}})
	rc, rt := f.remote(firmCal, court), f.remote(firmCal, team)
	f.remote(rileyCal, team)
	if err := f.fake.OutsideDelete(firmCal, rc.ID, "riley@example-law.test"); err != nil {
		t.Fatal(err)
	}
	if err := f.fake.OutsideEdit(firmCal, rt.ID, "jordan@example-law.test", func(r *Remote) {
		r.Start, r.End = f.at(18, 17), f.at(18, 18)
	}); err != nil {
		t.Fatal(err)
	}
	lunch := f.fake.OutsideAdd(firmCal, Remote{Title: "Bar lunch", Start: f.at(22, 17), End: f.at(22, 18)}, "jordan@example-law.test")
	if lunch.ID < rc.ID || lunch.ID < rt.ID {
		t.Fatalf("the new event must come last in the list: %s %s %s", rc.ID, rt.ID, lunch.ID)
	}
	f.fake.Refuse(firmCal, calfake.Errorf("Forbidden: writes to this calendar are turned off"))
	f.fake.Refuse(rileyCal, calfake.Errorf("Forbidden: the calendar is no longer shared"))
	before, err := f.mem.Link(f.ctx, f.firm.ID)
	if err != nil {
		t.Fatal(err)
	}

	res := f.pull(f.firm)
	if res.Added != 1 || res.Changed != 1 || res.PutBack != 0 {
		t.Fatalf("pull %+v", res)
	}
	if row, err := f.cal.StoredEvent(f.ctx, team.ID); err != nil || !row.Start().Equal(f.at(18, 17)) {
		t.Fatalf("the time change didn't come in: %+v %v", row, err)
	}
	if _, err := f.cal.StoredEvent(f.ctx, court.ID); err != nil {
		t.Fatal("the court date left Togavsu")
	}
	if !contains(f.history(), "Added in Google Calendar by jordan@example-law.test") {
		t.Fatalf("the later outside event didn't come in: %v", f.history())
	}
	after, err := f.mem.Link(f.ctx, f.firm.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.SyncToken == before.SyncToken || !after.LastSyncAt.After(before.LastSyncAt.Add(-time.Nanosecond)) ||
		!strings.Contains(after.LastError, "writes to this calendar are turned off") {
		t.Fatalf("link after the pull %+v", after)
	}
	// The token was saved, so the next pull doesn't list the same changes again.
	if again := f.pull(f.firm); again != (PullResult{}) {
		t.Fatalf("the same changes came in again: %+v", again)
	}
	waiting, _ := f.mem.Pending(f.ctx)
	got := map[string]Copy{}
	for _, c := range waiting {
		got[string(c.EventID)+" "+string(c.LinkID)] = c
	}
	putBack, passOn := got[string(court.ID)+" "+string(f.firm.ID)], got[string(team.ID)+" "+string(riley.ID)]
	if len(waiting) != 2 || putBack.Pending != OpCreate || putBack.Attempts != 1 || passOn.Pending != OpUpdate || passOn.Attempts != 1 ||
		!strings.Contains(passOn.LastError, "no longer shared") {
		t.Fatalf("waiting %+v", waiting)
	}
	want := "A court date was deleted in Google Calendar. Togavsu kept it but couldn't put it back on that calendar yet."
	notes, err := f.cal.Notices(f.ctx, f.jordan)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, n := range notes {
		found = found || n.Body == want
	}
	if !found {
		t.Fatalf("notices %+v", notes)
	}

	// The next run tries both again; the second refusal marks them failed.
	if err := f.sync.Tick(f.ctx); err != nil {
		t.Fatal(err)
	}
	if waiting, _ := f.mem.Pending(f.ctx); len(waiting) != 0 {
		t.Fatalf("still queued after the retry limit: %+v", waiting)
	}
	for _, id := range []domain.ID{court.ID, team.ID} {
		copies, _ := f.mem.Copies(f.ctx, id)
		failed := 0
		for _, c := range copies {
			if c.State == StateFailed && c.Attempts == 2 {
				failed++
			}
		}
		if failed != 1 {
			t.Fatalf("copies of %s: %+v", id, copies)
		}
	}
	f.fake.Refuse(firmCal, nil)
	f.fake.Refuse(rileyCal, nil)
	for _, l := range []Link{f.firm, riley} {
		if _, err := f.sync.SyncNow(f.ctx, f.jordan, l.ID); err != nil {
			t.Fatal(err)
		}
	}
	if r := f.remote(firmCal, court); r.Title != "Trial setting" || r.ID == rc.ID {
		t.Fatalf("court date not put back: %+v", r)
	}
	if r := f.remote(rileyCal, team); !r.Start.Equal(f.at(18, 17)) {
		t.Fatalf("Riley's copy %+v", r)
	}
	if l, _ := f.mem.Link(f.ctx, f.firm.ID); l.LastError != "" {
		t.Fatalf("firm link error after Sync now: %q", l.LastError)
	}
}

// riley links Riley's own calendar and returns it.
func (f *fixture) rileyLink() Link {
	return f.link(LinkInput{AccountID: f.acct.ID, OwnerUserID: f.riley.UserID})
}

// forge adds an event on cal that carries id as its private Togavsu property, the way
// anyone who can write that calendar could.
func (f *fixture) forge(cal string, id domain.ID) Remote {
	f.t.Helper()
	f.clock.Add(time.Minute)
	r := f.fake.OutsideAdd(cal, Remote{Title: "Taken over", Location: "Elsewhere", Start: f.at(28, 9), End: f.at(28, 10)}, "riley@example-law.test")
	if err := f.fake.OutsideEdit(cal, r.ID, "riley@example-law.test", func(x *Remote) { x.TogavsuID = string(id) }); err != nil {
		f.t.Fatal(err)
	}
	r.TogavsuID = string(id)
	return r
}

// mapping lists each link's outside id for event's copies.
func (f *fixture) mapping(event domain.ID) map[domain.ID]string {
	f.t.Helper()
	copies, err := f.mem.Copies(f.ctx, event)
	if err != nil {
		f.t.Fatal(err)
	}
	out := map[domain.ID]string{}
	for _, c := range copies {
		out[c.LinkID] = c.ExternalID
	}
	return out
}

// same fails unless the fields an outside change can touch are as they were.
func (f *fixture) same(want calendar.Event) {
	f.t.Helper()
	got, err := f.cal.StoredEvent(f.ctx, want.ID)
	if err != nil {
		f.t.Fatalf("event %q is gone: %v", want.Title, err)
	}
	if got.Title != want.Title || got.Location != want.Location || got.StartsAt != want.StartsAt || got.EndsAt != want.EndsAt ||
		!got.UpdatedAt.Equal(want.UpdatedAt) {
		f.t.Fatalf("event changed from outside: %+v, want %+v", got.CalendarEvent, want.CalendarEvent)
	}
}

// An outside event on a user's calendar carrying the private Togavsu id of an event
// Togavsu doesn't send there, or whose copy there is another outside event, never
// reaches that event: it comes in as the user's own outside-only event, and deleting it
// deletes only that.
func TestForgedTogavsuIDOnUserCalendarCantReachTheEvent(t *testing.T) {
	cases := []struct {
		name  string
		riley bool
	}{
		{name: "event Riley doesn't attend"},
		{name: "event Riley attends", riley: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.link(LinkInput{AccountID: f.acct.ID, OwnerUserID: f.jordan.UserID})
			riley := f.rileyLink()
			matter := f.matter.ID
			people := []domain.ID{f.jordan.UserID}
			if tc.riley {
				people = append(people, f.riley.UserID)
			}
			e := f.event(f.jordan, calendar.EventInput{Title: "Guardianship meeting", Kind: calendar.KindClientMeeting, MatterID: matter,
				StartsAt: f.at(23, 15), EndsAt: f.at(23, 16), Location: "Conference room", Attendees: people})
			before := f.mapping(e.ID)
			if _, mine := before[riley.ID]; mine != tc.riley {
				t.Fatalf("Riley's calendar holds a copy: %v, want %v", mine, tc.riley)
			}
			// The id is read from the copy on the shared firm calendar.
			id := f.remote(firmCal, e).TogavsuID
			forged := f.forge(rileyCal, domain.ID(id))
			calls := len(f.fake.Calls())
			res := f.pull(riley)
			if res.Added != 1 || res.Changed != 0 {
				t.Fatalf("pull %+v", res)
			}
			f.same(e)
			if got := f.mapping(e.ID); len(got) != len(before) || got[riley.ID] != before[riley.ID] || got[f.firm.ID] != before[f.firm.ID] {
				t.Fatalf("copies %v, want %v", got, before)
			}
			for _, c := range f.fake.Calls()[calls:] {
				if c.Op != "list" {
					t.Fatalf("the pull wrote %s to %s", c.Op, c.Calendar)
				}
			}
			mine, err := f.cal.ListEvents(f.ctx, f.riley, calendar.EventFilter{Origin: calendar.OriginExternal})
			if err != nil || len(mine) != 1 || mine[0].Title != "Taken over" || mine[0].ExternalOwner != f.riley.UserID {
				t.Fatalf("Riley's outside events %+v %v", mine, err)
			}
			if err := f.fake.OutsideDelete(rileyCal, forged.ID, "riley@example-law.test"); err != nil {
				t.Fatal(err)
			}
			if res := f.pull(riley); res.Removed != 1 {
				t.Fatalf("pull after delete %+v", res)
			}
			f.same(e)
			if got := f.mapping(e.ID); len(got) != len(before) {
				t.Fatalf("copies after delete %v, want %v", got, before)
			}
			if gone, _ := f.sync.DeletedEvents(f.ctx, f.jordan); len(gone) != 0 {
				t.Fatalf("deleted events %+v", gone)
			}
			if mine, _ := f.cal.ListEvents(f.ctx, f.riley, calendar.EventFilter{Origin: calendar.OriginExternal}); len(mine) != 0 {
				t.Fatalf("Riley's outside event stayed: %+v", mine)
			}
		})
	}
}

// An outside event carrying the Togavsu id of an event whose copy on that calendar is
// another outside event doesn't repoint the copy: changes to the real copy still come
// in, and the second event changes nothing.
func TestForgedTogavsuIDDoesNotRepointACopy(t *testing.T) {
	f := newFixture(t)
	riley := f.rileyLink()
	e := f.event(f.jordan, calendar.EventInput{Title: "Client meeting", Kind: calendar.KindClientMeeting, MatterID: f.matter.ID,
		StartsAt: f.at(23, 15), EndsAt: f.at(23, 16), Location: "Conference room", Attendees: []domain.ID{f.jordan.UserID, f.riley.UserID}})
	real := f.remote(rileyCal, e)
	before := f.mapping(e.ID)
	if before[riley.ID] != real.ID {
		t.Fatalf("copies %v", before)
	}
	f.forge(rileyCal, e.ID)
	if res := f.pull(riley); res.Added != 1 || res.Changed != 0 {
		t.Fatalf("pull %+v", res)
	}
	f.same(e)
	if got := f.mapping(e.ID); got[riley.ID] != real.ID || got[f.firm.ID] != before[f.firm.ID] {
		t.Fatalf("copies %v, want %v", got, before)
	}
	f.clock.Add(time.Minute)
	moved := f.at(24, 14)
	if err := f.fake.OutsideEdit(rileyCal, real.ID, "riley@example-law.test", func(x *Remote) { x.Start, x.End = moved, moved.Add(time.Hour) }); err != nil {
		t.Fatal(err)
	}
	if res := f.pull(riley); res.Changed != 1 {
		t.Fatalf("pull after the real copy moved %+v", res)
	}
	if got, _ := f.cal.StoredEvent(f.ctx, e.ID); !got.Start().Equal(moved) {
		t.Fatalf("event at %v, want %v", got.Start(), moved)
	}
}

// A calendar Togavsu sends an event to takes back its own copy by the private id when
// the copy's mapping is missing, so its changes still come in.
func TestTogavsuIDAdoptsTheCopyOnItsOwnCalendar(t *testing.T) {
	f := newFixture(t)
	riley := f.rileyLink()
	e := f.event(f.jordan, calendar.EventInput{Title: "Client meeting", Kind: calendar.KindClientMeeting, MatterID: f.matter.ID,
		StartsAt: f.at(23, 15), EndsAt: f.at(23, 16), Attendees: []domain.ID{f.jordan.UserID, f.riley.UserID}})
	r := f.remote(rileyCal, e)
	copies, _ := f.mem.Copies(f.ctx, e.ID)
	for _, c := range copies {
		if c.LinkID == riley.ID {
			if err := f.mem.DeleteCopy(f.ctx, c.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.clock.Add(time.Minute)
	moved := f.at(24, 14)
	if err := f.fake.OutsideEdit(rileyCal, r.ID, "riley@example-law.test", func(x *Remote) { x.Start, x.End = moved, moved.Add(time.Hour) }); err != nil {
		t.Fatal(err)
	}
	if res := f.pull(riley); res.Changed != 1 || res.Added != 0 {
		t.Fatalf("pull %+v", res)
	}
	if got, _ := f.cal.StoredEvent(f.ctx, e.ID); !got.Start().Equal(moved) {
		t.Fatalf("event at %v, want %v", got.Start(), moved)
	}
	if got := f.mapping(e.ID); got[riley.ID] != r.ID {
		t.Fatalf("copies %v", got)
	}
}

type beforePatchProvider struct {
	Provider
	beforePatch func()
}

func (p beforePatchProvider) Patch(ctx context.Context, calendarID, eventID string, pay Payload) (Remote, error) {
	p.beforePatch()
	return p.Provider.Patch(ctx, calendarID, eventID, pay)
}

func TestBusyRefreshReconcilesAnOutsideEditBeforeRetry(t *testing.T) {
	f := newFixture(t)
	moved := f.at(15, 16)
	var previous Remote
	edited := false
	f.provider = beforePatchProvider{Provider: f.fake, beforePatch: func() {
		if previous.ID == "" || edited {
			return
		}
		edited = true
		f.clock.Add(time.Minute)
		if err := f.fake.OutsideEdit(firmCal, previous.ID, "riley@example-law.test", func(r *Remote) {
			r.Start, r.End = moved, moved.Add(time.Hour)
		}); err != nil {
			t.Fatal(err)
		}
	}}
	f.sync.Forget(f.acct.ID)
	f.set(SettingDetail, DetailBusy)
	event := f.hearing("Calendar upgrade hearing")
	f.pull(f.firm)
	previous = f.remote(firmCal, event)
	f.set(SettingDetail, DetailTitle)
	f.pull(f.firm)
	if remote := f.remote(firmCal, event); !edited || remote.Title != calendar.BusyTitle || !remote.Start.Equal(moved) {
		t.Fatalf("refresh overwrote a concurrent edit: %+v", remote)
	}
	copies, err := f.mem.Copies(f.ctx, event.ID)
	if err != nil || len(copies) != 1 || copies[0].ETag != previous.ETag || copies[0].Attempts != 0 {
		t.Fatalf("conflict should leave the reconciled version and retry count intact: %+v %v", copies, err)
	}

	f.pull(f.firm)
	stored, err := f.cal.StoredEvent(f.ctx, event.ID)
	if err != nil || !stored.Start().Equal(moved) || stored.Title != event.Title {
		t.Fatalf("next pull did not reconcile the outside edit: %+v %v", stored, err)
	}
	if remote := f.remote(firmCal, event); remote.ID != previous.ID || remote.Title != event.Title || !remote.Start.Equal(moved) {
		t.Fatalf("refresh after reconciliation: %+v", remote)
	}
}

func TestQueuedCalendarUpdateResumesWhenOwnerReactivated(t *testing.T) {
	f := newFixture(t)
	f.link(LinkInput{AccountID: f.acct.ID, OwnerUserID: f.riley.UserID})
	f.set(SettingDetail, DetailFull)
	event := f.event(f.jordan, calendar.EventInput{Title: "Motion hearing", Kind: calendar.KindCourtDate, MatterID: f.matter.ID,
		StartsAt: f.at(23, 15), EndsAt: f.at(23, 16), Attendees: []domain.ID{f.riley.UserID}})
	previous := f.remote(rileyCal, event)
	f.set(SettingPaused, "true")
	title := "Queued hearing update"
	if _, err := f.cal.UpdateEvent(f.ctx, f.jordan, event.ID, calendar.EventPatch{Title: &title}); err != nil {
		t.Fatal(err)
	}
	user, err := f.pm.User(f.ctx, f.riley.UserID)
	if err != nil {
		t.Fatal(err)
	}
	user.Active = false
	if err := f.pm.PutUser(f.ctx, user); err != nil {
		t.Fatal(err)
	}
	f.set(SettingPaused, "false")
	if err := f.sync.Flush(f.ctx); err != nil {
		t.Fatal(err)
	}
	title = "Hearing changed while the attendee was inactive"
	if _, err := f.cal.UpdateEvent(f.ctx, f.jordan, event.ID, calendar.EventPatch{Title: &title}); err != nil {
		t.Fatal(err)
	}
	if remote := f.remote(rileyCal, event); remote.ETag != previous.ETag {
		t.Fatalf("edit changed the inactive owner's copy: %+v", remote)
	}
	user.Active = true
	if err := f.pm.PutUser(f.ctx, user); err != nil {
		t.Fatal(err)
	}
	if err := f.sync.Flush(f.ctx); err != nil {
		t.Fatal(err)
	}
	if remote := f.remote(rileyCal, event); remote.ID != previous.ID || remote.Title != title {
		t.Fatalf("queued update did not resume for the reactivated owner: %+v", remote)
	}
}

func TestBusyRefreshKeepsAnEditQueuedDuringProviderPatch(t *testing.T) {
	for _, refused := range []bool{false, true} {
		name := "success"
		if refused {
			name = "refused"
		}
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.set(SettingDetail, DetailBusy)
			event := f.hearing("Original hearing title")
			f.pull(f.firm)
			title := "New title while paused"
			moved := event.Start().Add(time.Hour)
			end := event.End().Add(time.Hour)
			f.set(SettingDetail, DetailTitle)
			f.provider = beforePatchProvider{Provider: f.fake, beforePatch: func() {
				f.set(SettingPaused, "true")
				if _, err := f.cal.UpdateEvent(f.ctx, f.jordan, event.ID, calendar.EventPatch{Title: &title, StartsAt: &moved, EndsAt: &end}); err != nil {
					t.Fatal(err)
				}
				if refused {
					f.fake.FailNext("patch", calfake.Errorf("provider refused refresh"))
				}
			}}
			f.sync.Forget(f.acct.ID)
			f.pull(f.firm)
			pending, err := f.mem.Pending(f.ctx)
			if err != nil || len(pending) != 1 || pending[0].Pending != OpUpdate || pending[0].Attempts != 0 {
				t.Fatalf("paused update disappeared during refresh: %+v %v", pending, err)
			}
			f.provider = nil
			f.sync.Forget(f.acct.ID)
			f.pull(f.firm)
			pending, err = f.mem.Pending(f.ctx)
			stored, getErr := f.cal.StoredEvent(f.ctx, event.ID)
			if err != nil || len(pending) != 1 || getErr != nil || !stored.Start().Equal(moved) {
				t.Fatalf("pull while paused reverted the edit: pending=%+v event=%+v errors=%v, %v", pending, stored, err, getErr)
			}
			f.set(SettingPaused, "false")
			if err := f.sync.Flush(f.ctx); err != nil {
				t.Fatal(err)
			}
			if remote := f.remote(firmCal, event); remote.Title != title || !remote.Start.Equal(moved) {
				t.Fatalf("queued title did not reach outside calendar: %+v", remote)
			}
		})
	}
}
