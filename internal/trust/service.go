package trust

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"io/fs"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Migrations returns the trust migrations (range 400-499, 2390 in the carry-over
// lane for the rebuild's balance checks, 2620 for entry_type reversal,
// and 2621 for the spendable balance day). core.Migrate applies them
// after db.Embedded() and billing's, with owner core. Bank import and matching (range
// 2290-2299, PRD batch 3 section 7.9) and sign-off (2300-2309, sections 7.7 and 7.8)
// ship in internal/db/migrations, because trust_matches and
// trust_reconciliation_signoffs are sealed (ledgerseal.Tables) and every program that
// seals the ledgers applies db.Embedded().
// ponytail: ceiling: the migration ships from this package, so a tool that applies only
// db.Embedded() gets no trust tables. Upgrade path: move the file into
// internal/db/migrations unchanged (same version and checksum) and return none here.
// Trigger: a second program applies the schema without importing internal/core.
func Migrations() ([]db.Migration, error) {
	sub, err := fs.Sub(migrationFS, "migrations")
	if err != nil {
		return nil, err
	}
	return db.LoadFS(sub)
}

// Practice is the part of the practice store trust reads. practice.Memory and
// practice.Durable satisfy it. These reads do not check access; the service does.
type Practice interface {
	Matter(ctx context.Context, id domain.ID) (domain.Matter, error)
	Contact(ctx context.Context, id domain.ID) (domain.Contact, error)
	Parties(matter, contact domain.ID) []domain.MatterParty
	Emails(contact domain.ID) []domain.ContactEmail
}

// Users resolves admins and the responsible attorney for flags and notifications.
type Users interface {
	Get(ctx context.Context, id domain.ID) (domain.User, error)
	List(ctx context.Context, filter repository.Filter) (repository.Page[domain.User], error)
}

// Publisher receives commit events. It may be nil.
type Publisher interface {
	Publish(ctx context.Context, events []Event) error
}

// Deps wires the service. DB must be the same pool the audit service writes through so
// a trust write and its audit rows commit together.
type Deps struct {
	DB       *sql.DB
	Audit    *audit.Service
	Settings *settings.Registry
	Practice Practice
	Users    Users
	Matters  domain.MatterReader
	Events   Publisher
	// BalanceSink runs under the trust write lock with the transaction in ctx.
	// Rollover writes the cache and sink together so a failed owner can retry.
	// Posts and rebuilds push in a fresh transaction after commit, re-reading
	// the latest row under the lock. RebuildBalances repushes every row.
	BalanceSink func(ctx context.Context, row domain.TrustBalance) error
	Now         func() time.Time
}

// Service is the trust application service.
type Service struct {
	rolloverMu                sync.Mutex
	checkedZone               string
	checkedFrom, checkedUntil time.Time

	db       *sql.DB
	audit    *audit.Service
	settings *settings.Registry
	practice Practice
	users    Users
	policy   domain.Policy
	events   Publisher
	sink     func(context.Context, domain.TrustBalance) error
	now      func() time.Time
	newID    func() (domain.ID, error)
	// uploadKey seals statement files waiting on the Import page (bankupload.go). It is
	// made at start and kept only in memory.
	uploadKey []byte
	// DeclaredKind and EmailWanted are CORE-03 hooks the core sets after modules and
	// dashboard prefs are up. Nil skips the check (DeclaredKind) or email (EmailWanted).
	DeclaredKind DeclaredModuleKind
	EmailWanted  NotificationEmailWanted
	// NoticeWanted reads a user's tick for one of trust's own kinds and a channel, "in_app"
	// or "email". Nil sends in the app only; the below-zero email doesn't ask.
	NoticeWanted func(ctx context.Context, user domain.ID, kind, channel string) (bool, error)
	// PasuNoticesVisible prepares a canonical visibility checker per consumption.
	// Mutations ask it to hold relevant source locks until the write commits.
	// A nil factory or checker hides these core-only notices.
	PasuNoticesVisible func(ctx context.Context, p domain.Principal, lockSource bool) func([]string) (map[string]bool, error)
	// NoticeMatterViews opens the core's request-local committed matter reader.
	// Unwired standalone trust installations use their supplied matter policy.
	NoticeMatterViews func(context.Context, domain.Principal, bool) (func([]domain.ID) (map[domain.ID]domain.MatterView, error), error)
	// NoticeRecipientRoles locks and reads the active core identity for a
	// mutation. Standalone trust uses its injected users store instead.
	NoticeRecipientRoles func(context.Context, domain.ID) (string, error)
	// PasuNoticeDeletionRecord retains only the verified source scope class.
	PasuNoticeDeletionRecord func(string) string
	// FirmDomain is the firm's public host for absolute links in module mail (CORE-04).
	FirmDomain string
	// MailSender delivers one outbox row immediately after queue for sendModuleMail
	// (CORE-04). Nil leaves the row for DeliverMail. CORE-05 systemMailer implements
	// Sender (and OutboxSender) when wired.
	MailSender Sender
	// EntryOwners names the billing payment each of these entries belongs to; an entry with
	// none is left out. The two ways to start a reversal in trust refuse an owned entry
	// (reversible). The core sets it to billing's PaymentForTrustEntry. Nil means no billing.
	EntryOwners func(ctx context.Context, entries ...domain.ID) (map[domain.ID]EntryOwner, error)
	// Reversible refuses to reverse an entry whose money was already refunded to the client,
	// or is about to be. Reverse asks it under the trust write lock; flatFee marks a flat-fee
	// application. The core sets it to billing's ReversibleEntry. Nil means no billing.
	Reversible func(ctx context.Context, matter, entry domain.ID, flatFee bool) error
	// Reports and RenderPDF are the sign-off report hooks (PRD batch 3 section 7.8): the
	// core's files store for the saved PDF and the core's PDF writer. Sign-off needs both.
	Reports   ReportFiles
	RenderPDF ReportRenderer
}

// New checks the required dependencies.
func New(d Deps) (*Service, error) {
	if d.DB == nil || d.Audit == nil || d.Settings == nil || d.Practice == nil || d.Users == nil || d.Matters == nil {
		return nil, errors.New("trust: DB, Audit, Settings, Practice, Users and Matters are required")
	}
	now := d.Now
	if now == nil {
		now = time.Now
	}
	uploadKey, err := newUploadKey()
	if err != nil {
		return nil, err
	}
	return &Service{
		db: d.DB, audit: d.Audit, settings: d.Settings, practice: d.Practice, users: d.Users,
		policy: domain.Policy{Matters: d.Matters}, events: d.Events, sink: d.BalanceSink,
		now: func() time.Time { return now().UTC().Truncate(time.Microsecond) }, newID: domain.NewID,
		uploadKey: uploadKey,
	}, nil
}

func actorID(p domain.Principal) domain.ID {
	if p.UserID.IsZero() {
		return domain.SystemUserID
	}
	return p.UserID
}

// allow checks a trust action. matter may be empty for account-level checks.
func (s *Service) allow(ctx context.Context, who domain.Principal, res domain.Resource, action domain.Action, matter domain.ID) error {
	if action != domain.ActionRead && who.Source != domain.SourceSystem && clientOnly(who) {
		return domain.Forbidden("client trust writes require a pay route")
	}
	ref := domain.ResourceRef{Resource: res, Action: action, MatterID: matter}
	d, err := s.policy.Authorize(ctx, who, ref)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return domain.NotFound(string(res))
		}
		return err
	}
	if d.Allow {
		return nil
	}
	switch d.Reason {
	case domain.ReasonUnauthenticated:
		return domain.Unauthenticated("sign in is required")
	case domain.ReasonClientScope:
		return domain.NotFound(string(res))
	}
	return domain.Forbidden("role does not allow this trust operation")
}

// readable is one caller's per-matter read check for list filtering: roles for firm
// users, client scope for a client.
type readable struct {
	s          *Service
	who        domain.Principal
	seen       map[domain.ID]bool
	firmLedger bool
}

func (s *Service) reader(ctx context.Context, who domain.Principal, matter domain.ID) (*readable, error) {
	// Client-wide lists use per-row checks instead of the firm-wide trust gate.
	rd := &readable{s: s, who: who, seen: map[domain.ID]bool{}}
	if !matter.IsZero() || !clientOnly(who) {
		if err := s.allow(ctx, who, domain.ResTrust, domain.ActionRead, matter); err != nil {
			return nil, err
		}
		rd.seen[matter] = true
	}
	return rd, nil
}

// ledgerReader keeps the financial ledger authoritative for firm readers even
// while a carried-over matter is waiting to be restored. Explicit matter filters
// still go through reader's existence and access check.
func (s *Service) ledgerReader(ctx context.Context, who domain.Principal, matter domain.ID) (*readable, error) {
	rd, err := s.reader(ctx, who, matter)
	if err != nil {
		return nil, err
	}
	rd.firmLedger = !clientOnly(who)
	return rd, nil
}

func (r *readable) ok(ctx context.Context, matter domain.ID) (bool, error) {
	if matter.IsZero() || r.firmLedger {
		return true, nil
	}
	if v, hit := r.seen[matter]; hit {
		return v, nil
	}
	err := r.s.allow(ctx, r.who, domain.ResTrust, domain.ActionRead, matter)
	v := err == nil
	if err != nil {
		var api *domain.APIError
		if !errors.As(err, &api) {
			return false, err
		}
	}
	r.seen[matter] = v
	return v, nil
}

// tx runs fn in one transaction on the trust pool. It reports whether it joined an
// outer transaction, so commit events are left to that caller.
func (s *Service) tx(ctx context.Context, fn func(ctx context.Context) error) (joined bool, err error) {
	joined = audit.Tx(ctx, s.db) != nil
	return joined, audit.WithTx(ctx, s.db, fn)
}

func (s *Service) q(ctx context.Context) audit.Querier { return audit.Conn(ctx, s.db) }

// lock serializes trust writes: every account row is locked in id order, so balance
// reads inside the transaction see every earlier committed post.
// ponytail: ceiling: one trust write at a time for the whole firm. Upgrade path: lock
// only the client's rows by a per-client lock table. Trigger: trust posts queue for more
// than a second at the firm's busiest hour.
func (s *Service) lock(ctx context.Context) error {
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT id FROM trust_accounts ORDER BY id FOR UPDATE`)
	if err != nil {
		return err
	}
	return rows.Close()
}

// Lock takes trust's write lock (lock) in the transaction ctx carries and holds it until
// that transaction ends, so the caller reads what every earlier trust write committed and
// no refund, reversal or other entry commits in between. Billing takes it before it sizes
// an autopay application from the deposit's remaining amount. Outside a transaction it
// locks nothing and answers an error.
func (s *Service) Lock(ctx context.Context) error {
	if audit.Tx(ctx, s.db) == nil {
		return errors.New("trust: Lock needs the caller's transaction")
	}
	return s.lock(ctx)
}

func (s *Service) record(ctx context.Context, who domain.Principal, entity string, id domain.ID, field, old, nv, reason string) error {
	_, err := s.audit.Record(ctx, who, audit.Change{Entity: entity, EntityID: id, Field: field, Old: old, New: nv, Reason: reason})
	return err
}

// publish sends commit events. A failure is logged: the write already committed.
// ponytail: ceiling: events are delivered in process after commit, not from a durable
// outbox. Upgrade path: write events to the events outbox in the same transaction.
// Trigger: module webhooks subscribe to trust events.
func (s *Service) publish(ctx context.Context, joined bool, events []Event) {
	if joined || s.events == nil || len(events) == 0 {
		return
	}
	if err := s.events.Publish(ctx, events); err != nil {
		log.Printf("trust: publish events: %v", err)
	}
}

// zone is the firm's time zone (firm.time_zone). Blank or unreadable is UTC.
func (s *Service) zone(ctx context.Context) *time.Location {
	if s.settings == nil {
		return time.UTC
	}
	if loc, err := domain.LoadZone(s.setting(ctx, "firm.time_zone")); err == nil {
		return loc
	}
	return time.UTC
}

func (s *Service) setting(ctx context.Context, key string) string {
	v, err := s.settings.Get(ctx, key)
	if err != nil {
		return ""
	}
	return v
}

// pageLimit applies api.page_size and api.max_page_size. A zero ask is the default.
func (s *Service) pageLimit(ctx context.Context, asked int) (int, error) {
	def, err := s.intSetting(ctx, "api.page_size")
	if err != nil {
		return 0, err
	}
	max, err := s.intSetting(ctx, "api.max_page_size")
	if err != nil {
		return 0, err
	}
	if def > max {
		def = max
	}
	if asked == int(0) {
		return def, nil
	}
	if !positive(int64(asked)) || asked > max {
		return 0, domain.Invalid("limit", "limit must be between 1 and "+strconv.Itoa(max))
	}
	return asked, nil
}

// paginate pages rows ordered by id. The cursor is the last id of the previous page.
func paginate[T any](rows []T, id func(T) domain.ID, cursor string, limit int) Page[T] {
	var start int
	if cursor != "" {
		start = len(rows)
		for i, r := range rows {
			if string(id(r)) > cursor {
				start = i
				break
			}
		}
	}
	end := start + limit
	page := Page[T]{Limit: limit}
	if end < len(rows) {
		page.Items = rows[start:end]
		page.NextCursor = string(id(rows[end-1]))
	} else {
		page.Items = rows[start:]
	}
	if page.Items == nil {
		page.Items = []T{}
	}
	return page
}

func notFound(err error, what string) error {
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, repository.ErrNotFound) {
		return domain.NotFound(what)
	}
	return err
}

func micro(t time.Time) int64 { return domain.UnixMicroUTC(t) }

func fromMicro(v int64) time.Time { return domain.FromUnixMicro(v) }

func validDate(s string) bool {
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

// dayEnd is the first microsecond after the date d in loc, the firm's time zone.
func dayEnd(d string, loc *time.Location) int64 {
	t, err := time.Parse("2006-01-02", d)
	if err != nil {
		return 0
	}
	return micro(localMidnight(t.AddDate(0, 0, 1), zoneOr(loc)))
}

// dayStart is the first moment of the date d in loc, the firm's time zone.
func dayStart(d string, loc *time.Location) int64 {
	t, err := time.Parse("2006-01-02", d)
	if err != nil {
		return 0
	}
	return micro(localMidnight(t, zoneOr(loc)))
}

// localMidnight is the first moment of day's date in loc. Where clocks skip midnight,
// the day starts at the jump.
func localMidnight(day time.Time, loc *time.Location) time.Time {
	y, m, d := day.Date()
	t := time.Date(y, m, d, 0, 0, 0, 0, loc)
	if ty, tm, td := t.Date(); ty != y || tm != m || td != d {
		// Go moved a skipped midnight back into the day before; the day starts when
		// that zone period ends.
		_, end := t.ZoneBounds()
		t = end
	}
	return t
}

// zoneOr is loc, or UTC when loc is nil.
func zoneOr(loc *time.Location) *time.Location {
	if loc == nil {
		return time.UTC
	}
	return loc
}

func trimmed(s string) string { return strings.TrimSpace(s) }
