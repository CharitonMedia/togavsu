package calsync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

// AccountInput connects or changes one provider account (PRD 6.3). Secret is the
// Google service account key (JSON) or the Microsoft client secret; empty keeps the
// stored one.
type AccountInput struct {
	Provider       string
	Label          string
	Secret         string
	DelegatedAdmin string
	TenantID       string
	ClientID       string
}

// LinkInput links one outside calendar to the firm (zero OwnerUserID) or a user.
// An empty CalendarID is the user's own primary calendar at their Togavsu email, which
// works with domain-wide delegation or Microsoft application access.
type LinkInput struct {
	AccountID   domain.ID
	OwnerUserID domain.ID
	CalendarID  string
}

func admin(p domain.Principal) error {
	if p.Source == domain.SourceSystem || p.HasRole(domain.RoleAdmin) {
		return nil
	}
	if p.UserID.IsZero() {
		return domain.Unauthenticated("sign in")
	}
	return domain.Forbidden("only an admin can change connected calendars")
}

// staff is any firm user who may use the calendar: admin, attorney or staff.
func staff(p domain.Principal) error {
	if p.Source == domain.SourceSystem {
		return nil
	}
	if p.UserID.IsZero() {
		return domain.Unauthenticated("sign in")
	}
	if p.HasRole(domain.RoleAdmin) || p.HasRole(domain.RoleAttorney) || p.HasRole(domain.RoleStaff) {
		return nil
	}
	return domain.Forbidden("calendar access denied")
}

// Accounts lists the connected accounts. Admins only.
func (e *Engine) Accounts(ctx context.Context, p domain.Principal) ([]Account, error) {
	if err := admin(p); err != nil {
		return nil, err
	}
	return e.d.Store.Accounts(ctx)
}

// SaveAccount connects a Google or Microsoft account, or changes the one already
// connected for that provider. The credential goes into the sealed settings store; the
// row keeps only the name of that setting.
func (e *Engine) SaveAccount(ctx context.Context, p domain.Principal, in AccountInput) (Account, error) {
	if err := admin(p); err != nil {
		return Account{}, err
	}
	in.Provider, in.Label = strings.TrimSpace(in.Provider), strings.TrimSpace(in.Label)
	in.DelegatedAdmin, in.TenantID, in.ClientID = strings.TrimSpace(in.DelegatedAdmin), strings.TrimSpace(in.TenantID), strings.TrimSpace(in.ClientID)
	var ref string
	switch in.Provider {
	case ProviderGoogle:
		ref = SecretGoogle
	case ProviderMicrosoft:
		ref = SecretMicrosoft
	default:
		return Account{}, domain.Invalid("provider", "pick Google or Microsoft 365")
	}
	accounts, err := e.d.Store.Accounts(ctx)
	if err != nil {
		return Account{}, err
	}
	var a Account
	for _, have := range accounts {
		if have.Provider == in.Provider {
			a = have
		}
	}
	if a.ID.IsZero() {
		if a.ID, err = e.d.IDs(); err != nil {
			return Account{}, err
		}
		a.Provider, a.CreatedAt, a.Status = in.Provider, e.now(), StatusNew
	}
	a.SecretRef = ref
	if in.Label == "" {
		in.Label = ProviderLabel(in.Provider)
	}
	a.Label = in.Label
	switch in.Provider {
	case ProviderGoogle:
		if in.DelegatedAdmin != "" {
			if _, err := mail.ParseAddress(in.DelegatedAdmin); err != nil {
				return Account{}, domain.Invalid("delegated_admin", "enter the Workspace admin's email address, or leave it blank")
			}
		}
		a.DelegatedAdmin = in.DelegatedAdmin
		if in.Secret != "" {
			var key struct {
				Type        string `json:"type"`
				ClientEmail string `json:"client_email"`
			}
			if err := json.Unmarshal([]byte(in.Secret), &key); err != nil || key.ClientEmail == "" {
				return Account{}, domain.Invalid("secret", "paste the whole JSON key file Google gave you for the service account")
			}
			a.Settings.ServiceAccountEmail = key.ClientEmail
		}
	case ProviderMicrosoft:
		if in.TenantID == "" {
			return Account{}, domain.Invalid("tenant_id", "enter the tenant id from the Entra app registration")
		}
		if in.ClientID == "" {
			return Account{}, domain.Invalid("client_id", "enter the client id from the Entra app registration")
		}
		a.Settings.TenantID, a.Settings.ClientID = in.TenantID, in.ClientID
	}
	stored, err := e.d.Settings.Get(ctx, ref)
	if err != nil {
		return Account{}, err
	}
	if in.Secret == "" && stored == "" {
		return Account{}, domain.Invalid("secret", "enter the "+secretName(in.Provider))
	}
	err = e.d.Audit.Atomic(ctx, func(ctx context.Context) error {
		if in.Secret != "" {
			if _, err := e.d.Settings.Set(ctx, ref, in.Secret, p); err != nil {
				return err
			}
		}
		a.Status, a.LastError = StatusNew, ""
		if err := e.d.Store.PutAccount(ctx, a); err != nil {
			return err
		}
		_, err := e.d.Audit.Record(ctx, p, audit.Change{Entity: "calendar_account", EntityID: a.ID, Field: "saved", New: ProviderLabel(a.Provider)})
		return err
	})
	if err != nil {
		return Account{}, err
	}
	e.Forget(a.ID)
	return a, nil
}

func secretName(provider string) string {
	if provider == ProviderGoogle {
		return "service account key"
	}
	return "client secret"
}

// DeleteAccount disconnects an account and every calendar linked through it. The stored
// credential is cleared.
func (e *Engine) DeleteAccount(ctx context.Context, p domain.Principal, id domain.ID) error {
	if err := admin(p); err != nil {
		return err
	}
	a, err := e.d.Store.Account(ctx, id)
	if err != nil {
		return missing(err, "calendar account")
	}
	links, err := e.d.Store.Links(ctx)
	if err != nil {
		return err
	}
	for _, l := range links {
		if l.AccountID == id {
			if err := e.DeleteLink(ctx, p, l.ID); err != nil {
				return err
			}
		}
	}
	err = e.d.Audit.Atomic(ctx, func(ctx context.Context) error {
		if _, err := e.d.Settings.Reset(ctx, a.SecretRef, p); err != nil {
			return err
		}
		if err := e.d.Store.DeleteAccount(ctx, id); err != nil {
			return err
		}
		_, err := e.d.Audit.Record(ctx, p, audit.Change{Entity: "calendar_account", EntityID: id, Field: "deleted", Old: ProviderLabel(a.Provider)})
		return err
	})
	e.Forget(id)
	return err
}

func missing(err error, what string) error {
	if errors.Is(err, repository.ErrNotFound) {
		return domain.NotFound(what)
	}
	return err
}

// canManageLink reports whether p may set or change the link owned by owner: an admin
// for any, a user for their own when calendar.sync_users_choose is on.
func (e *Engine) canManageLink(ctx context.Context, p domain.Principal, owner domain.ID) error {
	if admin(p) == nil {
		return nil
	}
	if err := staff(p); err != nil {
		return err
	}
	if owner.IsZero() || owner != p.UserID {
		return domain.Forbidden("only an admin can change another person's calendar or the firm calendar")
	}
	choose, err := e.flag(ctx, SettingUsersChoose)
	if err != nil {
		return err
	}
	if !choose {
		return domain.Forbidden("an admin sets your connected calendar; ask an admin to change it")
	}
	return nil
}

// Links lists linked calendars: every one for an admin, the user's own for anyone else.
func (e *Engine) Links(ctx context.Context, p domain.Principal) ([]Link, error) {
	if err := staff(p); err != nil {
		return nil, err
	}
	all, err := e.d.Store.Links(ctx)
	if err != nil {
		return nil, err
	}
	if admin(p) == nil {
		return all, nil
	}
	var out []Link
	for _, l := range all {
		if l.OwnerUserID == p.UserID {
			out = append(out, l)
		}
	}
	return out, nil
}

// LinkFor reads one link the caller may see.
func (e *Engine) LinkFor(ctx context.Context, p domain.Principal, id domain.ID) (Link, error) {
	if err := staff(p); err != nil {
		return Link{}, err
	}
	l, err := e.d.Store.Link(ctx, id)
	if err != nil {
		return Link{}, missing(err, "linked calendar")
	}
	if admin(p) != nil && l.OwnerUserID != p.UserID {
		return Link{}, domain.NotFound("linked calendar")
	}
	return l, nil
}

// SaveLink links an outside calendar to the firm or a user, replacing the one they had.
func (e *Engine) SaveLink(ctx context.Context, p domain.Principal, in LinkInput) (Link, error) {
	if err := e.canManageLink(ctx, p, in.OwnerUserID); err != nil {
		return Link{}, err
	}
	a, err := e.d.Store.Account(ctx, in.AccountID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return Link{}, domain.Invalid("account_id", "pick a connected account")
		}
		return Link{}, err
	}
	in.CalendarID = strings.TrimSpace(in.CalendarID)
	var owner domain.User
	if !in.OwnerUserID.IsZero() {
		owner, err = e.d.Users.Get(ctx, in.OwnerUserID)
		if err != nil || !owner.Active {
			return Link{}, domain.Invalid("owner_user_id", "pick an active user")
		}
		if in.CalendarID == "" && (a.Provider == ProviderMicrosoft || a.DelegatedAdmin != "") {
			in.CalendarID = owner.Email
		}
	}
	if in.CalendarID == "" {
		return Link{}, domain.Invalid("calendar_id", "enter the outside calendar's id, such as its email address")
	}
	if admin(p) != nil {
		// A user who isn't an admin links only a calendar of their own (PRD 6.3 and
		// 6.7); anyone else's, the firm calendar included, is the admin's to link.
		own, err := e.ownCalendar(ctx, a, owner.Email, in.CalendarID)
		if err != nil {
			return Link{}, domain.Conflict("Togavsu couldn't check whose calendar that is: " + plainError(err))
		}
		if !own {
			return Link{}, domain.Forbidden("you can link only your own calendar. Leave the calendar blank to use yours, or ask an admin")
		}
	}
	links, err := e.d.Store.Links(ctx)
	if err != nil {
		return Link{}, err
	}
	for _, l := range links {
		if l.OwnerUserID != in.OwnerUserID && l.AccountID == in.AccountID && strings.EqualFold(l.ExternalCalendarID, in.CalendarID) {
			// Two links on one outside calendar would copy each event into it twice and
			// let one side's busy copies overwrite the other's titles.
			return Link{}, domain.Invalid("calendar_id", "that calendar is already linked to someone else or to the firm calendar. Unlink it there first")
		}
	}
	for _, l := range links {
		if l.OwnerUserID == in.OwnerUserID {
			if l.AccountID == in.AccountID && l.ExternalCalendarID == in.CalendarID {
				return l, nil
			}
			if err := e.DeleteLink(ctx, p, l.ID); err != nil {
				return Link{}, err
			}
		}
	}
	id, err := e.d.IDs()
	if err != nil {
		return Link{}, err
	}
	l := Link{ID: id, AccountID: a.ID, OwnerUserID: in.OwnerUserID, ExternalCalendarID: in.CalendarID, CreatedAt: e.now()}
	err = e.d.Audit.Atomic(ctx, func(ctx context.Context) error {
		if err := e.d.Store.PutLink(ctx, l); err != nil {
			return err
		}
		_, err := e.d.Audit.Record(ctx, p, audit.Change{Entity: "calendar_link", EntityID: l.ID, Field: "linked", New: ProviderLabel(a.Provider) + " " + l.ExternalCalendarID})
		return err
	})
	return l, err
}

// ownCalendar reports whether calendar belongs to the user with email: their primary
// calendar at that email, a Microsoft calendar in their own mailbox ("email/calendar
// id"), or one the provider names them the owner of.
func (e *Engine) ownCalendar(ctx context.Context, a Account, email, calendar string) (bool, error) {
	email = strings.TrimSpace(email)
	if email == "" {
		return false, nil
	}
	if strings.EqualFold(calendar, email) {
		return true, nil
	}
	if a.Provider == ProviderMicrosoft {
		if mailbox, _, ok := strings.Cut(calendar, "/"); ok && strings.EqualFold(mailbox, email) {
			return true, nil
		}
	}
	p, err := e.provider(ctx, a)
	if err != nil {
		return false, err
	}
	r, ok := p.(OwnerReader)
	if !ok {
		return false, nil
	}
	got, err := r.CalendarOwner(ctx, calendar)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return strings.EqualFold(strings.TrimSpace(got), email), nil
}

// DeleteLink unlinks a calendar. Its push registration stops; the outside events stay
// where they are.
func (e *Engine) DeleteLink(ctx context.Context, p domain.Principal, id domain.ID) error {
	l, err := e.d.Store.Link(ctx, id)
	if err != nil {
		return missing(err, "linked calendar")
	}
	if err := e.canManageLink(ctx, p, l.OwnerUserID); err != nil {
		return err
	}
	if l.WatchID != "" {
		if lk, err := e.open(ctx, l); err == nil {
			_ = lk.provider.StopWatch(ctx, l.ExternalCalendarID, Watch{ID: l.WatchID, ResourceID: l.WatchResource, Expires: l.WatchExpires})
		}
	}
	return e.d.Audit.Atomic(ctx, func(ctx context.Context) error {
		if err := e.d.Store.DeleteLink(ctx, id); err != nil {
			return err
		}
		_, err := e.d.Audit.Record(ctx, p, audit.Change{Entity: "calendar_link", EntityID: id, Field: "unlinked", Old: l.ExternalCalendarID})
		return err
	})
}

// SyncNow pulls one linked calendar the caller may see.
func (e *Engine) SyncNow(ctx context.Context, p domain.Principal, id domain.ID) (PullResult, error) {
	if _, err := e.LinkFor(ctx, p, id); err != nil {
		return PullResult{}, err
	}
	// Changes this calendar refused until they were marked failed get fresh tries, and
	// every waiting change goes out first, in the order they were made.
	if err := e.retryFailed(detached(ctx), id); err != nil {
		return PullResult{}, err
	}
	if err := e.Flush(detached(ctx)); err != nil {
		return PullResult{}, domain.Conflict("the changes waiting to be sent couldn't be sent: " + plainError(err))
	}
	res, err := e.SyncLink(ctx, id)
	if err != nil {
		return res, domain.Conflict("the outside calendar didn't answer as expected: " + plainError(err))
	}
	return res, nil
}

// TestResult is what the Test button shows.
type TestResult struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

// TestLink checks one linked calendar (PRD 6.3): it reads one event, then writes and
// deletes one test event, and says what happened in plain words. Its account's status
// follows the result.
func (e *Engine) TestLink(ctx context.Context, p domain.Principal, id domain.ID) (TestResult, error) {
	l, err := e.LinkFor(ctx, p, id)
	if err != nil {
		return TestResult{}, err
	}
	res := e.test(ctx, l)
	if a, err := e.d.Store.Account(ctx, l.AccountID); err == nil {
		a.Status, a.LastError = StatusOK, ""
		if !res.OK {
			a.Status, a.LastError = StatusError, res.Message
		}
		if err := e.d.Store.PutAccount(ctx, a); err != nil {
			return TestResult{}, err
		}
	}
	field := "test"
	if !res.OK {
		field = "failure"
	}
	return res, e.auditNote(ctx, auditNote{link: l.ID, field: field, text: res.Message})
}

func (e *Engine) test(ctx context.Context, l Link) TestResult {
	fail := func(what string, err error) TestResult {
		return TestResult{Message: fmt.Sprintf("%s failed: %s", what, plainError(err))}
	}
	lk, err := e.open(ctx, l)
	if err != nil {
		return fail("Signing in", err)
	}
	cal := l.ExternalCalendarID
	if t, ok := lk.provider.(Tester); ok {
		// The client's own test reads one event, writes one test event and deletes it.
		msg, err := t.Test(ctx, cal)
		if err != nil {
			if msg == "" {
				msg = plainError(err)
			}
			return TestResult{Message: lk.label() + ": " + msg}
		}
		return TestResult{OK: true, Message: lk.label() + ": " + msg}
	}
	if err := lk.provider.TestConnection(ctx, cal); err != nil {
		return fail("Reaching the calendar", err)
	}
	win, err := e.window(ctx)
	if err != nil {
		return fail("Reading the settings", err)
	}
	ch, err := lk.provider.ListChanges(ctx, cal, "", win)
	if err != nil {
		return fail("Reading an event", err)
	}
	read := "There were no events to read"
	if len(ch.Events) > 0 {
		if _, err := lk.provider.Get(ctx, cal, ch.Events[0].ID); err != nil {
			return fail("Reading an event", err)
		}
		read = "Read one event"
	}
	start := e.now()
	r, err := lk.provider.Insert(ctx, cal, Payload{Title: "Togavsu test event", Start: start, End: start, Busy: true})
	if err != nil {
		return fail("Writing a test event", err)
	}
	if err := lk.provider.Delete(ctx, cal, r.ID); err != nil {
		return fail("Deleting the test event", err)
	}
	return TestResult{OK: true, Message: fmt.Sprintf("%s works. %s, then wrote and deleted a test event.", lk.label(), read)}
}

// LinkEvent turns an external event into an ordinary Togavsu event on a matter (PRD 6.5
// Linking); it then goes out with its Togavsu id under calendar.sync_detail.
func (e *Engine) LinkEvent(ctx context.Context, p domain.Principal, id, matter domain.ID, kind string) (calendar.Event, error) {
	if err := staff(p); err != nil {
		return calendar.Event{}, err
	}
	return e.cal.LinkExternal(ctx, p, id, matter, kind)
}

// DeletedEvents lists events deleted from an outside calendar that the caller may see
// and restore.
func (e *Engine) DeletedEvents(ctx context.Context, p domain.Principal) ([]Deleted, error) {
	if err := staff(p); err != nil {
		return nil, err
	}
	rows, err := e.d.Store.DeletedEvents(ctx)
	if err != nil {
		return nil, err
	}
	var out []Deleted
	for _, d := range rows {
		if e.canRestore(ctx, p, d.Event) == nil {
			out = append(out, d)
		}
	}
	return out, nil
}

// canRestore applies the calendar write rule and the busy-only owner rule to a deleted event.
func (e *Engine) canRestore(ctx context.Context, p domain.Principal, row calendar.Event) error {
	if row.BusyOnly && row.ExternalOwner != p.UserID && p.Source != domain.SourceSystem {
		return domain.NotFound("deleted event")
	}
	dec, err := e.d.Policy.Authorize(ctx, p, domain.ResourceRef{Resource: domain.ResCalendar, Action: domain.ActionWrite, MatterID: row.MatterID})
	if err != nil {
		return err
	}
	if !dec.Allow {
		return domain.NotFound("deleted event")
	}
	return nil
}

// RestoreDeleted brings back an event deleted from an outside calendar, under its own
// id, and sends it out again. The write that restores it also drops it from the
// deleted list (PushCreate), so a failure leaves both as they were.
func (e *Engine) RestoreDeleted(ctx context.Context, p domain.Principal, id domain.ID) (calendar.Event, error) {
	if err := staff(p); err != nil {
		return calendar.Event{}, err
	}
	d, err := e.d.Store.DeletedEvent(ctx, id)
	if err != nil {
		return calendar.Event{}, missing(err, "deleted event")
	}
	if err := e.canRestore(ctx, p, d.Event); err != nil {
		return calendar.Event{}, err
	}
	return e.cal.RestoreEvent(ctx, p, d.Event)
}

// DeletedEvent reads one deleted event the caller may restore.
func (e *Engine) DeletedEvent(ctx context.Context, p domain.Principal, id domain.ID) (Deleted, error) {
	if err := staff(p); err != nil {
		return Deleted{}, err
	}
	d, err := e.d.Store.DeletedEvent(ctx, id)
	if err != nil {
		return Deleted{}, missing(err, "deleted event")
	}
	return d, e.canRestore(ctx, p, d.Event)
}
