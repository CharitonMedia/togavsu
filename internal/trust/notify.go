package trust

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/smtp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
	"github.com/CharitonMedia/togavsu/internal/settings"
	"github.com/CharitonMedia/togavsu/internal/smtpsend"
)

// canSee applies the service's trust read rule to u as if u made the request. A user
// whose roles do not parse sees nothing.
func (s *Service) canSee(ctx context.Context, u domain.User, matter domain.ID) (bool, error) {
	roles, err := domain.ParseRoles(u.Roles)
	if err != nil {
		return false, nil
	}
	r := &readable{s: s, who: domain.Principal{UserID: u.ID, Roles: roles}, seen: map[domain.ID]bool{}}
	return r.ok(ctx, matter)
}

// activeUser reads id; ok is false when the user is missing or deactivated.
func (s *Service) activeUser(ctx context.Context, id domain.ID) (domain.User, bool, error) {
	if id.IsZero() {
		return domain.User{}, false, nil
	}
	u, err := s.users.Get(ctx, id)
	if err != nil {
		if isNotFound(err) {
			return domain.User{}, false, nil
		}
		return domain.User{}, false, err
	}
	return u, u.Active, nil
}

// flagRecipients is every active admin and the matter's active responsible attorney who
// may read the matter's trust records. PRD 8.4 and 8.17: they get the below-zero
// notification and email.
func (s *Service) flagRecipients(ctx context.Context, matter domain.Matter) ([]domain.User, error) {
	page, err := s.users.List(ctx, repository.Filter{})
	if err != nil {
		return nil, err
	}
	seen := map[domain.ID]bool{}
	var out []domain.User
	add := func(u domain.User) error {
		seen[u.ID] = true
		roles, err := domain.ParseRoles(u.Roles)
		p := domain.Principal{Roles: roles}
		if err != nil || !(p.HasRole(domain.RoleAdmin) || p.HasRole(domain.RoleAttorney) || p.HasRole(domain.RoleStaff)) {
			return nil
		}
		ok, err := s.canSee(ctx, u, matter.ID)
		if err != nil || !ok {
			return err
		}
		out = append(out, u)
		return nil
	}
	for _, u := range page.Items {
		if !u.Active || seen[u.ID] {
			continue
		}
		roles, err := domain.ParseRoles(u.Roles)
		if err != nil {
			continue
		}
		if (domain.Principal{Roles: roles}).HasRole(domain.RoleAdmin) {
			if err := add(u); err != nil {
				return nil, err
			}
		}
	}
	if !seen[matter.ResponsibleAttorneyID] {
		// A deactivated attorney gets neither the notification nor the email.
		u, ok, err := s.activeUser(ctx, matter.ResponsibleAttorneyID)
		if err != nil {
			return nil, err
		}
		if ok {
			if err := add(u); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func isNotFound(err error) bool {
	return notFound(err, "") != err
}

// flagAddresses is the recipients' email plus trust.flag_email_extra, once each, in
// order.
func (s *Service) flagAddresses(ctx context.Context, people []domain.User) []string {
	seen := map[string]bool{}
	var order []string
	add := func(a string) {
		a = trimmed(a)
		k := strings.ToLower(a)
		if a == "" || !strings.Contains(a, "@") || seen[k] {
			return
		}
		seen[k] = true
		order = append(order, a)
	}
	for _, u := range people {
		add(u.Email)
	}
	for _, a := range strings.FieldsFunc(s.setting(ctx, "trust.flag_email_extra"), func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\n'
	}) {
		add(a)
	}
	return order
}

// noticeWanted reads user's tick on My settings for one of trust's kinds.
func (s *Service) noticeWanted(ctx context.Context, user domain.ID, kind, channel string) (bool, error) {
	if s.NoticeWanted == nil {
		return channel == "in_app", nil
	}
	return s.NoticeWanted(ctx, user, kind, channel)
}

func (s *Service) notify(ctx context.Context, who domain.Principal, user domain.ID, kind, title, link string, matter domain.ID) error {
	id, err := s.newID()
	if err != nil {
		return err
	}
	now := s.now()
	var m any
	if !matter.IsZero() {
		m = string(matter)
	}
	_, err = s.q(ctx).ExecContext(ctx, `INSERT INTO notifications (id, created_at, updated_at, created_by, user_id, kind, title, link, matter_id, read_at) VALUES ($1,$2,$2,$3,$4,$5,$6,$7,$8,0)`,
		string(id), micro(now), string(actorID(who)), string(user), kind, title, link, m)
	return err
}

func (s *Service) queueMail(ctx context.Context, who domain.Principal, kind string, record domain.ID, to, subject, body string) error {
	id, err := s.newID()
	if err != nil {
		return err
	}
	_, err = s.q(ctx).ExecContext(ctx, `INSERT INTO mail_outbox (id, created_at, updated_at, created_by, kind, record_id, to_address, subject, body) VALUES ($1,$2,$2,$3,$4,$5,$6,$7,$8)`,
		string(id), micro(s.now()), string(actorID(who)), kind, string(record), to, subject, body)
	return err
}

// Section 8.9 notifications live here because trust is the first core event that notifies
// (AC-021).
// ponytail: ceiling: the notifications table, its routes and Mark all read sit in the trust
// package; the shell bell and nav/context badge are not wired. Upgrade path: move
// notify, Notifications, UnreadCount, MarkRead and MarkAllRead to the shell package
// unchanged. Trigger: the ui assignment adds the header bell or a second notifying domain.

// Notifications lists the caller's own notifications, newest first. read filters by read
// state when set. A notification about a matter the caller can no longer see is absent.
func (s *Service) Notifications(ctx context.Context, who domain.Principal, read *bool, cursor string, limit int) (Page[Notification], error) {
	if who.UserID.IsZero() {
		return Page[Notification]{}, domain.Unauthenticated("sign in is required")
	}
	limit, err := s.pageLimit(ctx, limit)
	if err != nil {
		return Page[Notification]{}, err
	}
	withNext := limit + 1
	rows, err := s.ownNotifications(ctx, who, notificationSelection{read: read, cursor: cursor, limit: &withNext})
	if err != nil {
		return Page[Notification]{}, err
	}
	page := Page[Notification]{Limit: limit, Items: rows}
	if len(rows) > limit {
		page.Items, page.NextCursor = rows[:limit], string(rows[limit-1].ID)
	}
	return page, nil
}

// UnreadCount is the bell count: the caller's own unread notifications they may see.
func (s *Service) UnreadCount(ctx context.Context, who domain.Principal) (int, error) {
	if who.UserID.IsZero() {
		return 0, domain.Unauthenticated("sign in is required")
	}
	unread := false
	rows, err := s.ownNotifications(ctx, who, notificationSelection{read: &unread})
	return len(rows), err
}

type notificationSelection struct {
	read       *bool
	id         domain.ID
	cursor     string
	limit      *int // visible rows; nil means all matching rows
	lockSource bool // a mutation needs the current source through commit
}

// ownNotification uses the primary key and recipient, without reading any other notices.
func (s *Service) ownNotification(ctx context.Context, who domain.Principal, id domain.ID, lockSource bool) (Notification, error) {
	if who.UserID.IsZero() {
		return Notification{}, domain.Unauthenticated("sign in is required")
	}
	if id.IsZero() {
		return Notification{}, domain.NotFound("notification")
	}
	rows, err := s.ownNotifications(ctx, who, notificationSelection{id: id, lockSource: lockSource})
	if err != nil {
		return Notification{}, err
	}
	if len(rows) == 0 {
		return Notification{}, domain.NotFound("notification")
	}
	return rows[0], nil
}

func (s *Service) ownNotifications(ctx context.Context, who domain.Principal, q notificationSelection) ([]Notification, error) {
	// Visibility can consult settings, including the client matter access
	// window. A notification mutation already holds its SQL connection.
	tx := audit.Tx(ctx, s.db)
	ctx = db.SettingsReadInTx(ctx, s.db, tx)
	if q.lockSource {
		if tx == nil {
			return nil, errors.New("trust: notice recipient locking requires the mutation transaction")
		}
		// Keep roles, active status and the linked contact stable through
		// the whole write. Grants added after request authentication never
		// upgrade that principal; revoked roles fail closed.
		var stored string
		var err error
		if s.NoticeRecipientRoles != nil {
			stored, err = s.NoticeRecipientRoles(ctx, who.UserID)
		} else {
			var u domain.User
			u, err = s.users.Get(ctx, who.UserID)
			if err == nil && !u.Active {
				err = sql.ErrNoRows
			}
			stored = u.Roles
		}
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, repository.ErrNotFound) {
			return nil, domain.Unauthenticated("sign in is required")
		}
		if err != nil {
			return nil, err
		}
		current, err := domain.ParseRoles(stored)
		if err != nil {
			return nil, domain.Forbidden("the notification recipient's role changed")
		}
		for _, role := range who.Roles {
			if !slices.Contains(current, role) {
				return nil, domain.Forbidden("the notification recipient's role changed")
			}
		}
	}
	// Scope, read state and cursor narrow the SQL first. Advance the raw keyset
	// past hidden records without letting them count towards the visible limit.
	batch := domain.APIPageSizeDefault
	if q.limit != nil {
		batch = max(batch, min(*q.limit, domain.APIMaxPageSize))
	}
	matterReadable := s.noticeMatterReadable(ctx, who, q.lockSource)
	var pasuChecker func([]string) (map[string]bool, error)
	var pasuPrepared bool
	out := []Notification{}
	for {
		raw, err := s.notificationRows(ctx, who.UserID, q, batch)
		if err != nil {
			return nil, err
		}
		if len(raw) == 0 {
			return out, nil
		}
		var links []string
		if s.PasuNoticesVisible != nil {
			for _, n := range raw {
				if n.nativePasu {
					links = append(links, n.Link)
				}
			}
		}
		var allowed map[string]bool
		if len(links) > 0 {
			if !pasuPrepared {
				pasuChecker = s.PasuNoticesVisible(ctx, who, q.lockSource)
				pasuPrepared = true
			}
			if pasuChecker != nil {
				allowed, err = pasuChecker(links)
				if err != nil {
					return nil, err
				}
			}
		}
		candidates := make([]Notification, 0, len(raw))
		for _, n := range raw {
			if !n.nativePasu || allowed[n.Link] {
				candidates = append(candidates, n)
			}
		}
		rows, err := matterReadable(candidates)
		if err != nil {
			return nil, err
		}
		for _, n := range rows {
			out = append(out, n)
			if q.limit != nil && len(out) == *q.limit {
				return out, nil
			}
		}
		if len(raw) < batch || !q.id.IsZero() {
			return out, nil
		}
		q.cursor = string(raw[len(raw)-1].ID)
	}
}

// Notice kind cannot silently carry the trust policy into ordinary matter mail.
// Native financial notices keep their existing policy. Older user-created kinds
// that collided with a native name are still ordinary, as their creation audit
// records show. An ordinary recipient can be a client with current matter access.
func (s *Service) noticeMatterReadable(ctx context.Context, who domain.Principal, lock bool) func([]Notification) ([]Notification, error) {
	checked := make(map[domain.ID]bool)
	views := make(map[domain.ID]domain.MatterView)
	var matter func([]domain.ID) (map[domain.ID]domain.MatterView, error)
	return func(batch []Notification) ([]Notification, error) {
		var ids []domain.ID
		for _, n := range batch {
			if n.matterID.IsZero() || checked[n.matterID] {
				continue
			}
			checked[n.matterID] = true
			ids = append(ids, n.matterID)
		}
		if len(ids) > 0 {
			if matter == nil {
				if s.NoticeMatterViews != nil {
					var err error
					matter, err = s.NoticeMatterViews(ctx, who, lock)
					if err != nil {
						return nil, err
					}
				} else {
					matter = func(ids []domain.ID) (map[domain.ID]domain.MatterView, error) {
						return s.standaloneNoticeMatterViews(ctx, who, ids)
					}
				}
			}
			batchViews, err := matter(ids)
			if err != nil {
				return nil, err
			}
			maps.Copy(views, batchViews)
		}
		var out []Notification
		for _, n := range batch {
			if n.matterID.IsZero() {
				out = append(out, n)
				continue
			}
			view, ok := views[n.matterID]
			if !ok {
				continue
			}
			allowed, err := s.noticeKindReadable(ctx, who, n, view)
			if err != nil {
				return nil, err
			}
			if allowed {
				out = append(out, n)
			}
		}
		return out, nil
	}
}

func (s *Service) standaloneNoticeMatterViews(ctx context.Context, p domain.Principal, ids []domain.ID) (map[domain.ID]domain.MatterView, error) {
	if s.policy.Matters == nil {
		return nil, domain.ErrMatterReader
	}
	out := make(map[domain.ID]domain.MatterView, len(ids))
	for _, id := range ids {
		view, err := s.policy.Matters.View(ctx, p, id)
		if err == nil {
			out[id] = view
			continue
		}
		var problem *domain.APIError
		if !errors.Is(err, repository.ErrNotFound) &&
			(!errors.As(err, &problem) || (problem.HTTPStatus() != http.StatusUnauthorized &&
				problem.HTTPStatus() != http.StatusForbidden && problem.HTTPStatus() != http.StatusNotFound)) {
			return nil, err
		}
	}
	return out, nil
}

func (s *Service) noticeKindReadable(ctx context.Context, who domain.Principal, n Notification, view domain.MatterView) (bool, error) {
	access := domain.AccessInput{Resource: domain.ResMatter, Action: domain.ActionRead, MatterID: n.matterID,
		ClientMatter: view.ClientMatter, SharedWithClient: view.ClientMatter}
	ordinary := domain.Decide(who, access).Allow
	if !nativeFinancialNotice(n.Kind) {
		return ordinary, nil
	}
	// Native financial kinds keep the accepted notice policy. This
	// change does not grant or change access to their source records.
	access.Resource = domain.ResTrust
	financial := domain.Decide(who, access).Allow
	if ordinary == financial {
		return ordinary, nil
	}
	var generic bool
	// A generic creation writes the only title transition from empty to
	// nonempty. Identify it structurally, independent of audit provenance.
	err := s.q(ctx).QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM audit_log
		WHERE entity='notification' AND entity_id=$1 AND field='title' AND old_value='' AND new_value<>'')`, n.ID).Scan(&generic)
	if err != nil {
		return false, err
	}
	if generic {
		return ordinary, nil
	}
	return financial, nil
}

func nativeFinancialNotice(kind string) bool {
	switch kind {
	case NotifyTrustFlag, NotifyReplenish, NotifyReconcile,
		"payment_plan_failed", "payment_plan_method_unknown", "payment_plan_attention", "invoice_autopay_attention":
		return true
	default:
		return false
	}
}

// Missing creation history does not make a reserved native kind generic.
const nativePasuNoticeSQL = `(n.kind = '` + domain.PasuTaskNoticeKind + `' AND NOT EXISTS (
	SELECT 1 FROM audit_log a WHERE a.entity='notification' AND a.entity_id=n.id
		AND a.field='title' AND a.old_value='' AND a.new_value<>''
		AND a.reason ~ '^(token=[[:graph:]]+ )?(module=[[:graph:]]+ )?notification[.]created$'))`

// Dismissed native rows remain in the archive, not live notifications.
const liveNotificationSQL = ` NOT (` + nativePasuNoticeSQL + ` AND EXISTS (
	SELECT 1 FROM audit_log a WHERE a.entity='notification' AND a.entity_id=n.id
		AND a.field='removed' AND a.new_value='true'))`

const notificationColumns = `SELECT id, created_at, created_by, updated_at, user_id, kind, title, link, matter_id, read_at,` +
	nativePasuNoticeSQL + `,(` + archivedPasuNoticeSQL + `) FROM notifications n`

func (s *Service) notificationRows(ctx context.Context, user domain.ID, q notificationSelection, batch int) ([]Notification, error) {
	const selectRows = notificationColumns
	if !q.id.IsZero() {
		return audit.QueryRows(ctx, s.q(ctx), scanNotification, selectRows+` WHERE id = $1 AND user_id = $2 AND `+liveNotificationSQL, q.id, user)
	}
	where := ` WHERE user_id = $1 AND ` + liveNotificationSQL
	if q.read != nil {
		if *q.read {
			where += ` AND read_at <> 0`
		} else {
			where += ` AND read_at = 0`
		}
	}
	if q.cursor == "" {
		return audit.QueryRows(ctx, s.q(ctx), scanNotification, selectRows+where+` ORDER BY id DESC LIMIT $2`, user, batch)
	}
	return audit.QueryRows(ctx, s.q(ctx), scanNotification, selectRows+where+` AND id < $2 ORDER BY id DESC LIMIT $3`,
		user, q.cursor, batch)
}

func scanNotification(row audit.RowScanner) (Notification, error) {
	var n Notification
	var created, updated, read int64
	var matter *string
	if err := row.Scan(&n.ID, &created, &n.CreatedBy, &updated, &n.UserID, &n.Kind, &n.Title, &n.Link, &matter, &read, &n.nativePasu, &n.archivedPasu); err != nil {
		return Notification{}, err
	}
	n.CreatedAt, n.UpdatedAt = fromMicro(created), fromMicro(updated)
	if read != int64(0) {
		t := fromMicro(read)
		n.ReadAt = &t
	}
	if matter != nil {
		n.matterID = domain.ID(*matter)
	}
	return n, nil
}

// Sender delivers one system mail.
type Sender interface {
	Send(ctx context.Context, to, subject, body string) error
}

// OutboxSender receives the full outbox row (id and kind) for CORE-05 routing.
type OutboxSender interface {
	SendOutbox(ctx context.Context, m Mail) error
}

// PermanentMailError is a permanent delivery failure (module 422); DeliverMail records
// it on the row and does not retry.
type PermanentMailError struct{ Msg string }

func (e PermanentMailError) Error() string { return e.Msg }

// IsPermanentMail reports a PermanentMailError.
func IsPermanentMail(err error) bool {
	var p PermanentMailError
	return errors.As(err, &p)
}

// ErrNotDue is a send the mailer put off because the mail's next try isn't due yet
// (CORE-05 spreads module tries over api.webhook_window_hours) or a setting it needs
// can't be read. DeliverMail leaves the row as it is, so the skip doesn't count as a
// try.
var ErrNotDue = errors.New("trust: the mail's next try isn't due yet")

// Mail is one outbox row.
type Mail struct {
	ID       domain.ID
	Kind     string
	RecordID domain.ID
	To       string
	Subject  string
	Body     string
	SentAt   *time.Time
	Attempts int
	Error    string
	// UpdatedAt is when the row last changed, which is its last try once Attempts > 0.
	UpdatedAt time.Time
}

// Outbox lists queued system mail for record (all records when empty), oldest first.
// It is for the admin problem view and tests; it does not check a principal.
func (s *Service) Outbox(ctx context.Context, record domain.ID) ([]Mail, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, kind, record_id, to_address, subject, body, sent_at, attempts, last_error, updated_at FROM mail_outbox WHERE ($1 = '' OR record_id = $1) ORDER BY id`, string(record))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Mail
	for rows.Next() {
		var m Mail
		var sent, updated int64
		if err := rows.Scan(&m.ID, &m.Kind, &m.RecordID, &m.To, &m.Subject, &m.Body, &sent, &m.Attempts, &m.Error, &updated); err != nil {
			return nil, err
		}
		m.UpdatedAt = fromMicro(updated)
		if sent != int64(0) {
			t := fromMicro(sent)
			m.SentAt = &t
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// DeliverMail sends every unsent outbox row through sender. A failure stays queued with
// its error and is retried on a later run. It returns the number sent. Each row is sent
// under a row lock held through the send and the write of its result, so two cores
// draining at once never both send it: the second skips a row the first holds, and
// sees the first's result if it reads the row after that.
// ponytail: ceiling: the outbox has no backoff or attempt cap of its own; the core
// calls it on its schedule and the sender decides when a row is due. The system mailer
// spaces email module tries over api.webhook_window_hours and caps them at
// api.webhook_attempts before SMTP, and mail the module may hold waits for its answer
// (CORE-05). Mail that only goes by SMTP gets no backoff and no cap: a failed row is
// tried again on every run. Upgrade path: the Postgres job queue owns retries with
// backoff. Trigger: the job queue ships (PRD section 6).
func (s *Service) DeliverMail(ctx context.Context, sender Sender) (int, error) {
	pending, err := s.Outbox(ctx, "")
	if err != nil {
		return 0, err
	}
	var sent int
	for _, m := range pending {
		if m.SentAt != nil {
			continue
		}
		if ctx.Err() != nil {
			// Shutting down: the rows not yet tried stay as they are for the next run.
			return sent, ctx.Err()
		}
		deliver := s.deliverRow
		if m.Kind == "module_egress_denied" {
			deliver = s.deliverEgressMail
		}
		ok, err := deliver(ctx, sender, m)
		if err != nil {
			return sent, err
		}
		if ok {
			sent++
		}
	}
	return sent, nil
}

// deliverRow sends one outbox row under a row lock held through the send and the
// write of its result, as deliverEgressMail does. The row is read again under the
// lock, so the sender sees its current attempts, error and last try. A row another
// drain has locked is skipped: that drain sends it and records the result.
func (s *Service) deliverRow(ctx context.Context, sender Sender, m Mail) (bool, error) {
	durable := context.WithoutCancel(ctx)
	tx, err := s.db.BeginTx(durable, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var sentAt, updated int64
	err = tx.QueryRowContext(durable, `SELECT sent_at, attempts, last_error, updated_at FROM mail_outbox WHERE id = $1 FOR UPDATE SKIP LOCKED`, string(m.ID)).Scan(&sentAt, &m.Attempts, &m.Error, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil // another drain holds the row
	}
	if err != nil {
		return false, err
	}
	if sentAt != int64(0) {
		return false, nil
	}
	m.UpdatedAt = fromMicro(updated)
	now := micro(s.now())
	var sendErr error
	if os, ok := sender.(OutboxSender); ok {
		sendErr = os.SendOutbox(ctx, m)
	} else {
		sendErr = sender.Send(ctx, m.To, m.Subject, m.Body)
	}
	if errors.Is(sendErr, ErrNotDue) {
		return false, nil // the deferred rollback leaves the row as it was
	}
	// The result is written with durable, so a send cut off by ctx's deadline or
	// cancellation is still recorded and the admin sees why the row is waiting, and a
	// message the server took is marked sent even when shutdown cancels ctx now;
	// otherwise the next start would send it a second time. A permanent failure (module
	// 422) is marked sent so DeliverMail does not retry it (CORE-05).
	switch {
	case sendErr == nil:
		_, err = tx.ExecContext(durable, `UPDATE mail_outbox SET attempts = attempts + 1, sent_at = $1, last_error = '', updated_at = $1 WHERE id = $2`, now, string(m.ID))
	case IsPermanentMail(sendErr):
		_, err = tx.ExecContext(durable, `UPDATE mail_outbox SET attempts = attempts + 1, sent_at = $1, last_error = $2, updated_at = $1 WHERE id = $3`, now, sendErr.Error(), string(m.ID))
	default:
		_, err = tx.ExecContext(durable, `UPDATE mail_outbox SET attempts = attempts + 1, last_error = $1, updated_at = $2 WHERE id = $3`, sendErr.Error(), now, string(m.ID))
	}
	if err != nil {
		return false, err
	}
	return sendErr == nil, tx.Commit()
}

// SMTP sends through the admin's mail.smtp_* settings, read on every send so a change
// applies without a restart.
type SMTP struct {
	Settings *settings.Registry
}

// Send implements Sender.
func (m SMTP) Send(ctx context.Context, to, subject, body string) error {
	get := func(k string) string {
		v, _ := m.Settings.Get(ctx, k)
		return v
	}
	host, from := get("mail.smtp_host"), get("mail.smtp_from")
	if host == "" || from == "" {
		return fmt.Errorf("trust: system mail is not configured (mail.smtp_host and mail.smtp_from)")
	}
	port := get("mail.smtp_port")
	if _, err := strconv.Atoi(port); err != nil {
		return fmt.Errorf("trust: system mail is not configured (mail.smtp_port)")
	}
	var auth smtp.Auth
	if user := get("mail.smtp_username"); user != "" {
		auth = smtp.PlainAuth("", user, get("mail.smtp_password"), host)
	}
	msg := "From: " + from + "\r\nTo: " + to + "\r\nSubject: " + headerSafe(subject) +
		"\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + strings.ReplaceAll(body, "\n", "\r\n")
	limit, err := time.ParseDuration(get("mail.smtp_timeout_seconds") + "s")
	if err != nil {
		return fmt.Errorf("trust: system mail is not configured (mail.smtp_timeout_seconds)")
	}
	// A failed read of mail.smtp_security must not become "" (auto): that could turn an
	// explicit implicit_tls into STARTTLS or plaintext. The registry supplies the default
	// when nothing is stored, so an error here is a real failure.
	security, err := m.Settings.Get(ctx, "mail.smtp_security")
	if err != nil {
		return fmt.Errorf("trust: read mail.smtp_security: %w", err)
	}
	// A saved blank is an error, not auto; the mail waits until an admin picks a value.
	if _, err := smtpsend.ImplicitTLS(security, port); errors.Is(err, smtpsend.ErrSecurityBlank) {
		return fmt.Errorf("trust: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return smtpsend.Send(ctx, net.JoinHostPort(host, port), security, get("mail.smtp_starttls") != "false", auth, from, []string{to}, []byte(msg))
}

func headerSafe(s string) string {
	return strings.NewReplacer("\r", " ", "\n", " ").Replace(s)
}

// PasuNoticeSourceReadable is the live event guard, independent of the
// live bell's dismissal filter. It accepts only the original recipient
// while the canonical source and board remain visible.
func (s *Service) PasuNoticeSourceReadable(ctx context.Context, who domain.Principal, id domain.ID) bool {
	if s.PasuNoticesVisible == nil || who.UserID.IsZero() {
		return false
	}
	rows, err := audit.QueryRows(ctx, s.q(ctx), scanNotification, notificationColumns+
		` WHERE n.id=$1 AND n.user_id=$2 AND `+nativePasuNoticeSQL, id, who.UserID)
	if err != nil || len(rows) == 0 {
		return false
	}
	check := s.PasuNoticesVisible(ctx, who, false)
	if check == nil {
		return false
	}
	link := rows[0].Link
	visible, err := check([]string{link})
	return err == nil && visible[link]
}

// Notification is one of the caller's own notifications. Another user's id, or one about
// a matter the caller can no longer see, is not found.
func (s *Service) Notification(ctx context.Context, who domain.Principal, id domain.ID) (Notification, error) {
	return s.ownNotification(ctx, who, id, false)
}

// DeleteNotification removes ordinary notices. For a native Pasu notice it
// dismisses the bell alert without deleting the historical notice or its events.
func (s *Service) DeleteNotification(ctx context.Context, who domain.Principal, id domain.ID) error {
	_, err := s.tx(ctx, func(ctx context.Context) error {
		n, err := s.ownNotification(ctx, who, id, true)
		if err != nil {
			return err
		}
		var found domain.ID
		if n.nativePasu {
			active, err := s.lockUndismissedNotice(ctx, who.UserID, n.ID)
			if err != nil {
				return err
			}
			if !active {
				return domain.NotFound("notification")
			}
			recordType := domain.PasuNoticeEventRecord
			if s.PasuNoticeDeletionRecord != nil {
				switch kind := s.PasuNoticeDeletionRecord(n.Link); kind {
				case domain.PasuTaskNoticeDeletionRecord, domain.PasuInboxNoticeDeletionRecord:
					recordType = kind
				}
			}
			return s.recordPasuNotificationChange(ctx, who, n.ID, recordType, "removed", domain.PasuNoticeDeletedEvent, "Notification dismissed")
		}
		if err := s.q(ctx).QueryRowContext(ctx, `DELETE FROM notifications WHERE id = $1 AND user_id = $2 RETURNING id`,
			n.ID, who.UserID).Scan(&found); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return domain.NotFound("notification")
			}
			return err
		}
		return s.record(ctx, who, "notification", found, "title", n.Title, "", "notification.deleted")
	})
	return err
}

// SendNotification is a module or an admin notifying one active user (PRD 8.9: modules
// send notifications through the API). The link must be a path on this site, so a
// notification can't send its reader elsewhere. It names no matter, so it shows no
// matter's data; a module that wants a matter linked puts its own tab in the link.
func (s *Service) SendNotification(ctx context.Context, who domain.Principal, user domain.ID, kind, title, link string) (Notification, error) {
	if who.Source != domain.SourceModule && !who.HasRole(domain.RoleAdmin) {
		return Notification{}, domain.Forbidden("only a module or an admin sends notifications")
	}
	kind, title, link = strings.TrimSpace(kind), strings.TrimSpace(title), strings.TrimSpace(link)
	if kind == domain.PasuTaskNoticeKind {
		return Notification{}, domain.Invalid("kind", "This kind is reserved for native Pasu notices.")
	}
	// The request body is already size-bounded; these are shape rules, not limits.
	switch {
	case kind == "" || strings.ContainsAny(kind, " \r\n"):
		return Notification{}, domain.Invalid("kind", "kind is required, one word")
	case title == "" || strings.ContainsAny(title, "\r\n"):
		return Notification{}, domain.Invalid("title", "title is one line")
	case !strings.HasPrefix(link, "/") || strings.HasPrefix(link, "//") || strings.ContainsAny(link, "\\\r\n"):
		return Notification{}, domain.Invalid("link", "link is a path on this site, such as /m/module-id/page")
	}
	u, ok, err := s.activeUser(ctx, user)
	if err != nil {
		return Notification{}, err
	}
	if !ok {
		return Notification{}, domain.Invalid("user_id", "the recipient is not an active user")
	}
	id, err := s.newID()
	if err != nil {
		return Notification{}, err
	}
	now := s.now()
	_, err = s.tx(ctx, func(ctx context.Context) error {
		if _, err := s.q(ctx).ExecContext(ctx, `INSERT INTO notifications (id, created_at, updated_at, created_by, user_id, kind, title, link, matter_id, read_at) VALUES ($1,$2,$2,$3,$4,$5,$6,$7,NULL,0)`,
			string(id), micro(now), string(actorID(who)), string(u.ID), kind, title, link); err != nil {
			return err
		}
		return s.record(ctx, who, "notification", id, "title", "", title, "notification.created")
	})
	if err != nil {
		return Notification{}, err
	}
	return Notification{ID: id, CreatedAt: now, CreatedBy: actorID(who), UpdatedAt: now, UserID: u.ID, Kind: kind, Title: title, Link: link}, nil
}
