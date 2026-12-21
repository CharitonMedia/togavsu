package trust

import (
	"context"
	"slices"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// RecordPasuNotificationCreated joins the canonical task or handoff transaction
// that inserted the native notification.
func (s *Service) RecordPasuNotificationCreated(ctx context.Context, id domain.ID) error {
	return s.recordPasuNotificationChange(ctx, domain.Principal{Source: domain.SourceSystem}, id,
		domain.PasuNoticeEventRecord, "created", domain.PasuNoticeCreatedEvent, "Notification created")
}

func (s *Service) recordPasuNotificationChange(ctx context.Context, who domain.Principal, id domain.ID, recordType, field, action, summary string) error {
	// The append-only audit holds no recipient, private link, task, matter or
	// handoff fields. The event is classified as recipient-only before any feed
	// or extension delivery; it likewise carries no source record data.
	if err := s.record(ctx, who, "notification", id, field, "", "true", action); err != nil {
		return err
	}
	eventID, err := s.newID()
	if err != nil {
		return err
	}
	at := s.now()
	return db.PublishEvent(ctx, s.q(ctx), domain.Event{
		Meta:      domain.Meta{ID: eventID, CreatedAt: at, UpdatedAt: at, CreatedBy: who.EventActor()},
		ActorKind: who.EventActorKind(), ActorID: who.EventActor(), Action: action,
		RecordType: recordType, RecordID: id, Summary: summary,
	})
}

// MarkRead marks one of the caller's visible notifications read. Only a first
// read writes lifecycle evidence, even when two requests race for the same row.
func (s *Service) MarkRead(ctx context.Context, who domain.Principal, id domain.ID) (out Notification, err error) {
	_, err = s.tx(ctx, func(ctx context.Context) error {
		n, err := s.ownNotification(ctx, who, id, true)
		if err != nil {
			return err
		}
		out = n
		if n.ReadAt != nil {
			return nil
		}
		now := s.now()
		result, err := s.q(ctx).ExecContext(ctx, `UPDATE notifications SET read_at = $1, updated_at = $1
			WHERE id = $2 AND user_id = $3 AND read_at = 0`, micro(now), id, who.UserID)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		var unchanged int64
		if count == unchanged {
			out, err = s.ownNotification(ctx, who, id, true)
			return err
		}
		if n.Kind == domain.PasuTaskNoticeKind {
			if err := s.recordPasuNotificationChange(ctx, who, id, domain.PasuNoticeEventRecord, "read", domain.PasuNoticeReadEvent, "Notification read"); err != nil {
				return err
			}
		}
		out.ReadAt, out.UpdatedAt = &now, now
		return nil
	})
	return out, err
}

// MarkAllRead acknowledges only the caller's currently visible notifications.
// Each actual Pasu transition is audited and appended once in the same write.
func (s *Service) MarkAllRead(ctx context.Context, who domain.Principal) (int, error) {
	ids, err := s.markAllReadIDs(ctx, who)
	return len(ids), err
}

// markAllReadIDs describes just the rows changed by the operation so that a
// transport's internal replay receipt can be carried back with those rows.
func (s *Service) markAllReadIDs(ctx context.Context, who domain.Principal) (ids []domain.ID, err error) {
	if who.UserID.IsZero() {
		return nil, domain.Unauthenticated("sign in is required")
	}
	_, err = s.tx(ctx, func(ctx context.Context) error {
		ids, err = s.markVisibleNotificationsRead(ctx, who)
		return err
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

func (s *Service) markVisibleNotificationsRead(ctx context.Context, who domain.Principal) ([]domain.ID, error) {
	unread := false
	visible, err := s.ownNotifications(ctx, who, notificationSelection{read: &unread, lockSource: true})
	if err != nil {
		return nil, err
	}
	type changed struct {
		id   domain.ID
		kind string
	}
	at := micro(s.now())
	idsChanged := make([]domain.ID, 0, len(visible))
	// Only this authorized snapshot is updated. Bounded, bound-ID batches retain
	// the owner and first-read predicates and require no database array operator.
	for group := range slices.Chunk(visible, domain.APIMaxPageSize) {
		args := make([]any, 0, 3+len(group))
		args = append(args, at, at, who.UserID)
		for _, n := range group {
			args = append(args, n.ID)
		}
		keys := strings.TrimSuffix(strings.Repeat("?,", len(group)), ",")
		query := db.Rebind(`UPDATE notifications SET read_at = ?, updated_at = ?
			WHERE user_id = ? AND read_at = 0 AND id IN (`+keys+`)
			RETURNING id, kind`, "postgres")
		rows, err := audit.QueryRows(ctx, s.q(ctx), func(row audit.RowScanner) (changed, error) {
			var c changed
			err := row.Scan(&c.id, &c.kind)
			return c, err
		}, query, args...)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			idsChanged = append(idsChanged, row.id)
			if row.kind == domain.PasuTaskNoticeKind {
				if err := s.recordPasuNotificationChange(ctx, who, row.id, domain.PasuNoticeEventRecord, "read", domain.PasuNoticeReadEvent, "Notification read"); err != nil {
					return nil, err
				}
			}
		}
	}
	return idsChanged, nil
}
