package practice

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// NoticeMatterViews reads the committed practice records used to authorize
// notifications. It never observes Durable's speculative in-memory changes.
// The caller keeps the client's identity stable for a write. Matching party
// rows and client matter status can then stay stable until that write commits.
func (d *Durable) NoticeMatterViews(ctx context.Context, p domain.Principal, lock bool, days int, now time.Time) (func(domain.ID) (domain.MatterView, error), error) {
	client := p.HasRole(domain.RoleClient)
	q := audit.Conn(ctx, d.db)
	tail := ""
	if lock && client {
		if audit.Tx(ctx, d.db) == nil {
			return nil, errors.New("practice: notice scope requires the mutation transaction")
		}
		tail = " FOR SHARE"
	}
	parties := make(map[domain.ID]bool)
	if client && d.users != nil {
		user, err := d.users(ctx, p.UserID)
		if err != nil {
			return nil, err
		}
		if !user.ContactID.IsZero() {
			// practice_records stores Go JSON as text; the bound needle
			// narrows candidates, and the decoded relationship decides.
			rows, err := audit.QueryRows(ctx, q, func(row audit.RowScanner) (domain.MatterParty, error) {
				var body string
				var party domain.MatterParty
				if err := row.Scan(&body); err != nil {
					return party, err
				}
				err := json.Unmarshal([]byte(body), &party)
				return party, err
			}, `SELECT body FROM practice_records WHERE kind='party' AND body LIKE $1 ORDER BY id`+tail,
				"%"+string(user.ContactID)+"%")
			if err != nil {
				return nil, err
			}
			for _, party := range rows {
				if party.ContactID == user.ContactID && party.Role == "client" {
					parties[party.MatterID] = true
				}
			}
		}
	}
	return func(id domain.ID) (domain.MatterView, error) {
		var body string
		err := q.QueryRowContext(ctx, `SELECT body FROM practice_records WHERE kind='matter' AND id=$1`+tail, id).Scan(&body)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.MatterView{}, domain.NotFound("matter")
		}
		if err != nil {
			return domain.MatterView{}, err
		}
		if !parties[id] {
			return domain.MatterView{}, nil
		}
		var m struct{ Status, ClosedOn string }
		if err := json.Unmarshal([]byte(body), &m); err != nil {
			return domain.MatterView{}, err
		}
		return domain.MatterView{ClientMatter: domain.ClientAccessActive(m.Status, m.ClosedOn, days, now)}, nil
	}, nil
}
