package practice

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

const noticeClientWindow = "client_access.days_after_close"

// NoticeMatterViews authorizes one bounded batch against committed practice.
// Each client batch reads identity, window, parties and matter status from
// a single SQL snapshot, never mixing rows from distinct committed states.
func (d *Durable) NoticeMatterViews(ctx context.Context, p domain.Principal, lock bool, now time.Time) (func([]domain.ID) (map[domain.ID]domain.MatterView, error), error) {
	client := p.HasRole(domain.RoleClient)
	q := audit.Conn(ctx, d.db)
	tail := " ORDER BY r.kind, r.id"
	if lock && client {
		tx := audit.Tx(ctx, d.db)
		if tx == nil {
			return nil, errors.New("practice: notice scope requires the mutation transaction")
		}
		// The caller has already locked the active identity row. The
		// notice transaction then orders its access window and selected facts.
		if err := db.LockSettingRead(ctx, tx, noticeClientWindow); err != nil {
			return nil, err
		}
		tail += " FOR SHARE OF r"
	}
	type record struct {
		kind, body       string
		id               domain.ID
		contact, setting sql.NullString
	}
	var contact sql.NullString
	var seenContact bool
	return func(ids []domain.ID) (map[domain.ID]domain.MatterView, error) {
		out := make(map[domain.ID]domain.MatterView, len(ids))
		if len(ids) == 0 {
			return out, nil
		}
		bindings := make([]any, 0, len(ids)+2)
		keys := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
		for _, id := range ids {
			bindings = append(bindings, id)
		}
		if !client {
			rows, err := audit.QueryRows(ctx, q, func(row audit.RowScanner) (domain.ID, error) {
				var id domain.ID
				err := row.Scan(&id)
				return id, err
			}, db.Rebind(`SELECT id FROM practice_records WHERE kind='matter' AND id IN (`+keys+")", "postgres"), bindings...)
			if err != nil {
				return nil, err
			}
			for _, id := range rows {
				out[id] = domain.MatterView{}
			}
			return out, nil
		}
		bindings = append([]any{p.UserID, noticeClientWindow}, bindings...)
		// The bound user's contact is used to narrow candidate JSON text;
		// only decoded party records with the exact linked contact count.
		query := `SELECT r.kind, r.id, r.body, u.contact_id, s.value FROM practice_records r
			JOIN users u ON u.id=? AND u.active=1
			LEFT JOIN settings s ON s.key=?
			WHERE (r.kind='matter' AND r.id IN (` + keys + `)) OR
				(r.kind='party' AND r.body LIKE '%' || u.contact_id || '%')` + tail
		rows, err := audit.QueryRows(ctx, q, func(row audit.RowScanner) (record, error) {
			var r record
			err := row.Scan(&r.kind, &r.id, &r.body, &r.contact, &r.setting)
			return r, err
		}, db.Rebind(query, "postgres"), bindings...)
		if err != nil {
			return nil, err
		}
		parties := make(map[domain.ID]bool)
		for _, r := range rows {
			if seenContact && contact != r.contact {
				return nil, domain.Forbidden("the notification recipient's linked contact changed")
			}
			contact, seenContact = r.contact, true
			if r.kind != "party" {
				continue
			}
			var party domain.MatterParty
			if err := json.Unmarshal([]byte(r.body), &party); err != nil {
				return nil, err
			}
			if r.contact.Valid && party.ContactID == domain.ID(r.contact.String) && party.Role == "client" {
				parties[party.MatterID] = true
			}
		}
		for _, r := range rows {
			if r.kind != "matter" {
				continue
			}
			out[r.id] = domain.MatterView{}
			if !parties[r.id] {
				continue
			}
			days := domain.ClientAccessDaysAfterClose
			if r.setting.Valid {
				days, err = strconv.Atoi(r.setting.String)
				if err != nil {
					return nil, err
				}
			}
			var m struct{ Status, ClosedOn string }
			if err := json.Unmarshal([]byte(r.body), &m); err != nil {
				return nil, err
			}
			out[r.id] = domain.MatterView{ClientMatter: domain.ClientAccessActive(m.Status, m.ClosedOn, days, now)}
		}
		return out, nil
	}, nil
}
