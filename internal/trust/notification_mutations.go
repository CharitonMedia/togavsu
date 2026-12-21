package trust

import (
	"context"
	"encoding/json"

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
		n, err := s.ownNotification(ctx, who, id)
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
			out, err = s.ownNotification(ctx, who, id)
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

// MarkAllRead acknowledges currently visible Pasu notices and preserves the
// legacy behavior for other notification kinds. Each actual Pasu transition
// is audited and appended once, atomically with the bulk write.
func (s *Service) MarkAllRead(ctx context.Context, who domain.Principal) (int, error) {
	return s.markAllRead(ctx, who, "")
}

// Marking all read with a transport key acknowledges the original snapshot once;
// a retry must not mark a handoff that arrived after that snapshot.
func (s *Service) markAllRead(ctx context.Context, who domain.Principal, key string) (count int, err error) {
	if who.UserID.IsZero() {
		return 0, domain.Unauthenticated("sign in is required")
	}
	if len(key) > domain.IdempotencyKeyMaxChars {
		return 0, domain.Invalid("Idempotency-Key", "an Idempotency-Key is at most 200 characters")
	}
	_, err = s.tx(ctx, func(ctx context.Context) error {
		var err error
		count, _, err = idem(ctx, s, who, "notifications.read_all", key, struct{}{}, func() (int, error) {
			return s.markVisibleNotificationsRead(ctx, who)
		})
		return err
	})
	return count, err
}

func (s *Service) markVisibleNotificationsRead(ctx context.Context, who domain.Principal) (int, error) {
	pasuIDs := []domain.ID{}
	if s.PasuNoticesVisible != nil {
		unread := false
		visible, err := s.ownNotifications(ctx, who, notificationSelection{read: &unread, pasuOnly: true})
		if err != nil {
			return 0, err
		}
		for _, n := range visible {
			pasuIDs = append(pasuIDs, n.ID)
		}
	}
	ids, err := json.Marshal(pasuIDs)
	if err != nil {
		return 0, err
	}
	type changed struct {
		id   domain.ID
		kind string
	}
	rows, err := audit.QueryRows(ctx, s.q(ctx), func(row audit.RowScanner) (changed, error) {
		var c changed
		err := row.Scan(&c.id, &c.kind)
		return c, err
	}, `UPDATE notifications SET read_at = $1, updated_at = $1
			WHERE user_id = $2 AND read_at = 0 AND (kind <> $3 OR id::text IN (SELECT jsonb_array_elements_text($4::jsonb)))
			RETURNING id, kind`, micro(s.now()), who.UserID, domain.PasuTaskNoticeKind, string(ids))
	if err != nil {
		return 0, err
	}
	for _, row := range rows {
		if row.kind == domain.PasuTaskNoticeKind {
			if err := s.recordPasuNotificationChange(ctx, who, row.id, domain.PasuNoticeEventRecord, "read", domain.PasuNoticeReadEvent, "Notification read"); err != nil {
				return 0, err
			}
		}
	}
	return len(rows), nil
}
