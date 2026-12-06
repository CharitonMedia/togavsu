package marketplace

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"strings"
	"time"
)

const EgressDeniedKind = "module_egress_denied"

// NotifyEgressDenied updates one notification per module per UTC day,
// even across restarts and overlapping cores. Every request is separately audited.
func (s *Service) NotifyEgressDenied(ctx context.Context, module, name, host string) error {
	if module == "" {
		return nil
	}
	admins, err := s.admins(ctx)
	if err != nil {
		return err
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
		result, err := q.ExecContext(ctx, `INSERT INTO core.module_egress_notices (module_id,host,day) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, module, host, day)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil || n == int64(0) {
			return err
		}
		rows, err := q.QueryContext(ctx, `SELECT host FROM core.module_egress_notices WHERE module_id=$1 AND day=$2 ORDER BY host`, module, day)
		if err != nil {
			return err
		}
		hosts := []string{}
		count := int(0)
		for rows.Next() {
			var h string
			if err := rows.Scan(&h); err != nil {
				rows.Close()
				return err
			}
			count++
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
