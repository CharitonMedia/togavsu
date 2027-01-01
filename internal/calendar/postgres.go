package calendar

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Migrations returns the calendar migrations (range 500-599), applied in schema core
// after the core migrations.
func Migrations() ([]db.Migration, error) { return db.LoadFS(migrationFS) }

// Postgres is the Store on the core pool: events, attendees and deadlines in the
// section 5 tables, feeds, reminder claims, notices and idempotency in migration 0500,
// and activity rows in the shared events stream behind the case timeline.
type Postgres struct {
	DB *sql.DB
}

var _ Store = (*Postgres)(nil)

// NewPostgres returns the store on pool, whose search_path is schema core.
func NewPostgres(pool *sql.DB) *Postgres { return &Postgres{DB: pool} }

// pgFalse and pgTrue are the INTEGER 0/1 flags of the section 5 tables.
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

// q is the open audit transaction on the pool, or the pool, so a write made inside
// audit.Service.Atomic commits or rolls back with its audit and activity rows.
func (p *Postgres) q(ctx context.Context) audit.Querier { return audit.Conn(ctx, p.DB) }

// joinsAuditTx marks a Store whose writes join the audit transaction (see commit).
func (*Postgres) joinsAuditTx() {}

// tx runs f in the open audit transaction, or in its own when there is none.
func (p *Postgres) tx(ctx context.Context, f func(*sql.Tx) error) error {
	if tx := audit.Tx(ctx, p.DB); tx != nil {
		return f(tx)
	}
	tx, err := p.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := f(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// WithEventLock merges patches against the latest row across core processes.
func (p *Postgres) WithEventLock(ctx context.Context, id domain.ID, fn func(context.Context) error) error {
	return audit.WithTx(ctx, p.DB, func(ctx context.Context) error {
		var locked string
		err := p.q(ctx).QueryRowContext(ctx, `SELECT id FROM calendar_events WHERE id = $1 AND deleted_at = 0 FOR UPDATE`, string(id)).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NotFound("calendar event")
		}
		if err != nil {
			return err
		}
		return fn(ctx)
	})
}

// PutEvent upserts the event and replaces its attendees in one transaction. Putting back an
// event whose row stayed for a module (DeleteEvent) shows it on the calendar again.
func (p *Postgres) PutEvent(ctx context.Context, row Event) error {
	return p.tx(ctx, func(tx *sql.Tx) error {
		e := row.CalendarEvent
		var video any
		if e.Video != nil {
			body, err := json.Marshal(e.Video)
			if err != nil {
				return err
			}
			video = string(body)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO calendar_events (id, created_at, updated_at, created_by, title, kind, starts_at, ends_at,
all_day, matter_id, location, travel_minutes, notes, video, origin, external_owner_user_id, external_busy_only)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
ON CONFLICT (id) DO UPDATE SET updated_at = EXCLUDED.updated_at, title = EXCLUDED.title, kind = EXCLUDED.kind,
starts_at = EXCLUDED.starts_at, ends_at = EXCLUDED.ends_at, all_day = EXCLUDED.all_day, matter_id = EXCLUDED.matter_id,
location = EXCLUDED.location, travel_minutes = EXCLUDED.travel_minutes, notes = EXCLUDED.notes, video = EXCLUDED.video,
origin = EXCLUDED.origin, external_owner_user_id = EXCLUDED.external_owner_user_id, external_busy_only = EXCLUDED.external_busy_only,
deleted_at = 0`,
			string(e.ID), domain.UnixMicroUTC(e.CreatedAt), domain.UnixMicroUTC(e.UpdatedAt), string(e.CreatedBy), e.Title, e.Kind,
			e.StartsAt, e.EndsAt, bit(e.AllDay), nullID(e.MatterID), e.Location, e.TravelMinutes, e.Notes, video,
			originOf(row), nullID(row.ExternalOwner), bit(row.BusyOnly)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM calendar_event_attendees WHERE event_id = $1`, string(e.ID)); err != nil {
			return err
		}
		for _, u := range row.Attendees {
			aid, err := domain.NewID()
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO calendar_event_attendees (id, created_at, updated_at, created_by, event_id, user_id)
VALUES ($1,$2,$3,$4,$5,$6)`, string(aid), domain.UnixMicroUTC(e.UpdatedAt), domain.UnixMicroUTC(e.UpdatedAt), string(e.CreatedBy), string(e.ID), string(u)); err != nil {
				return err
			}
		}
		return nil
	})
}

// DeleteEvent removes an event and its attendees. A module's row may point at the event,
// as an intake booking does; the event's row then stays for the module, marked deleted,
// and no read here returns it.
func (p *Postgres) DeleteEvent(ctx context.Context, id domain.ID) error {
	return p.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM calendar_event_attendees WHERE event_id = $1`, string(id)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, dropBell, NoticeEvent, "/calendar/events/"+string(id)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `SAVEPOINT calendar_event_delete`); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM calendar_events WHERE id = $1 AND deleted_at = 0`, string(id))
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == pgForeignKeyViolation {
			if _, err := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT calendar_event_delete`); err != nil {
				return err
			}
			res, err = tx.ExecContext(ctx, `UPDATE calendar_events SET deleted_at = $2 WHERE id = $1 AND deleted_at = 0`,
				string(id), domain.UnixMicroUTC(time.Now()))
		}
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == int64(pgFalse) {
			return repository.ErrNotFound
		}
		_, err = tx.ExecContext(ctx, `RELEASE SAVEPOINT calendar_event_delete`)
		return err
	})
}

// pgForeignKeyViolation is Postgres' SQLSTATE for a row another table still points at.
const pgForeignKeyViolation = "23503"

// liveEvents is the events table without the deleted events whose rows stayed for a module.
const liveEvents = `(SELECT * FROM calendar_events WHERE deleted_at = 0) calendar_events`

const eventCols = `id, created_at, updated_at, created_by, title, kind, starts_at, ends_at, all_day, matter_id, location, travel_minutes, notes, video,
origin, external_owner_user_id, external_busy_only`

func (p *Postgres) events(ctx context.Context, where string, args ...any) ([]Event, error) {
	return p.eventsTail(ctx, where, "", args...)
}

// eventsTail is events with tail (a LIMIT) after its order; the attendee read covers the
// same events.
func (p *Postgres) eventsTail(ctx context.Context, where, tail string, args ...any) ([]Event, error) {
	rows, err := p.q(ctx).QueryContext(ctx, `SELECT `+eventCols+` FROM `+liveEvents+` `+where+` ORDER BY starts_at, id`+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	idx := map[domain.ID]int{}
	for rows.Next() {
		var e domain.CalendarEvent
		var created, updated int64
		var allDay, busyOnly int
		var matter, video, owner sql.NullString
		var origin string
		if err := rows.Scan(&e.ID, &created, &updated, &e.CreatedBy, &e.Title, &e.Kind, &e.StartsAt, &e.EndsAt, &allDay, &matter,
			&e.Location, &e.TravelMinutes, &e.Notes, &video, &origin, &owner, &busyOnly); err != nil {
			return nil, err
		}
		if video.Valid {
			if err := json.Unmarshal([]byte(video.String), &e.Video); err != nil {
				return nil, err
			}
		}
		e.CreatedAt, e.UpdatedAt, e.AllDay, e.MatterID = domain.FromUnixMicro(created), domain.FromUnixMicro(updated), allDay == pgTrue, domain.ID(matter.String)
		idx[e.ID] = len(out)
		out = append(out, Event{CalendarEvent: e, Origin: origin, ExternalOwner: domain.ID(owner.String), BusyOnly: busyOnly == pgTrue})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return out, nil
	}
	attQ, attArgs := `SELECT event_id, user_id FROM calendar_event_attendees ORDER BY created_at, id`, []any(nil)
	if where != "" {
		// Only the listed events' attendees (migration 1263 indexes event_id).
		attQ, attArgs = `SELECT event_id, user_id FROM calendar_event_attendees WHERE event_id IN (SELECT id FROM `+liveEvents+` `+where+` ORDER BY starts_at, id`+tail+`) ORDER BY created_at, id`, args
	}
	att, err := p.q(ctx).QueryContext(ctx, attQ, attArgs...)
	if err != nil {
		return nil, err
	}
	defer att.Close()
	for att.Next() {
		var ev, user domain.ID
		if err := att.Scan(&ev, &user); err != nil {
			return nil, err
		}
		if i, ok := idx[ev]; ok {
			out[i].Attendees = append(out[i].Attendees, user)
		}
	}
	return out, att.Err()
}

// Event reads one event with its attendees.
func (p *Postgres) Event(ctx context.Context, id domain.ID) (Event, error) {
	list, err := p.events(ctx, `WHERE id = $1`, string(id))
	if err != nil {
		return Event{}, err
	}
	if len(list) == 0 {
		return Event{}, repository.ErrNotFound
	}
	return list[0], nil
}

// Events lists every event in start order. The service filters them by access.
// ponytail: ceiling: lists use EventsBetween and EventsAfter, but reminders, iCal feeds
// and available dates still read every event and filter in Go. Upgrade path: the same
// window filter for them. Trigger: 50k calendar rows or a reminder run or feed request
// slower than 200 ms.
func (p *Postgres) Events(ctx context.Context) ([]Event, error) { return p.events(ctx, "") }

// EventsBetween reads the events that can overlap [from, to) through the start index of
// migration 1263: those starting before to that end after from, or start at or after it
// (a zero-length event overlaps where it starts). A zero bound is open.
func (p *Postgres) EventsBetween(ctx context.Context, from, to time.Time) ([]Event, error) {
	if from.IsZero() && to.IsZero() {
		return p.Events(ctx)
	}
	lo, hi := int64(math.MinInt64), int64(math.MaxInt64)
	if !from.IsZero() {
		lo = from.UnixMicro()
	}
	if !to.IsZero() {
		hi = to.UnixMicro()
	}
	return p.events(ctx, `WHERE starts_at < $1 AND (ends_at > $2 OR starts_at >= $2)`, hi, lo)
}

// EventsAfter reads one ordered batch through the start index of migration 1263, of one
// matter's events when matter is set.
func (p *Postgres) EventsAfter(ctx context.Context, from, to time.Time, matter domain.ID, after Event, limit int) ([]Event, error) {
	lo, hi := int64(math.MinInt64), int64(math.MaxInt64)
	if !from.IsZero() {
		lo = from.UnixMicro()
	}
	if !to.IsZero() {
		hi = to.UnixMicro()
	}
	where := `WHERE starts_at < $1 AND (ends_at > $2 OR starts_at >= $2)`
	args := []any{hi, lo}
	if !matter.IsZero() {
		args = append(args, string(matter))
		where += ` AND matter_id = $` + strconv.Itoa(len(args))
	}
	if after.ID != "" {
		args = append(args, after.StartsAt, string(after.ID))
		where += ` AND (starts_at > $` + strconv.Itoa(len(args)-1) + ` OR starts_at = $` + strconv.Itoa(len(args)-1) + ` AND id > $` + strconv.Itoa(len(args)) + `)`
	}
	return p.eventsTail(ctx, where, " LIMIT "+strconv.Itoa(limit), args...)
}

// PutDeadline upserts a deadline.
func (p *Postgres) PutDeadline(ctx context.Context, row Deadline) error {
	d := row.Deadline
	offsets, err := json.Marshal(row.Offsets)
	if err != nil {
		return err
	}
	if row.Offsets == nil {
		offsets = []byte("[]")
	}
	_, err = p.q(ctx).ExecContext(ctx, `INSERT INTO deadlines (id, created_at, updated_at, created_by, matter_id, title, due_on,
responsible_user_id, status, reminder_offsets, done_by, done_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
ON CONFLICT (id) DO UPDATE SET updated_at = EXCLUDED.updated_at, matter_id = EXCLUDED.matter_id, title = EXCLUDED.title,
due_on = EXCLUDED.due_on, responsible_user_id = EXCLUDED.responsible_user_id, status = EXCLUDED.status,
reminder_offsets = EXCLUDED.reminder_offsets, done_by = EXCLUDED.done_by, done_at = EXCLUDED.done_at`,
		string(d.ID), domain.UnixMicroUTC(d.CreatedAt), domain.UnixMicroUTC(d.UpdatedAt), string(d.CreatedBy), string(d.MatterID), d.Title,
		d.DueOn, string(d.ResponsibleUserID), d.Status, string(offsets), nullID(d.DoneBy), d.DoneAt)
	return err
}

// dropBell takes a deleted record's reminders out of the bell, where they would open a page
// that is gone.
const dropBell = `DELETE FROM notifications WHERE kind = $1 AND link = $2`

// DeleteDeadline removes a deadline.
func (p *Postgres) DeleteDeadline(ctx context.Context, id domain.ID) error {
	return p.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, dropBell, NoticeDeadline, "/calendar/deadlines/"+string(id)); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM deadlines WHERE id = $1`, string(id))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == int64(pgFalse) {
			return repository.ErrNotFound
		}
		return nil
	})
}

func (p *Postgres) deadlines(ctx context.Context, where string, args ...any) ([]Deadline, error) {
	return p.deadlinesTail(ctx, where, "", args...)
}

// deadlinesTail is deadlines with tail (a LIMIT) after its order.
func (p *Postgres) deadlinesTail(ctx context.Context, where, tail string, args ...any) ([]Deadline, error) {
	rows, err := p.q(ctx).QueryContext(ctx, `SELECT id, created_at, updated_at, created_by, matter_id, title, due_on, responsible_user_id, status,
reminder_offsets, done_by, done_at FROM deadlines `+where+` ORDER BY due_on, id`+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Deadline
	for rows.Next() {
		var d domain.Deadline
		var created, updated int64
		var doneBy sql.NullString
		if err := rows.Scan(&d.ID, &created, &updated, &d.CreatedBy, &d.MatterID, &d.Title, &d.DueOn, &d.ResponsibleUserID, &d.Status,
			&d.ReminderOffsets, &doneBy, &d.DoneAt); err != nil {
			return nil, err
		}
		d.CreatedAt, d.UpdatedAt, d.DoneBy = domain.FromUnixMicro(created), domain.FromUnixMicro(updated), domain.ID(doneBy.String)
		row := Deadline{Deadline: d}
		if err := json.Unmarshal([]byte(d.ReminderOffsets), &row.Offsets); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// Deadline reads one deadline.
func (p *Postgres) Deadline(ctx context.Context, id domain.ID) (Deadline, error) {
	list, err := p.deadlines(ctx, `WHERE id = $1`, string(id))
	if err != nil {
		return Deadline{}, err
	}
	if len(list) == 0 {
		return Deadline{}, repository.ErrNotFound
	}
	return list[0], nil
}

// Deadlines lists every deadline by due date; the service filters them by access.
func (p *Postgres) Deadlines(ctx context.Context) ([]Deadline, error) { return p.deadlines(ctx, "") }

// DeadlinesFor narrows by status, matter, responsible user and due dates in SQL (the
// indexes of migration 1264). With IncludeOverdue an open deadline due before today is
// kept whatever From says, as matchDeadline keeps it.
func (p *Postgres) DeadlinesFor(ctx context.Context, f DeadlineFilter, today string) ([]Deadline, error) {
	where, args := deadlineWhere(f, today)
	if isSet(int64(f.limit)) {
		args = append(args, f.limit)
		return p.deadlinesTail(ctx, where, " LIMIT $"+strconv.Itoa(len(args)), args...)
	}
	return p.deadlines(ctx, where, args...)
}

// DeadlineCounts is one aggregate with DeadlinesFor's conditions.
func (p *Postgres) DeadlineCounts(ctx context.Context, f DeadlineFilter, today string) (map[domain.ID]int, error) {
	where, args := deadlineWhere(f, today)
	rows, err := p.q(ctx).QueryContext(ctx, `SELECT matter_id, COUNT(*) FROM deadlines `+where+` GROUP BY matter_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[domain.ID]int{}
	for rows.Next() {
		var m string
		var n int
		if err := rows.Scan(&m, &n); err != nil {
			return nil, err
		}
		out[domain.ID(m)] = n
	}
	return out, rows.Err()
}

// deadlineWhere is the SQL form of matchDeadline's conditions.
func deadlineWhere(f DeadlineFilter, today string) (string, []any) {
	var conds []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	if f.Status != "" {
		conds = append(conds, "status = "+arg(f.Status))
	}
	if !f.MatterID.IsZero() {
		conds = append(conds, "matter_id = "+arg(string(f.MatterID)))
	}
	if !f.ResponsibleUserID.IsZero() {
		conds = append(conds, "responsible_user_id = "+arg(string(f.ResponsibleUserID)))
	}
	if f.To != "" {
		conds = append(conds, "due_on <= "+arg(f.To))
	}
	if f.Before != "" {
		conds = append(conds, "due_on < "+arg(f.Before))
	}
	if f.From != "" {
		c := "due_on >= " + arg(f.From)
		if f.IncludeOverdue {
			c = "(" + c + " OR (status = '" + StatusOpen + "' AND due_on < " + arg(today) + "))"
		}
		conds = append(conds, c)
	}
	if len(conds) == 0 {
		return "", args
	}
	return "WHERE " + strings.Join(conds, " AND "), args
}

// PutFeed upserts a feed.
func (p *Postgres) PutFeed(ctx context.Context, row Feed) error {
	var revokedAt int64
	if !row.RevokedAt.IsZero() {
		revokedAt = domain.UnixMicroUTC(row.RevokedAt)
	}
	_, err := p.q(ctx).ExecContext(ctx, `INSERT INTO ical_feeds (id, created_at, updated_at, created_by, owner_user_id, secret_hash, revoked,
revoked_at, revoked_by) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) ON CONFLICT (id) DO UPDATE SET updated_at = EXCLUDED.updated_at,
owner_user_id = EXCLUDED.owner_user_id, secret_hash = EXCLUDED.secret_hash, revoked = EXCLUDED.revoked,
revoked_at = EXCLUDED.revoked_at, revoked_by = EXCLUDED.revoked_by`,
		string(row.ID), domain.UnixMicroUTC(row.CreatedAt), domain.UnixMicroUTC(row.UpdatedAt), string(row.CreatedBy), nullID(row.OwnerUserID),
		row.SecretHash, bit(row.Revoked), revokedAt, nullID(row.RevokedBy))
	return err
}

// DeleteFeed removes a feed; it only undoes a create whose audit failed.
func (p *Postgres) DeleteFeed(ctx context.Context, id domain.ID) error {
	res, err := p.q(ctx).ExecContext(ctx, `DELETE FROM ical_feeds WHERE id = $1`, string(id))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == int64(pgFalse) {
		return repository.ErrNotFound
	}
	return nil
}

func (p *Postgres) feeds(ctx context.Context, where string, args ...any) ([]Feed, error) {
	rows, err := p.q(ctx).QueryContext(ctx, `SELECT id, created_at, updated_at, created_by, owner_user_id, secret_hash, revoked, revoked_at, revoked_by
FROM ical_feeds `+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Feed
	for rows.Next() {
		var f Feed
		var created, updated, revokedAt int64
		var owner, by sql.NullString
		var revoked int
		if err := rows.Scan(&f.ID, &created, &updated, &f.CreatedBy, &owner, &f.SecretHash, &revoked, &revokedAt, &by); err != nil {
			return nil, err
		}
		f.CreatedAt, f.UpdatedAt = domain.FromUnixMicro(created), domain.FromUnixMicro(updated)
		f.OwnerUserID, f.Revoked, f.RevokedBy = domain.ID(owner.String), revoked == pgTrue, domain.ID(by.String)
		if revokedAt != int64(pgFalse) {
			f.RevokedAt = domain.FromUnixMicro(revokedAt)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func one[T any](list []T, err error) (T, error) {
	var zero T
	if err != nil {
		return zero, err
	}
	if len(list) == 0 {
		return zero, repository.ErrNotFound
	}
	return list[0], nil
}

// Feed reads one feed.
func (p *Postgres) Feed(ctx context.Context, id domain.ID) (Feed, error) {
	return one(p.feeds(ctx, `WHERE id = $1`, string(id)))
}

// FeedBySecret finds the feed whose secret hashes to hash.
func (p *Postgres) FeedBySecret(ctx context.Context, hash string) (Feed, error) {
	return one(p.feeds(ctx, `WHERE secret_hash = $1`, hash))
}

// Feeds lists every feed.
func (p *Postgres) Feeds(ctx context.Context) ([]Feed, error) { return p.feeds(ctx, "") }

// ClaimReminder records that key was sent; false when another run already claimed it.
func (p *Postgres) ClaimReminder(ctx context.Context, key string) (bool, error) {
	res, err := p.q(ctx).ExecContext(ctx, `INSERT INTO calendar_reminders_sent (reminder_key, created_at) VALUES ($1, $2)
ON CONFLICT (reminder_key) DO NOTHING`, key, domain.UnixMicroUTC(time.Now()))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == int64(pgTrue), err
}

// ReleaseReminder drops a claim whose delivery failed.
func (p *Postgres) ReleaseReminder(ctx context.Context, key string) error {
	_, err := p.q(ctx).ExecContext(ctx, `DELETE FROM calendar_reminders_sent WHERE reminder_key = $1`, key)
	return err
}

// PutNotice stores one in-app notice for the calendar's Reminders panel. A reminder also
// goes in the bell, in the same statement, so the two never differ.
func (p *Postgres) PutNotice(ctx context.Context, n Notice) error {
	if n.ID.IsZero() {
		id, err := domain.NewID()
		if err != nil {
			return err
		}
		n.ID = id
	}
	put := `INSERT INTO calendar_notices (id, created_at, user_id, kind, title, body, path, matter_id, record_id, emailed)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`
	args := []any{string(n.ID), domain.UnixMicroUTC(n.At), string(n.UserID), n.Kind, n.Title, n.Body, n.Path,
		nullID(n.MatterID), nullID(n.RecordID), bit(n.Emailed)}
	if n.Kind == NoticeDeadline || n.Kind == NoticeEvent {
		// The bell shows one line, so it gets the sentence that has the date in it.
		put = `WITH panel AS (` + put + ` RETURNING id, created_at, user_id, kind, body, path, matter_id)
INSERT INTO notifications (id, created_at, updated_at, created_by, user_id, kind, title, link, matter_id, read_at)
SELECT id, created_at, created_at, $11, user_id, kind, body, path, matter_id, 0 FROM panel`
		args = append(args, string(domain.SystemUserID))
	}
	_, err := p.q(ctx).ExecContext(ctx, put, args...)
	return err
}

// Notices lists a user's reminders in the order they were made.
func (p *Postgres) Notices(ctx context.Context, user domain.ID) ([]Notice, error) {
	rows, err := p.q(ctx).QueryContext(ctx, `SELECT id, created_at, user_id, kind, title, body, path, matter_id, record_id, emailed,
path LIKE '/calendar/events/%' AND NOT EXISTS (SELECT 1 FROM calendar_events e WHERE e.id = n.record_id AND e.deleted_at = 0)
OR path LIKE '/calendar/deadlines/%' AND NOT EXISTS (SELECT 1 FROM deadlines d WHERE d.id = n.record_id)
FROM calendar_notices n WHERE user_id = $1 ORDER BY created_at, id`, string(user))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Notice
	for rows.Next() {
		var n Notice
		var at int64
		var matter, record sql.NullString
		var emailed int
		if err := rows.Scan(&n.ID, &at, &n.UserID, &n.Kind, &n.Title, &n.Body, &n.Path, &matter, &record, &emailed, &n.Gone); err != nil {
			return nil, err
		}
		n.At, n.MatterID, n.RecordID, n.Emailed = domain.FromUnixMicro(at), domain.ID(matter.String), domain.ID(record.String), emailed == pgTrue
		out = append(out, n)
	}
	return out, rows.Err()
}

// AppendEvent adds an activity row to the shared events stream (case timeline).
func (p *Postgres) AppendEvent(ctx context.Context, row domain.Event) error {
	kind := row.ActorKind
	switch kind {
	case "staff", "client", "agent", "module", "system":
	default:
		kind = "staff"
	}
	_, err := p.q(ctx).ExecContext(ctx, `INSERT INTO events (id, created_at, updated_at, created_by, actor_kind, actor_id, action, record_type,
record_id, matter_id, summary, client_visible, module_id) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,(SELECT id FROM matters WHERE id = $10),$11,$12,$13)`,
		string(row.ID), domain.UnixMicroUTC(row.CreatedAt), domain.UnixMicroUTC(row.UpdatedAt), string(row.CreatedBy), kind, string(row.ActorID),
		row.Action, row.RecordType, string(row.RecordID), nullID(row.MatterID), row.Summary, bit(row.ClientVisible), row.ModuleID)
	return err
}

// IdemGet reads a stored Idempotency-Key response. A database error is returned, so
// the request fails instead of running the write again.
func (p *Postgres) IdemGet(ctx context.Context, key string) (IdemRecord, bool, error) {
	var rec IdemRecord
	var body string
	err := p.q(ctx).QueryRowContext(ctx, `SELECT request_hash, status, body FROM calendar_idempotency WHERE idem_key = $1`, key).
		Scan(&rec.Hash, &rec.Status, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return IdemRecord{}, false, nil
	}
	if err != nil {
		return IdemRecord{}, false, err
	}
	rec.Body = []byte(body)
	return rec, true, nil
}

// IdemPut stores a response for key in the open audit transaction; a second put for
// the same key keeps the first.
func (p *Postgres) IdemPut(ctx context.Context, key string, rec IdemRecord) error {
	_, err := p.q(ctx).ExecContext(ctx, `INSERT INTO calendar_idempotency (idem_key, request_hash, status, body)
VALUES ($1,$2,$3,$4) ON CONFLICT (idem_key) DO NOTHING`, key, rec.Hash, rec.Status, string(rec.Body))
	return err
}

// IdemEnding lists the stored responses whose key ends with suffix. The table has no
// index for it: a handover reads it a few times, and nothing else does.
func (p *Postgres) IdemEnding(ctx context.Context, suffix string) (map[string]IdemRecord, error) {
	rows, err := p.q(ctx).QueryContext(ctx, `SELECT idem_key, request_hash, status, body FROM calendar_idempotency WHERE right(idem_key, char_length($1)) = $1`, suffix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]IdemRecord{}
	for rows.Next() {
		var key, body string
		var rec IdemRecord
		if err := rows.Scan(&key, &rec.Hash, &rec.Status, &body); err != nil {
			return nil, err
		}
		rec.Body = []byte(body)
		out[key] = rec
	}
	return out, rows.Err()
}

// IdemSet stores a response for key, replacing one already there.
func (p *Postgres) IdemSet(ctx context.Context, key string, rec IdemRecord) error {
	_, err := p.q(ctx).ExecContext(ctx, `INSERT INTO calendar_idempotency (idem_key, request_hash, status, body)
VALUES ($1,$2,$3,$4) ON CONFLICT (idem_key) DO UPDATE SET request_hash = EXCLUDED.request_hash, status = EXCLUDED.status, body = EXCLUDED.body`, key, rec.Hash, rec.Status, string(rec.Body))
	return err
}

// IdemDelete removes the response under key.
func (p *Postgres) IdemDelete(ctx context.Context, key string) error {
	_, err := p.q(ctx).ExecContext(ctx, `DELETE FROM calendar_idempotency WHERE idem_key = $1`, key)
	return err
}
