package modules

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// ViewRowsWhere reads a module's published view for the rows whose column equals value,
// for the core's own use where it knows a module record's id and not the core record
// the view is keyed to (CORE-42 signature links read lawpay-docuseal's
// signature_requests by signing_request_id). Rows follow the core record's access for p,
// so walls and client access apply as in ReadView, and attorney-only columns are
// redacted the same way. A module that isn't installed and on, or has no such view or
// column, answers not_found.
func (s *Service) ViewRowsWhere(ctx context.Context, p domain.Principal, module, view, column, value string) ([]Row, error) {
	in, err := s.Installed(ctx, module)
	if err != nil || !in.Enabled {
		return nil, domain.NotFound("view")
	}
	var r Readable
	found := false
	for _, x := range in.Manifest.Readables() {
		if x.View && x.Name == view {
			r, found = x, true
		}
	}
	if !found {
		return nil, domain.NotFound("view")
	}
	declared := column == r.Key
	for _, c := range r.Columns {
		declared = declared || c.Name == column
	}
	if !declared {
		return nil, domain.NotFound("view column")
	}
	q := `SELECT DISTINCT ` + quoteIdent(r.Key) + ` FROM ` + quoteIdent(SchemaFor(r.Module)) + `.` + quoteIdent(r.Object) +
		` WHERE ` + quoteIdent(column) + `::TEXT = $1`
	var keys []domain.ID
	err = s.schemas.AsModule(ctx, SchemaFor(r.Module), func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, q, value)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k any
			if err := rows.Scan(&k); err != nil {
				return err
			}
			keys = append(keys, domain.ID(fmt.Sprint(plain(k))))
		}
		return rows.Err()
	})
	if err != nil || len(keys) == 0 {
		return nil, err
	}
	allowed, err := s.allowed(ctx, p, r.Record, keys)
	if err != nil {
		return nil, err
	}
	got, err := s.fetch(ctx, p, r, allowed)
	if err != nil {
		return nil, err
	}
	out := []Row{}
	for _, k := range keys {
		for _, row := range got[k] {
			if fmt.Sprint(row[column]) == value {
				out = append(out, row)
			}
		}
	}
	return out, nil
}
