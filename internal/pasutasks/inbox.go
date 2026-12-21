package pasutasks

import (
	"context"
	"database/sql"
	"errors"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

const inboxColumns = `id,task_id,sender_id,recipient_id,created_at,accepted_at,accepted_task_version`

func scanInbox(row audit.RowScanner) (InboxItem, error) {
	var item InboxItem
	var created int64
	var accepted *int64
	err := row.Scan(&item.ID, &item.TaskID, &item.SenderID, &item.RecipientID, &created, &accepted, &item.AcceptedTaskVersion)
	if err != nil {
		return InboxItem{}, err
	}
	item.CreatedAt = formatTime(created)
	if accepted != nil {
		v := formatTime(*accepted)
		item.AcceptedAt = &v
	}
	return item, nil
}

func (s *Service) gate(ctx context.Context) error {
	if s.RequireInbox == nil {
		return domain.Forbidden("Pasu inbox writes are not enabled")
	}
	return s.RequireInbox(ctx)
}

// Inbox defaults to the authorized user's recipient view. Admin can inspect
// another recipient's inbox, but inspection does not grant acceptance authority.
func (s *Service) Inbox(ctx context.Context, p domain.Principal, recipient, cursor domain.ID, size int) (Page[InboxItem], error) {
	if err := authorize(p, inboxRead); err != nil {
		return Page[InboxItem]{}, err
	}
	if recipient == "" {
		recipient = p.UserID
	}
	recipient, err := idFor("recipient_id", recipient)
	if err != nil {
		return Page[InboxItem]{}, err
	}
	if recipient != p.UserID && !p.HasRole(domain.RoleAdmin) {
		return Page[InboxItem]{}, domain.NotFound("inbox")
	}
	limit, cursor, err := bounds(size, cursor)
	if err != nil {
		return Page[InboxItem]{}, err
	}
	rows, err := audit.QueryRows(ctx, s.q(ctx), scanInbox, `SELECT `+inboxColumns+` FROM pasu_inbox
		WHERE recipient_id=$1 AND ($2='' OR id<$2) ORDER BY id DESC LIMIT $3`, recipient, cursor, limit+1)
	if err != nil {
		return Page[InboxItem]{}, err
	}
	return paged(rows, limit, func(i InboxItem) domain.ID { return i.ID }), nil
}

// RetainedInboxRecipients is the admin picker's authoritative list of historical
// recipient IDs. It neither grants mutations nor changes who may receive new work.
func (s *Service) RetainedInboxRecipients(ctx context.Context, p domain.Principal) ([]domain.ID, error) {
	if err := authorize(p, inboxRead); err != nil {
		return nil, err
	}
	if !p.HasRole(domain.RoleAdmin) {
		return nil, domain.Forbidden("Only an admin can inspect retained inboxes.")
	}
	return audit.QueryRows(ctx, s.q(ctx), func(r audit.RowScanner) (domain.ID, error) {
		var id domain.ID
		err := r.Scan(&id)
		return id, err
	}, "SELECT DISTINCT recipient_id FROM pasu_inbox ORDER BY recipient_id")
}

// A handoff addressed by the recipient cannot substitute for direct assignment
// authority. Sending yourself a reminder about your own assignment is still allowed.
func selfHandoffAssignment(p domain.Principal, task Task, sender, recipient domain.ID) error {
	if sender == recipient && exactID(task.AssigneeID) != recipient {
		return authorize(p, taskRead, taskWrite)
	}
	return nil
}

func (s *Service) Send(ctx context.Context, p domain.Principal, in Handoff) (InboxItem, bool, error) {
	if err := authorize(p, inboxWrite); err != nil {
		return InboxItem{}, false, err
	}
	taskID, err := idFor("task_id", in.TaskID)
	if err != nil {
		return InboxItem{}, false, err
	}
	recipient, err := idFor("recipient_id", in.RecipientID)
	if err != nil {
		return InboxItem{}, false, err
	}
	key, ok := clean(in.RequestKey, domain.PasuInboxKeyMaxChars)
	if !ok || key == "" {
		return InboxItem{}, false, domain.Invalid("request_key", "provide a request key up to 100 characters")
	}
	id, err := domain.NewID()
	if err != nil {
		return InboxItem{}, false, err
	}
	var item InboxItem
	var created bool
	err = audit.WithTx(ctx, s.Pool, func(ctx context.Context) error {
		t, err := s.task(ctx, taskID, true)
		if err != nil {
			return err
		}
		if err := s.allowMatter(ctx, p, t.MatterID); err != nil {
			return err
		}
		if err := s.gate(ctx); err != nil {
			return err
		}
		find := func() (InboxItem, error) {
			return scanInbox(s.q(ctx).QueryRowContext(ctx, `SELECT `+inboxColumns+`
				FROM pasu_inbox WHERE sender_id=$1 AND request_key=$2`, p.UserID, key))
		}
		replay := func() error {
			if item.TaskID != taskID || item.RecipientID != recipient {
				return &domain.APIError{Code: domain.CodeIdempotencyConflict, Message: "this request key already identifies a different handoff"}
			}
			return nil
		}
		item, err = find()
		if err == nil {
			return replay()
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if t.State != "open" {
			return domain.Conflict("only an open task may be sent to an inbox")
		}
		if err := selfHandoffAssignment(p, t, p.UserID, recipient); err != nil {
			return err
		}
		if err := s.activeStaff(ctx, "recipient_id", recipient); err != nil {
			return err
		}
		if s.RequireFreshInbox != nil {
			// Order new admissions, including REST/MCP forwards, against
			// disable after canonical and recipient locks. Replay is unchanged.
			if err := s.RequireFreshInbox(ctx); err != nil {
				return err
			}
		}
		item, err = scanInbox(s.q(ctx).QueryRowContext(ctx, `INSERT INTO pasu_inbox
			(id,task_id,sender_id,recipient_id,request_key,created_by,created_at,updated_at) VALUES ($1,$2,$3,$4,$5,$3,$6,$6)
			ON CONFLICT (sender_id,request_key) DO NOTHING RETURNING `+inboxColumns, id, taskID, p.UserID, recipient, key, s.Now().UnixMicro()))
		if errors.Is(err, sql.ErrNoRows) {
			// A same-sender request with this key raced on a different task.
			item, err = find()
			if err != nil {
				return err
			}
			return replay()
		}
		if err != nil {
			return err
		}
		created = true
		if err := s.record(ctx, p, "pasu_inbox", item.ID, "sent", "", "true"); err != nil {
			return err
		}
		if err := s.event(ctx, p, domain.PasuInboxEventRecord, item.ID, t.MatterID, domain.PasuInboxEventAction, "Pasu task handed off"); err != nil {
			return err
		}
		if s.Notify != nil && recipient != p.UserID {
			return s.Notify(ctx, Notice{Recipient: recipient, TaskID: taskID, ReceiptID: item.ID})
		}
		return nil
	})
	if err != nil {
		return InboxItem{}, false, err
	}
	// Sending is not inbox inspection. A repeated send retains the original
	// item identity but never reveals the recipient's acceptance receipt.
	item.AcceptedAt, item.AcceptedTaskVersion = nil, nil
	return item, created, nil
}

// Accept locks task then inbox, the same ordering as Send. A replay returns the
// recorded acceptance even if a later action has changed the task assignee.
func (s *Service) Accept(ctx context.Context, p domain.Principal, raw domain.ID, version int64) (InboxItem, error) {
	if err := authorize(p, inboxWrite); err != nil {
		return InboxItem{}, err
	}
	id, err := idFor("inbox_id", raw)
	if err != nil {
		return InboxItem{}, domain.NotFound("inbox item")
	}
	if version < domain.PasuTaskInitialVersion {
		return InboxItem{}, domain.Invalid("version", "provide the task's current version")
	}
	var item InboxItem
	err = audit.WithTx(ctx, s.Pool, func(ctx context.Context) error {
		var taskID domain.ID
		err := s.q(ctx).QueryRowContext(ctx, `SELECT task_id FROM pasu_inbox WHERE id=$1 AND recipient_id=$2`, id, p.UserID).Scan(&taskID)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NotFound("inbox item")
		}
		if err != nil {
			return err
		}
		t, err := s.task(ctx, taskID, true)
		if err != nil {
			return err
		}
		if err := s.allowMatter(ctx, p, t.MatterID); err != nil {
			return err
		}
		item, err = scanInbox(s.q(ctx).QueryRowContext(ctx, `SELECT `+inboxColumns+`
			FROM pasu_inbox WHERE id=$1 AND recipient_id=$2 FOR UPDATE`, id, p.UserID))
		if err != nil || item.AcceptedAt != nil {
			return err
		}
		if err := s.gate(ctx); err != nil {
			return err
		}
		if t.Version != version {
			return domain.Conflict(taskConflict)
		}
		if t.State != "open" {
			return domain.Conflict("only an open task may be accepted")
		}
		// Recheck under the current task lock. An old reminder is not a grant
		// to reassign a task whose ownership changed after the send.
		if err := selfHandoffAssignment(p, t, item.SenderID, item.RecipientID); err != nil {
			return err
		}
		if err := s.assign(ctx, p, t, &p.UserID); err != nil {
			return err
		}
		if s.RequireFreshInbox != nil {
			// Assignment waited for the active assignee under this
			// transaction. A disable during that wait rolls it all back.
			if err := s.RequireFreshInbox(ctx); err != nil {
				return err
			}
		}
		item, err = scanInbox(s.q(ctx).QueryRowContext(ctx, `UPDATE pasu_inbox
			SET accepted_at=$1,updated_at=$1,accepted_task_version=$2 WHERE id=$3 RETURNING `+inboxColumns, s.Now().UnixMicro(), t.Version+1, id))
		if err != nil {
			return err
		}
		if err := s.record(ctx, p, "pasu_inbox", item.ID, "accepted", "", "true"); err != nil {
			return err
		}
		return s.event(ctx, p, domain.PasuInboxEventRecord, item.ID, t.MatterID, "pasu_inbox.accepted", "Pasu handoff accepted")
	})
	if err != nil {
		return InboxItem{}, err
	}
	return item, nil
}

// CanReplayInbox rechecks the actual addressed row for this actor before a
// cached receipt is sent. It never substitutes an admin or requested recipient.
func (s *Service) CanReplayInbox(ctx context.Context, p domain.Principal, saved InboxItem, accepted bool) error {
	if err := authorize(p, inboxWrite); err != nil {
		return err
	}
	var owned bool
	err := s.q(ctx).QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pasu_inbox
		WHERE id=$1 AND task_id=$2 AND (($4 AND recipient_id=$3) OR (NOT $4 AND sender_id=$3)))`,
		saved.ID, saved.TaskID, p.UserID, accepted).Scan(&owned)
	if err != nil {
		return err
	}
	if !owned {
		return domain.NotFound("inbox item")
	}
	_, err = s.accessibleTask(ctx, p, saved.TaskID, inboxWrite)
	return err
}

// OwnInboxItem resolves one addressed notification for the authenticated recipient only.
func (s *Service) OwnInboxItem(ctx context.Context, p domain.Principal, raw domain.ID) (InboxItem, error) {
	if err := authorize(p, inboxRead); err != nil {
		return InboxItem{}, err
	}
	return s.addressedInboxItem(ctx, p, raw)
}

func (s *Service) addressedInboxItem(ctx context.Context, p domain.Principal, raw domain.ID) (InboxItem, error) {
	id, err := idFor("inbox_id", raw)
	if err != nil {
		return InboxItem{}, domain.NotFound("inbox item")
	}
	item, err := scanInbox(s.q(ctx).QueryRowContext(ctx, "SELECT "+inboxColumns+
		" FROM pasu_inbox WHERE id=$1 AND recipient_id=$2", id, p.UserID))
	if errors.Is(err, sql.ErrNoRows) {
		return InboxItem{}, domain.NotFound("inbox item")
	}
	return item, err
}

// CanReplayDelegation binds a transport receipt to the original owned handoff.
func (s *Service) CanReplayDelegation(ctx context.Context, p domain.Principal, source, task domain.ID) error {
	if err := authorize(p, inboxWrite); err != nil {
		return err
	}
	if err := s.gate(ctx); err != nil {
		return err
	}
	item, err := s.addressedInboxItem(ctx, p, source)
	if err != nil {
		return err
	}
	if item.TaskID != task {
		return domain.NotFound("inbox item")
	}
	return nil
}

// Delegate forwards an owned handoff to another active staff recipient. The
// original receipt stays intact and the canonical task is never duplicated.
func (s *Service) Delegate(ctx context.Context, p domain.Principal, raw, to domain.ID, key string) (InboxItem, bool, error) {
	if err := authorize(p, inboxWrite); err != nil {
		return InboxItem{}, false, err
	}
	item, err := s.addressedInboxItem(ctx, p, raw)
	if err != nil {
		return InboxItem{}, false, err
	}
	recipient, err := idFor("recipient_id", to)
	if err != nil {
		return InboxItem{}, false, err
	}
	if recipient == p.UserID {
		return InboxItem{}, false, domain.Invalid("recipient_id", "Choose another staff recipient.")
	}
	return s.Send(ctx, p, Handoff{TaskID: item.TaskID, RecipientID: recipient, RequestKey: key})
}
