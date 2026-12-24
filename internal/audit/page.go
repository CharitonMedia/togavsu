package audit

import (
	"context"
	"database/sql"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Cursor is a place in the log: one row's created_at, in microseconds, and its id.
type Cursor struct {
	At int64
	ID domain.ID
}

// CursorOf is row's place in the log.
func CursorOf(row domain.AuditEntry) Cursor {
	return Cursor{At: domain.UnixMicroUTC(row.CreatedAt), ID: row.ID}
}

// PageQuery selects one page of the log. An empty field leaves its filter out.
type PageQuery struct {
	Entity, NotEntity string
	EntityID, ActorID domain.ID
	// Module keeps the changes a module made, on its own or for a signed-in person.
	Module string
	// From is included and To is not.
	From, To time.Time
	// After starts the page past that row.
	After *Cursor
	// Newer reads from After toward the newest row, nearest first. Otherwise the page runs
	// newest first.
	Newer bool
	Limit int
}

// Page reads at most q.Limit rows.
func (s *Service) Page(ctx context.Context, q PageQuery) ([]domain.AuditEntry, error) {
	return s.store.Page(ctx, q)
}

// SplitReason takes the token and module that Record puts ahead of a row's reason off
// it. module is empty for a change no module made. Only a module's own sources are
// believed, because a person's reason is free text.
func SplitReason(source, reason string) (module, why string) {
	switch domain.ActorSource(source) {
	case domain.SourceModule, domain.SourceService:
	case domain.SourceAPIToken:
		if rest, ok := strings.CutPrefix(reason, "token="); ok {
			_, rest, _ = strings.Cut(rest, " ")
			return "", rest
		}
		return "", reason
	default:
		return "", reason
	}
	if rest, ok := strings.CutPrefix(reason, "token="); ok {
		_, reason, _ = strings.Cut(rest, " ")
	}
	if rest, ok := strings.CutPrefix(reason, "module="); ok {
		module, reason, _ = strings.Cut(rest, " ")
	}
	return module, reason
}

// Page returns a page of the rows.
func (m *Memory) Page(_ context.Context, q PageQuery) ([]domain.AuditEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	older := func(a, b Cursor) bool { return a.At < b.At || a.At == b.At && a.ID < b.ID }
	var out []domain.AuditEntry
	for _, row := range m.rows {
		at := CursorOf(row)
		switch {
		case q.Entity != "" && row.Entity != q.Entity,
			q.NotEntity != "" && row.Entity == q.NotEntity,
			!q.EntityID.IsZero() && row.EntityID != q.EntityID,
			!q.ActorID.IsZero() && row.ActorID != q.ActorID,
			!q.From.IsZero() && at.At < domain.UnixMicroUTC(q.From),
			!q.To.IsZero() && at.At >= domain.UnixMicroUTC(q.To),
			q.After != nil && q.Newer && !older(*q.After, at),
			q.After != nil && !q.Newer && !older(at, *q.After):
			continue
		}
		if q.Module != "" {
			if module, _ := SplitReason(row.Source, row.Reason); module != q.Module {
				continue
			}
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return older(CursorOf(out[i]), CursorOf(out[j])) == q.Newer })
	return out[:min(len(out), q.Limit)], nil
}

// Page returns a page of the rows as the writer role.
func (p *Postgres) Page(ctx context.Context, q PageQuery) ([]domain.AuditEntry, error) {
	text, args := pageSQL(q)
	var items []domain.AuditEntry
	err := p.asWriter(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, text, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			row, err := scanAudit(rows)
			if err != nil {
				return err
			}
			items = append(items, row)
		}
		return rows.Err()
	})
	return items, err
}

// pageSQL is Page's query. It orders by (created_at, id), as the index does, so a page
// reads from its cursor and stops at its limit.
func pageSQL(q PageQuery) (string, []any) {
	text := `SELECT id, created_at, updated_at, created_by, actor_id, role, source, entity, entity_id, field, old_value, new_value, reason
		FROM audit_log WHERE TRUE`
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	if q.Entity != "" {
		text += " AND entity = " + arg(q.Entity)
	}
	if q.NotEntity != "" {
		text += " AND entity <> " + arg(q.NotEntity)
	}
	if !q.EntityID.IsZero() {
		text += " AND entity_id = " + arg(string(q.EntityID))
	}
	if !q.ActorID.IsZero() {
		text += " AND actor_id = " + arg(string(q.ActorID))
	}
	if q.Module != "" {
		text += " AND source IN ('" + string(domain.SourceModule) + "', '" + string(domain.SourceService) + "') AND reason ~ " +
			arg("^(token=[^ ]* )?module="+regexp.QuoteMeta(q.Module)+"( |$)")
	}
	if !q.From.IsZero() {
		text += " AND created_at >= " + arg(domain.UnixMicroUTC(q.From))
	}
	if !q.To.IsZero() {
		text += " AND created_at < " + arg(domain.UnixMicroUTC(q.To))
	}
	past, dir := "<", "DESC"
	if q.Newer {
		past, dir = ">", "ASC"
	}
	if q.After != nil {
		text += " AND (created_at, id) " + past + " (" + arg(q.After.At) + ", " + arg(string(q.After.ID)) + ")"
	}
	text += " ORDER BY created_at " + dir + ", id " + dir + " LIMIT " + arg(q.Limit)
	return text, args
}
