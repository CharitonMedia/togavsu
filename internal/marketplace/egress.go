package marketplace

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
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
		count := int(0)
		var refusals int64
		for rows.Next() {
			var h string
			var attempts int64
			if err := rows.Scan(&h, &attempts); err != nil {
				rows.Close()
				return err
			}
			count++
			refusals += attempts
			if len(hosts) < fixed.MaxEgressHosts {
				hosts = append(hosts, SanitizeEgressHost(h))
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		summary := strings.Join(hosts, ", ")
		if count > len(hosts) {
			summary += fmt.Sprintf(" and %d more", count-len(hosts))
		}
		text := fmt.Sprintf("Module %s tried to reach %s, which it did not list. The connection was blocked.", name, summary)
		// The unique module/host/day claim above updated exactly one notice.
		if refusals > claimed {
			text += fmt.Sprintf(" %d connections blocked today.", refusals)
		}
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
				mid := egressNoticeID(module, day, string(u.ID), "mail")
				_, err = q.ExecContext(ctx, `INSERT INTO core.mail_outbox (id,created_at,updated_at,created_by,kind,record_id,to_address,subject,body) VALUES ($1,$2,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT (id) DO UPDATE SET body=EXCLUDED.body,updated_at=EXCLUDED.updated_at WHERE core.mail_outbox.sent_at=0`, string(mid), micro(now), string(domain.SystemUserID), EgressDeniedKind, module, u.Email, "Blocked module connection", text)
				if err != nil {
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
