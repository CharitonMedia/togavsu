package calsync

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Migrations returns the calendar sync migrations (range 2260-2279). The composed core
// applies them with every package's migrations.
func Migrations() ([]db.Migration, error) { return db.LoadFS(migrationFS) }

// Postgres is the Store on the core pool. Every read and write goes through the open
// audit transaction when there is one, so a copy row commits with its calendar write.
type Postgres struct {
	DB *sql.DB
}

var _ Store = (*Postgres)(nil)

// NewPostgres returns the store on pool, whose search_path is schema core.
func NewPostgres(pool *sql.DB) *Postgres { return &Postgres{DB: pool} }

func (p *Postgres) q(ctx context.Context) audit.Querier { return audit.Conn(ctx, p.DB) }

// pgFalse and pgTrue are the INTEGER 0/1 flags.
const (
	pgFalse = int(0)
	pgTrue  = pgFalse + 1
)

func bit(b bool) int {
	if b {
		return pgTrue
	}
	return pgFalse
}

func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC()
}

func nullText(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func timeOf(t sql.NullTime) time.Time {
	if !t.Valid {
		return time.Time{}
	}
	return t.Time.UTC()
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return repository.ErrNotFound
	}
	return err
}

const accountCols = `id, provider, label, settings, secret_ref, delegated_admin, status, last_error, created_at`

func scanAccount(sc audit.RowScanner) (Account, error) {
	var a Account
	var settings string
	if err := sc.Scan(&a.ID, &a.Provider, &a.Label, &settings, &a.SecretRef, &a.DelegatedAdmin, &a.Status, &a.LastError, &a.CreatedAt); err != nil {
		return Account{}, err
	}
	a.CreatedAt = a.CreatedAt.UTC()
	return a, json.Unmarshal([]byte(settings), &a.Settings)
}

func (p *Postgres) Accounts(ctx context.Context) ([]Account, error) {
	return audit.QueryRows(ctx, p.q(ctx), scanAccount, `SELECT `+accountCols+` FROM calendar_accounts ORDER BY created_at, id`)
}

func (p *Postgres) Account(ctx context.Context, id domain.ID) (Account, error) {
	a, err := scanAccount(p.q(ctx).QueryRowContext(ctx, `SELECT `+accountCols+` FROM calendar_accounts WHERE id = $1`, string(id)))
	return a, notFound(err)
}

func (p *Postgres) PutAccount(ctx context.Context, a Account) error {
	settings, err := json.Marshal(a.Settings)
	if err != nil {
		return err
	}
	_, err = p.q(ctx).ExecContext(ctx, `INSERT INTO calendar_accounts (`+accountCols+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
ON CONFLICT (id) DO UPDATE SET label = EXCLUDED.label, settings = EXCLUDED.settings, secret_ref = EXCLUDED.secret_ref,
delegated_admin = EXCLUDED.delegated_admin, status = EXCLUDED.status, last_error = EXCLUDED.last_error`,
		string(a.ID), a.Provider, a.Label, string(settings), a.SecretRef, a.DelegatedAdmin, a.Status, a.LastError, a.CreatedAt.UTC())
	return err
}

func (p *Postgres) DeleteAccount(ctx context.Context, id domain.ID) error {
	_, err := p.q(ctx).ExecContext(ctx, `DELETE FROM calendar_accounts WHERE id = $1`, string(id))
	return err
}

const linkCols = `id, account_id, owner_user_id, external_calendar_id, sync_token, watch_id, watch_resource, watch_expires,
watch_token_hash, last_sync_at, last_error, created_at`

func scanLink(sc audit.RowScanner) (Link, error) {
	var l Link
	var owner sql.NullString
	var expires, synced sql.NullTime
	if err := sc.Scan(&l.ID, &l.AccountID, &owner, &l.ExternalCalendarID, &l.SyncToken, &l.WatchID, &l.WatchResource, &expires,
		&l.WatchTokenHash, &synced, &l.LastError, &l.CreatedAt); err != nil {
		return Link{}, err
	}
	l.OwnerUserID, l.WatchExpires, l.LastSyncAt, l.CreatedAt = domain.ID(owner.String), timeOf(expires), timeOf(synced), l.CreatedAt.UTC()
	return l, nil
}

func (p *Postgres) Links(ctx context.Context) ([]Link, error) {
	return audit.QueryRows(ctx, p.q(ctx), scanLink, `SELECT `+linkCols+` FROM calendar_links ORDER BY created_at, id`)
}

func (p *Postgres) Link(ctx context.Context, id domain.ID) (Link, error) {
	l, err := scanLink(p.q(ctx).QueryRowContext(ctx, `SELECT `+linkCols+` FROM calendar_links WHERE id = $1`, string(id)))
	return l, notFound(err)
}

func (p *Postgres) PutLink(ctx context.Context, l Link) error {
	var owner any
	if !l.OwnerUserID.IsZero() {
		owner = string(l.OwnerUserID)
	}
	_, err := p.q(ctx).ExecContext(ctx, `INSERT INTO calendar_links (`+linkCols+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
ON CONFLICT (id) DO UPDATE SET account_id = EXCLUDED.account_id, external_calendar_id = EXCLUDED.external_calendar_id,
sync_token = EXCLUDED.sync_token, watch_id = EXCLUDED.watch_id, watch_resource = EXCLUDED.watch_resource,
watch_expires = EXCLUDED.watch_expires, watch_token_hash = EXCLUDED.watch_token_hash, last_sync_at = EXCLUDED.last_sync_at,
last_error = EXCLUDED.last_error`,
		string(l.ID), string(l.AccountID), owner, l.ExternalCalendarID, l.SyncToken, l.WatchID, l.WatchResource, nullTime(l.WatchExpires),
		l.WatchTokenHash, nullTime(l.LastSyncAt), l.LastError, l.CreatedAt.UTC())
	return err
}

func (p *Postgres) DeleteLink(ctx context.Context, id domain.ID) error {
	_, err := p.q(ctx).ExecContext(ctx, `DELETE FROM calendar_links WHERE id = $1`, string(id))
	return err
}

const copyCols = `id, event_id, link_id, external_event_id, external_etag, external_updated_at, last_pushed_at, state, last_error,
pending_op, pending_seq, busy, source, attempts`

func scanCopy(sc audit.RowScanner) (Copy, error) {
	var c Copy
	var external sql.NullString
	var updated, pushed sql.NullTime
	var busy, source int
	if err := sc.Scan(&c.ID, &c.EventID, &c.LinkID, &external, &c.ETag, &updated, &pushed, &c.State, &c.LastError,
		&c.Pending, &c.Seq, &busy, &source, &c.Attempts); err != nil {
		return Copy{}, err
	}
	c.ExternalID, c.ExternalUpdated, c.LastPushed, c.Busy, c.Source = external.String, timeOf(updated), timeOf(pushed), busy == pgTrue, source == pgTrue
	return c, nil
}

func (p *Postgres) copies(ctx context.Context, where string, args ...any) ([]Copy, error) {
	return audit.QueryRows(ctx, p.q(ctx), scanCopy, `SELECT `+copyCols+` FROM calendar_event_copies `+where, args...)
}

func (p *Postgres) Copies(ctx context.Context, event domain.ID) ([]Copy, error) {
	return p.copies(ctx, `WHERE event_id = $1 ORDER BY id`, string(event))
}

func (p *Postgres) LinkCopies(ctx context.Context, link domain.ID) ([]Copy, error) {
	return p.copies(ctx, `WHERE link_id = $1 ORDER BY id`, string(link))
}

func (p *Postgres) CopyByExternal(ctx context.Context, link domain.ID, external string) (Copy, error) {
	c, err := scanCopy(p.q(ctx).QueryRowContext(ctx, `SELECT `+copyCols+` FROM calendar_event_copies WHERE link_id = $1 AND external_event_id = $2`,
		string(link), external))
	return c, notFound(err)
}

func (p *Postgres) PutCopy(ctx context.Context, c Copy) error {
	_, err := p.q(ctx).ExecContext(ctx, `INSERT INTO calendar_event_copies (`+copyCols+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
ON CONFLICT (id) DO UPDATE SET external_event_id = EXCLUDED.external_event_id, external_etag = EXCLUDED.external_etag,
external_updated_at = EXCLUDED.external_updated_at, last_pushed_at = EXCLUDED.last_pushed_at, state = EXCLUDED.state,
last_error = EXCLUDED.last_error, pending_op = EXCLUDED.pending_op, pending_seq = EXCLUDED.pending_seq, busy = EXCLUDED.busy,
source = EXCLUDED.source, attempts = EXCLUDED.attempts`,
		string(c.ID), string(c.EventID), string(c.LinkID), nullText(c.ExternalID), c.ETag, nullTime(c.ExternalUpdated), nullTime(c.LastPushed),
		c.State, c.LastError, c.Pending, c.Seq, bit(c.Busy), bit(c.Source), c.Attempts)
	return err
}

func (p *Postgres) SaveRefresh(ctx context.Context, before, after Copy) (bool, error) {
	var id string
	err := p.q(ctx).QueryRowContext(ctx, `UPDATE calendar_event_copies
SET external_event_id = $2, external_etag = $3, external_updated_at = $4, last_pushed_at = $5,
    state = $6, last_error = $7, busy = $8, attempts = $9
WHERE id = $1 AND external_event_id = $10 AND external_etag = $11 AND last_pushed_at IS NOT DISTINCT FROM $12
  AND state = $13 AND pending_op = $14 AND pending_seq = $15 AND busy = $16 AND attempts = $17 RETURNING id`,
		string(before.ID), nullText(after.ExternalID), after.ETag, nullTime(after.ExternalUpdated), nullTime(after.LastPushed),
		after.State, after.LastError, bit(after.Busy), after.Attempts,
		before.ExternalID, before.ETag, nullTime(before.LastPushed), before.State, before.Pending, before.Seq, bit(before.Busy), before.Attempts).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (p *Postgres) AckQueuedRefresh(ctx context.Context, before, after Copy) error {
	_, err := p.q(ctx).ExecContext(ctx, `UPDATE calendar_event_copies
SET external_event_id = $2, external_etag = $3, external_updated_at = $4, busy = $5
WHERE id = $1 AND external_event_id = $6 AND external_etag = $7 AND pending_seq > $8 AND pending_op <> ''`,
		string(before.ID), nullText(after.ExternalID), after.ETag, nullTime(after.ExternalUpdated), bit(after.Busy),
		before.ExternalID, before.ETag, before.Seq)
	return err
}

func (p *Postgres) DeleteCopy(ctx context.Context, id domain.ID) error {
	_, err := p.q(ctx).ExecContext(ctx, `DELETE FROM calendar_event_copies WHERE id = $1`, string(id))
	return err
}

func (p *Postgres) Pending(ctx context.Context) ([]Copy, error) {
	return p.copies(ctx, `WHERE state = 'not_sent' AND pending_op <> '' ORDER BY pending_seq, id`)
}

func (p *Postgres) NextSeq(ctx context.Context) (int64, error) {
	var n int64
	err := p.q(ctx).QueryRowContext(ctx, `SELECT nextval('calendar_sync_seq')`).Scan(&n)
	return n, err
}

// snapshot is the stored form of a deleted event: every field Togavsu keeps on it.
type snapshot struct {
	Event         domain.CalendarEvent  `json:"event"`
	Video         *domain.CalendarVideo `json:"video,omitempty"`
	Attendees     []domain.ID           `json:"attendees"`
	Origin        string                `json:"origin"`
	ExternalOwner domain.ID             `json:"external_owner,omitempty"`
	BusyOnly      bool                  `json:"busy_only,omitempty"`
}

func (p *Postgres) PutDeleted(ctx context.Context, d Deleted) error {
	body, err := json.Marshal(snapshot{Event: d.Event.CalendarEvent, Video: d.Event.Video, Attendees: d.Event.Attendees, Origin: d.Event.Origin,
		ExternalOwner: d.Event.ExternalOwner, BusyOnly: d.Event.BusyOnly})
	if err != nil {
		return err
	}
	_, err = p.q(ctx).ExecContext(ctx, `INSERT INTO calendar_sync_deleted (event_id, snapshot, summary, deleted_at) VALUES ($1,$2,$3,$4)
ON CONFLICT (event_id) DO UPDATE SET snapshot = EXCLUDED.snapshot, summary = EXCLUDED.summary, deleted_at = EXCLUDED.deleted_at`,
		string(d.Event.ID), string(body), d.Summary, d.DeletedAt.UTC())
	return err
}

func scanDeleted(sc audit.RowScanner) (Deleted, error) {
	var d Deleted
	var body string
	if err := sc.Scan(&body, &d.Summary, &d.DeletedAt); err != nil {
		return Deleted{}, err
	}
	var s snapshot
	if err := json.Unmarshal([]byte(body), &s); err != nil {
		return Deleted{}, err
	}
	s.Event.Video = s.Video
	d.Event = calendar.Event{CalendarEvent: s.Event, Attendees: s.Attendees, Origin: s.Origin, ExternalOwner: s.ExternalOwner, BusyOnly: s.BusyOnly}
	d.DeletedAt = d.DeletedAt.UTC()
	return d, nil
}

func (p *Postgres) DeletedEvent(ctx context.Context, id domain.ID) (Deleted, error) {
	d, err := scanDeleted(p.q(ctx).QueryRowContext(ctx, `SELECT snapshot, summary, deleted_at FROM calendar_sync_deleted WHERE event_id = $1`, string(id)))
	return d, notFound(err)
}

func (p *Postgres) DeletedEvents(ctx context.Context) ([]Deleted, error) {
	return audit.QueryRows(ctx, p.q(ctx), scanDeleted, `SELECT snapshot, summary, deleted_at FROM calendar_sync_deleted ORDER BY deleted_at DESC, event_id`)
}

func (p *Postgres) DropDeleted(ctx context.Context, id domain.ID) error {
	_, err := p.q(ctx).ExecContext(ctx, `DELETE FROM calendar_sync_deleted WHERE event_id = $1`, string(id))
	return err
}
