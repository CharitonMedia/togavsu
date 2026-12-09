package trust

import (
	"context"
	"errors"
)

// Egress digests can grow while pending. Refresh the body under a row lock and
// keep it locked through delivery and the sent marker. Concurrent cores then
// either append before this send or queue a new batch after it; no host is lost
// between a sender's stale outbox snapshot and the sent update.
func (s *Service) deliverEgressMail(ctx context.Context, sender Sender, m Mail) (bool, error) {
	durable := context.WithoutCancel(ctx)
	tx, err := s.db.BeginTx(durable, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// The try record is read again too, so a drain that waited on the lock sees the
	// result the drain before it wrote.
	var sentAt, updated int64
	if err := tx.QueryRowContext(ctx, `SELECT body,sent_at,attempts,last_error,updated_at FROM mail_outbox WHERE id=$1 FOR UPDATE`, string(m.ID)).Scan(&m.Body, &sentAt, &m.Attempts, &m.Error, &updated); err != nil {
		return false, err
	}
	if sentAt != int64(0) {
		return false, nil
	}
	m.UpdatedAt = fromMicro(updated)
	var sendErr error
	if os, ok := sender.(OutboxSender); ok {
		sendErr = os.SendOutbox(ctx, m)
	} else {
		sendErr = sender.Send(ctx, m.To, m.Subject, m.Body)
	}
	if errors.Is(sendErr, ErrNotDue) {
		return false, nil // the deferred rollback leaves the row as it was
	}
	now := micro(s.now())
	sent := sendErr == nil
	lastError := ""
	if sendErr != nil {
		lastError = sendErr.Error()
	}
	if sent || IsPermanentMail(sendErr) {
		sentAt = now
	}
	if _, err := tx.ExecContext(durable, `UPDATE mail_outbox SET attempts=attempts+1,sent_at=$1,last_error=$2,updated_at=$3 WHERE id=$4`, sentAt, lastError, now, string(m.ID)); err != nil {
		return false, err
	}
	return sent, tx.Commit()
}
