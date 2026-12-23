package dashboard

import (
	"context"
	"database/sql"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Migrations returns the dashboard migrations (ui range, 900-949, 2050 in the
// page-layouts range, and 2420 for role layouts of pages other than home). They run
// with the core migrations in version order, in schema core, under the core owner.
// 2420 is additive: role_layouts keeps its primary key on role so a core that has not
// restarted can still read and write home.
func Migrations() ([]db.Migration, error) { return db.LoadFS(migrationFS) }

// PG is the Postgres Store on the core pool (search_path core).
type PG struct{ DB *sql.DB }

func micro(t time.Time) int64 { return t.UTC().UnixMicro() }

func fromMicro(v int64) time.Time { return time.UnixMicro(v).UTC() }

func encodeWidgets(w []LayoutWidget) (string, error) {
	if w == nil {
		w = []LayoutWidget{}
	}
	b, err := json.Marshal(w)
	return string(b), err
}

func decodeWidgets(s string) ([]LayoutWidget, error) {
	var w []LayoutWidget
	if err := json.Unmarshal([]byte(s), &w); err != nil {
		return nil, err
	}
	return w, nil
}

func (s PG) q(ctx context.Context) audit.Querier { return audit.Conn(ctx, s.DB) }

func (s PG) Working(ctx context.Context, user domain.ID, page string) ([]LayoutWidget, bool, error) {
	var raw string
	err := s.q(ctx).QueryRowContext(ctx, `SELECT widgets FROM home_working_layouts WHERE user_id = $1 AND page = $2`, string(user), page).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	w, err := decodeWidgets(raw)
	return w, err == nil, err
}

func (s PG) PutWorking(ctx context.Context, user domain.ID, page string, widgets []LayoutWidget, at time.Time) error {
	raw, err := encodeWidgets(widgets)
	if err != nil {
		return err
	}
	_, err = s.q(ctx).ExecContext(ctx, `INSERT INTO home_working_layouts (user_id, page, updated_at, widgets) VALUES ($1, $2, $3, $4)
		ON CONFLICT (user_id, page) DO UPDATE SET updated_at = excluded.updated_at, widgets = excluded.widgets`,
		string(user), page, micro(at), raw)
	return err
}

const layoutCols = `id, created_at, updated_at, created_by, user_id, page, name, (is_default = 1), slot, widgets`
const layoutInsertCols = `id, created_at, updated_at, created_by, user_id, page, name, is_default, slot, widgets`

func scanLayout(row interface{ Scan(...any) error }) (Layout, error) {
	var l Layout
	var created, updated int64
	var id, by, user, raw string
	if err := row.Scan(&id, &created, &updated, &by, &user, &l.Page, &l.Name, &l.Default, &l.Slot, &raw); err != nil {
		return Layout{}, err
	}
	w, err := decodeWidgets(raw)
	if err != nil {
		return Layout{}, err
	}
	l.ID, l.CreatedAt, l.UpdatedAt, l.CreatedBy, l.UserID = domain.ID(id), fromMicro(created), fromMicro(updated), domain.ID(by), domain.ID(user)
	l.Widgets = w
	return l, nil
}

func (s PG) Layouts(ctx context.Context, user domain.ID, page string) ([]Layout, error) {
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT `+layoutCols+` FROM home_layouts WHERE user_id = $1 AND ($2::text = '' OR page = $2::text) ORDER BY page, slot`, string(user), page)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Layout
	for rows.Next() {
		l, err := scanLayout(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func isUnique(err error, constraint string) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505" && (constraint == "" || pg.ConstraintName == constraint)
}

func (s PG) InsertLayout(ctx context.Context, l Layout) error {
	raw, err := encodeWidgets(l.Widgets)
	if err != nil {
		return err
	}
	q := s.q(ctx)
	inTx := audit.Tx(ctx, s.DB) != nil
	if inTx {
		if _, err = q.ExecContext(ctx, `SAVEPOINT layout_slot`); err != nil {
			return err
		}
	}
	_, err = q.ExecContext(ctx, `INSERT INTO home_layouts (`+layoutInsertCols+`) VALUES ($1, $2, $2, $3, $4, $5, $6, 0, $7, $8)`,
		string(l.ID), micro(l.CreatedAt), string(l.CreatedBy), string(l.UserID), l.Page, l.Name, l.Slot, raw)
	if err != nil && inTx {
		_, _ = q.ExecContext(ctx, `ROLLBACK TO SAVEPOINT layout_slot`)
	}
	switch {
	case isUnique(err, "home_layouts_user_page_slot_key"):
		return ErrSlotTaken
	case isUnique(err, "home_layouts_user_page_name_key"):
		return domain.Conflict("a saved layout already has that name")
	}
	if err == nil && inTx {
		_, err = q.ExecContext(ctx, `RELEASE SAVEPOINT layout_slot`)
	}
	return err
}

func (s PG) UpdateLayout(ctx context.Context, l Layout) error {
	raw, err := encodeWidgets(l.Widgets)
	if err != nil {
		return err
	}
	var id string
	err = s.q(ctx).QueryRowContext(ctx, `UPDATE home_layouts SET name = $1, widgets = $2, updated_at = $3 WHERE id = $4 AND user_id = $5 RETURNING id`,
		l.Name, raw, micro(l.UpdatedAt), string(l.ID), string(l.UserID)).Scan(&id)
	if isUnique(err, "home_layouts_user_page_name_key") {
		return domain.Conflict("a saved layout already has that name")
	}
	return notFound(err)
}

func (s PG) DeleteLayout(ctx context.Context, user, id domain.ID) error {
	var gone string
	return notFound(s.q(ctx).QueryRowContext(ctx, `DELETE FROM home_layouts WHERE id = $1 AND user_id = $2 RETURNING id`, string(id), string(user)).Scan(&gone))
}

func (s PG) SetDefault(ctx context.Context, user domain.ID, page string, id domain.ID, at time.Time) error {
	run := func(q audit.Querier) error {
		if _, err := q.ExecContext(ctx, `UPDATE home_layouts SET is_default = 0, updated_at = $1 WHERE user_id = $2 AND page = $3 AND is_default = 1`, micro(at), string(user), page); err != nil {
			return err
		}
		if id.IsZero() {
			return nil
		}
		var marked string
		return notFound(q.QueryRowContext(ctx, `UPDATE home_layouts SET is_default = 1, updated_at = $1 WHERE id = $2 AND user_id = $3 AND page = $4 RETURNING id`, micro(at), string(id), string(user), page).Scan(&marked))
	}
	if tx := audit.Tx(ctx, s.DB); tx != nil {
		return run(tx)
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := run(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// notFound maps a RETURNING query that touched no row to ErrNotFound.
func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func (s PG) RoleLayout(ctx context.Context, role domain.Role, page string) (RoleLayout, bool, error) {
	page = rolePage(page)
	var raw, by string
	var at int64
	var err error
	// Home stays on role_layouts, keyed by role alone, so a core that has not restarted
	// still reads it with SELECT ... WHERE role = $1.
	if page == HomePage {
		err = s.q(ctx).QueryRowContext(ctx, `SELECT widgets, updated_at, updated_by FROM role_layouts WHERE role = $1`, string(role)).Scan(&raw, &at, &by)
	} else {
		err = s.q(ctx).QueryRowContext(ctx, `SELECT widgets, updated_at, updated_by FROM role_page_layouts WHERE role = $1 AND page = $2`, string(role), page).Scan(&raw, &at, &by)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return RoleLayout{}, false, nil
	}
	if err != nil {
		return RoleLayout{}, false, err
	}
	w, err := decodeWidgets(raw)
	if err != nil {
		return RoleLayout{}, false, err
	}
	return RoleLayout{Role: role, Page: page, Widgets: w, UpdatedAt: fromMicro(at), UpdatedBy: domain.ID(by)}, true, nil
}

func (s PG) PutRoleLayout(ctx context.Context, l RoleLayout) error {
	raw, err := encodeWidgets(l.Widgets)
	if err != nil {
		return err
	}
	page := rolePage(l.Page)
	// Home writes the statement the previous core runs: INSERT ... ON CONFLICT (role).
	if page == HomePage {
		_, err = s.q(ctx).ExecContext(ctx, `INSERT INTO role_layouts (role, updated_at, updated_by, widgets) VALUES ($1, $2, $3, $4)
		ON CONFLICT (role) DO UPDATE SET updated_at = excluded.updated_at, updated_by = excluded.updated_by, widgets = excluded.widgets`,
			string(l.Role), micro(l.UpdatedAt), string(l.UpdatedBy), raw)
		return err
	}
	_, err = s.q(ctx).ExecContext(ctx, `INSERT INTO role_page_layouts (role, page, updated_at, updated_by, widgets) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (role, page) DO UPDATE SET updated_at = excluded.updated_at, updated_by = excluded.updated_by, widgets = excluded.widgets`,
		string(l.Role), page, micro(l.UpdatedAt), string(l.UpdatedBy), raw)
	return err
}

func (s PG) Prefs(ctx context.Context, user domain.ID) (Prefs, bool, error) {
	var raw string
	err := s.q(ctx).QueryRowContext(ctx, `SELECT prefs FROM user_preferences WHERE user_id = $1`, string(user)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return Prefs{}, false, nil
	}
	if err != nil {
		return Prefs{}, false, err
	}
	var p Prefs
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return Prefs{}, false, err
	}
	return p, true, nil
}

// EventReminderDays is the user's own event reminder lead times from My settings, for
// the calendar's reminder job. ok is false when the user hasn't set any.
func (s PG) EventReminderDays(ctx context.Context, user domain.ID) ([]int, bool, error) {
	p, found, err := s.Prefs(ctx, user)
	if err != nil || !found || p.Settings == nil || p.Settings.EventReminderDays == nil {
		return nil, false, err
	}
	return p.Settings.EventReminderDays, true, nil
}

// DeadlineReminderDays is the user's own deadline reminder lead times from My settings,
// which new deadlines they're responsible for take. ok is false when the user hasn't
// set any.
func (s PG) DeadlineReminderDays(ctx context.Context, user domain.ID) ([]int, bool, error) {
	p, found, err := s.Prefs(ctx, user)
	if err != nil || !found || p.Settings == nil || p.Settings.DeadlineReminderDays == nil {
		return nil, false, err
	}
	return p.Settings.DeadlineReminderDays, true, nil
}

func (s PG) PutPrefs(ctx context.Context, user domain.ID, p Prefs, at time.Time) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = s.q(ctx).ExecContext(ctx, `INSERT INTO user_preferences (user_id, updated_at, prefs) VALUES ($1, $2, $3)
		ON CONFLICT (user_id) DO UPDATE SET updated_at = excluded.updated_at, prefs = excluded.prefs`, string(user), micro(at), string(raw))
	return err
}

func (s PG) NotificationPrefs(ctx context.Context, user domain.ID) ([]NotificationPref, error) {
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT kind, (in_app = 1), (email = 1) FROM notification_preferences WHERE user_id = $1 ORDER BY kind`, string(user))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NotificationPref
	for rows.Next() {
		var p NotificationPref
		if err := rows.Scan(&p.Kind, &p.InApp, &p.Email); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s PG) PutNotificationPrefs(ctx context.Context, user domain.ID, prefs []NotificationPref, at time.Time) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM notification_preferences WHERE user_id = $1`, string(user)); err != nil {
		return err
	}
	for _, p := range prefs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO notification_preferences (user_id, kind, updated_at, in_app, email)
			VALUES ($1, $2, $3, CASE WHEN $4 THEN 1 ELSE 0 END, CASE WHEN $5 THEN 1 ELSE 0 END)`,
			string(user), p.Kind, micro(at), p.InApp, p.Email); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s PG) InsertProblem(ctx context.Context, r ProblemReport) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO problem_reports (id, created_at, updated_at, created_by, user_id, page, message) VALUES ($1, $2, $2, $3, $4, $5, $6)`,
		string(r.ID), micro(r.CreatedAt), string(r.CreatedBy), string(r.UserID), r.Page, r.Message)
	return err
}

func (s PG) Problems(ctx context.Context) ([]ProblemReport, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, created_at, updated_at, created_by, user_id, page, message FROM problem_reports ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ProblemReport
	for rows.Next() {
		var r ProblemReport
		var id, by, user string
		var c, u int64
		if err := rows.Scan(&id, &c, &u, &by, &user, &r.Page, &r.Message); err != nil {
			return nil, err
		}
		r.ID, r.CreatedAt, r.UpdatedAt, r.CreatedBy, r.UserID = domain.ID(id), fromMicro(c), fromMicro(u), domain.ID(by), domain.ID(user)
		out = append(out, r)
	}
	return out, rows.Err()
}

// Profile is one user's profile row (phone, initials, picture).
func (s PG) Profile(ctx context.Context, user domain.ID) (Profile, bool, error) {
	var pr Profile
	var at int64
	var pic string
	err := audit.Conn(ctx, s.DB).QueryRowContext(ctx, `SELECT updated_at, phone, initials, picture_type, picture FROM user_profiles WHERE user_id = $1`, string(user)).
		Scan(&at, &pr.Phone, &pr.Initials, &pr.PictureType, &pic)
	if errors.Is(err, sql.ErrNoRows) {
		return Profile{}, false, nil
	}
	if err != nil {
		return Profile{}, false, err
	}
	if pic != "" {
		if pr.Picture, err = base64.StdEncoding.DecodeString(pic); err != nil {
			return Profile{}, false, err
		}
	}
	pr.UserID, pr.UpdatedAt = user, fromMicro(at)
	return pr, true, nil
}

// PutProfile writes one profile row inside the audit transaction in ctx.
func (s PG) PutProfile(ctx context.Context, pr Profile) error {
	_, err := audit.Conn(ctx, s.DB).ExecContext(ctx, `INSERT INTO user_profiles (user_id, updated_at, phone, initials, picture_type, picture) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (user_id) DO UPDATE SET updated_at = excluded.updated_at, phone = excluded.phone, initials = excluded.initials,
		picture_type = excluded.picture_type, picture = excluded.picture`,
		string(pr.UserID), micro(pr.UpdatedAt), pr.Phone, pr.Initials, pr.PictureType, base64.StdEncoding.EncodeToString(pr.Picture))
	return err
}
