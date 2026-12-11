package core

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// recordMatters names the matters a stored record sits on, so a replayed answer about a
// payment, a ledger row, an event or any other matter record goes through that matter's
// wall as it stands now (domain.Policy.ReplayBlocked). It reads every table in the core
// schema that keeps a record id beside a matter_id. The table list is read on each call,
// so tables a module adds later count too; replays are rare, so the cost stays small.
type recordMatters struct{ pool *sql.DB }

func (r recordMatters) Find(ctx context.Context, id domain.ID) ([]domain.ID, error) {
	rows, err := r.pool.QueryContext(ctx, `SELECT c.table_name, c.data_type FROM information_schema.columns c
JOIN information_schema.columns m ON m.table_schema = c.table_schema AND m.table_name = c.table_name AND m.column_name = 'matter_id'
JOIN information_schema.tables t ON t.table_schema = c.table_schema AND t.table_name = c.table_name AND t.table_type = 'BASE TABLE'
WHERE c.table_schema = current_schema() AND c.column_name = 'id' ORDER BY c.table_name`)
	if err != nil {
		return nil, err
	}
	var parts []string
	for rows.Next() {
		var table, kind string
		if err := rows.Scan(&table, &kind); err != nil {
			rows.Close()
			return nil, err
		}
		cast := ""
		switch kind {
		case "text", "character varying":
		case "uuid":
			cast = "::uuid"
		default:
			continue
		}
		name := `"` + strings.ReplaceAll(table, `"`, `""`) + `"`
		parts = append(parts, fmt.Sprintf(`SELECT matter_id::text FROM %s WHERE id = $1%s AND matter_id IS NOT NULL AND matter_id::text <> ''`, name, cast))
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(parts) == 0 {
		return nil, nil
	}
	found, err := r.pool.QueryContext(ctx, strings.Join(parts, " UNION ")+";", string(id))
	if err != nil {
		return nil, err
	}
	defer found.Close()
	var matters []domain.ID
	for found.Next() {
		var matter string
		if err := found.Scan(&matter); err != nil {
			return nil, err
		}
		matters = append(matters, domain.ID(matter))
	}
	return matters, found.Err()
}
