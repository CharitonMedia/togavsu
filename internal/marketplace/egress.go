package marketplace

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

const EgressDeniedKind = "module_egress_denied"

// NotifyEgressDenied updates one notification per module per UTC day,
// even across restarts and overlapping cores, at most once per new host. The audit
// path has already committed the refusal count; repeats never rewrite recipients.
func (s *Service) NotifyEgressDenied(ctx context.Context, module, name, host string) error {
	if module == "" {
		return nil
	}
	now := s.now()
	host = SanitizeEgressHost(host)
	day := now.Format("2006-01-02")
	return s.d.Audit.Atomic(ctx, func(ctx context.Context) error {
		q := audit.Conn(ctx, s.d.DB)
		// Serialize overlapping cores as well as requests in this process.
		if _, err := q.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "egress:"+module+":"+day); err != nil {
			return err
		}
		// Preserve standalone notification calls. The proxy's audit path already
		// created and counted this row; never increment or replace its count here.
		if _, err := q.ExecContext(ctx, `INSERT INTO core.module_egress_notices (module_id,host,day,refusals)
 VALUES ($1,$2,$3,1) ON CONFLICT (module_id,host,day) DO NOTHING`, module, host, day); err != nil {
			return err
		}
		result, err := q.ExecContext(ctx, `UPDATE core.module_egress_notices SET notified=TRUE
 WHERE module_id=$1 AND host=$2 AND day=$3 AND NOT notified`, module, host, day)
		if err != nil {
			return err
		}
		claimed, err := result.RowsAffected()
		if err != nil || claimed == int64(0) {
			return err
		}
		admins, err := s.admins(ctx)
		if err != nil {
			return err
		}
		rows, err := q.QueryContext(ctx, `SELECT host, refusals FROM core.module_egress_notices WHERE module_id=$1 AND day=$2 ORDER BY host`, module, day)
		if err != nil {
			return err
		}
		hosts := []string{}
		var refusals int64
		for rows.Next() {
			var h string
			var attempts int64
			if err := rows.Scan(&h, &attempts); err != nil {
				rows.Close()
				return err
			}
			refusals += attempts
			hosts = append(hosts, SanitizeEgressHost(h))
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		text := egressNoticeText(name, hosts, refusals)
		for _, u := range admins {
			inApp, email, err := s.kindChannels(ctx, u.ID, EgressDeniedKind)
			if err != nil {
				return err
			}
			id := egressNoticeID(module, day, string(u.ID), "notification")
			if inApp {
				_, err = q.ExecContext(ctx, `INSERT INTO core.notifications (id,created_at,updated_at,created_by,user_id,kind,title,link,matter_id,read_at) VALUES ($1,$2,$2,$3,$4,$5,$6,$7,NULL,0) ON CONFLICT (id) DO UPDATE SET title=EXCLUDED.title,updated_at=EXCLUDED.updated_at`, string(id), micro(now), string(domain.SystemUserID), string(u.ID), EgressDeniedKind, text, AlertsLink)
				if err != nil {
					return err
				}
			}
			if email && strings.TrimSpace(u.Email) != "" {
				if err := queueEgressMail(ctx, q, module, day, u, name, host, hosts, refusals, now); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// SanitizeEgressHost limits untrusted registry and request text in notifications.
func SanitizeEgressHost(host string) string {
	var out strings.Builder
	for _, c := range host {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == ':' {
			out.WriteByte(byte(c))
			if out.Len() == fixed.MaxEgressHostLength {
				break
			}
		}
	}
	return out.String()
}
func egressNoticeID(module, day, user, channel string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("egress:%q:%q:%q:%q", module, day, user, channel)))
	var first [2]byte
	copy(first[:], sum[:])
	stamp, _ := time.Parse(time.DateOnly, day) // day is produced by time.Format above.
	id, _ := domain.ComposeV7(uint64(stamp.UnixMilli()), binary.BigEndian.Uint16(first[:])&((1<<12)-1), binary.BigEndian.Uint64(sum[len(first):])&((1<<62)-1))
	return string(id)
}

func egressNoticeText(name string, hosts []string, refusals int64) string {
	count := len(hosts)
	if len(hosts) > fixed.MaxEgressHosts {
		hosts = hosts[:fixed.MaxEgressHosts]
	}
	summary := strings.Join(hosts, ", ")
	if count > len(hosts) {
		summary += fmt.Sprintf(" and %d more", count-len(hosts))
	}
	text := fmt.Sprintf("Module %s tried to reach %s, which it did not list. The connection was blocked.", name, summary)
	// The first refusal is already described by the sentence above.
	if extra := refusals - 1; extra > int64(0) {
		text += fmt.Sprintf(" %d connections blocked today.", refusals)
	}
	return text
}

// The caller holds the module/day advisory lock. Lock the outbox row too: the
// sender holds that lock through delivery, preventing a host from being appended
// after the sender has read the body but before it marks the email sent.
// A held row (the email module may already have it, CORE-05) keeps its body: a new
// host starts a new batch, so a resend under the same Idempotency-Key is the same
// request and the module never sees a changed body.
func queueEgressMail(ctx context.Context, q audit.Querier, module, day string, u domain.User, name, host string, allHosts []string, refusals int64, now time.Time) error {
	var id, raw string
	err := q.QueryRowContext(ctx, `SELECT o.id,b.hosts FROM core.module_egress_mail_batches b
JOIN core.mail_outbox o ON o.id=b.mail_id
WHERE b.module_id=$1 AND b.day=$2 AND b.user_id=$3 AND o.sent_at=0 AND NOT starts_with(o.last_error,$4)
FOR UPDATE OF o`, module, day, string(u.ID), domain.HeldMailPrefix).Scan(&id, &raw)
	hosts := []string{host}
	if err == nil {
		if err := json.Unmarshal([]byte(raw), &hosts); err != nil {
			return err
		}
		hosts = append(hosts, host)
	} else if errors.Is(err, sql.ErrNoRows) {
		// Adopt an unsent pre-batch daily email on upgrade. Sent or held emails stay
		// untouched; only the newly claimed host belongs in a follow-up batch.
		id = egressNoticeID(module, day, string(u.ID), "mail")
		var sent int64
		var lastError string
		err = q.QueryRowContext(ctx, `SELECT sent_at,last_error FROM core.mail_outbox WHERE id=$1 FOR UPDATE`, id).Scan(&sent, &lastError)
		if err == nil && sent == int64(0) && !strings.HasPrefix(lastError, domain.HeldMailPrefix) {
			hosts = allHosts
		} else if err == nil {
			fresh, err := domain.NewID()
			if err != nil {
				return err
			}
			id = string(fresh)
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	} else {
		return err
	}
	sort.Strings(hosts)
	body := egressNoticeText(name, hosts, refusals)
	if _, err := q.ExecContext(ctx, `INSERT INTO core.mail_outbox (id,created_at,updated_at,created_by,kind,record_id,to_address,subject,body)
VALUES ($1,$2,$2,$3,$4,$5,$6,$7,$8)
ON CONFLICT (id) DO UPDATE SET body=EXCLUDED.body,updated_at=EXCLUDED.updated_at`, id, micro(now), string(domain.SystemUserID), EgressDeniedKind, module, u.Email, "Blocked module connection", body); err != nil {
		return err
	}
	encoded, err := json.Marshal(hosts)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `INSERT INTO core.module_egress_mail_batches (mail_id,module_id,day,user_id,hosts)
VALUES ($1,$2,$3,$4,$5) ON CONFLICT (mail_id) DO UPDATE SET hosts=EXCLUDED.hosts`, id, module, day, string(u.ID), string(encoded))
	return err
}
