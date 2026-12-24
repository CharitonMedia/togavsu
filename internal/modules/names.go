package modules

import "context"

// Names is every module's display name by id, removed modules included, for showing
// which module made a change or holds a record.
func (s *Service) Names(ctx context.Context) (map[string]string, error) {
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT id, name FROM core.modules`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}
