package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func pageRow(n int, at time.Time, edit func(*domain.AuditEntry)) domain.AuditEntry {
	row := domain.AuditEntry{Meta: domain.Meta{ID: domain.ID(fmt.Sprintf("row-%06d", n)), CreatedAt: at, UpdatedAt: at, CreatedBy: "u1"},
		ActorID: "u1", Role: "admin", Source: "ui", Entity: "matter", EntityID: "m1", Field: "name", OldValue: "a", NewValue: "b"}
	if edit != nil {
		edit(&row)
	}
	return row
}

func pageIDs(rows []domain.AuditEntry) string {
	var out []string
	for _, r := range rows {
		out = append(out, strings.TrimLeft(strings.TrimPrefix(string(r.ID), "row-"), "0"))
	}
	return strings.Join(out, ",")
}

// checkPages runs the same reads on either store.
func checkPages(t *testing.T, store Store) {
	t.Helper()
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for i, edit := range []func(*domain.AuditEntry){
		nil,
		func(r *domain.AuditEntry) { r.ActorID = "u2" },
		// Rows 3 and 4 share a time, so the id orders them.
		func(r *domain.AuditEntry) { r.Entity, r.EntityID = "contact", "c1" },
		func(r *domain.AuditEntry) { r.CreatedAt = base.Add(2 * time.Minute) },
		func(r *domain.AuditEntry) {
			r.Source, r.ActorID, r.Reason = "service", "sample-mod", "token=t1 module=sample-mod sync"
		},
		func(r *domain.AuditEntry) { r.Source, r.Reason = "module", "module=sample-mod" },
		func(r *domain.AuditEntry) { r.Source, r.Reason = "module", "token=t1 module=sample-mod-2 sync" },
		// A person's reason is free text, so it can't claim a module.
		func(r *domain.AuditEntry) { r.Reason = "module=sample-mod sync" },
		func(r *domain.AuditEntry) { r.Entity = "service_call" },
	} {
		if err := store.Append(ctx, pageRow(i+1, base.Add(time.Duration(i)*time.Minute), edit)); err != nil {
			t.Fatal(err)
		}
	}
	at := func(n int, minute int) *Cursor {
		return &Cursor{At: domain.UnixMicroUTC(base.Add(time.Duration(minute) * time.Minute)), ID: domain.ID(fmt.Sprintf("row-%06d", n))}
	}
	for _, c := range []struct {
		name string
		q    PageQuery
		want string
	}{
		{"newest first", PageQuery{Limit: 20}, "9,8,7,6,5,4,3,2,1"},
		{"limit", PageQuery{Limit: 2}, "9,8"},
		{"after a row", PageQuery{Limit: 2, After: at(8, 7)}, "7,6"},
		{"after one of two rows at one time", PageQuery{Limit: 2, After: at(4, 2)}, "3,2"},
		{"newer, nearest first", PageQuery{Limit: 2, After: at(3, 2), Newer: true}, "4,5"},
		{"actor", PageQuery{Limit: 20, ActorID: "u2"}, "2"},
		{"type", PageQuery{Limit: 20, Entity: "contact"}, "3"},
		{"type and id", PageQuery{Limit: 20, Entity: "contact", EntityID: "m1"}, ""},
		{"id alone", PageQuery{Limit: 20, EntityID: "c1"}, "3"},
		{"without module calls", PageQuery{Limit: 3, NotEntity: "service_call"}, "8,7,6"},
		{"module", PageQuery{Limit: 20, Module: "sample-mod"}, "6,5"},
		{"time window", PageQuery{Limit: 20, From: base.Add(5 * time.Minute), To: base.Add(7 * time.Minute)}, "7,6"},
		{"actor and time", PageQuery{Limit: 20, ActorID: "u1", From: base, To: base.Add(time.Minute)}, "1"},
	} {
		rows, err := store.Page(ctx, c.q)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := pageIDs(rows); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestMemoryPages(t *testing.T) { checkPages(t, NewMemory()) }

func TestPostgresPages(t *testing.T) {
	sqlDB := openCoreDB(t)
	if err := InstallPrivileges(context.Background(), sqlDB); err != nil {
		t.Fatal(err)
	}
	checkPages(t, NewPostgres(sqlDB))
}

func TestSplitReason(t *testing.T) {
	for _, c := range []struct{ source, reason, module, why string }{
		{"ui", "module=x fixed a typo", "", "module=x fixed a typo"},
		{"api_token", "token=t1 nightly", "", "nightly"},
		{"api_token", "token=t1", "", ""},
		{"service", "module=x", "x", ""},
		{"service", "token=t1 module=x matter.updated", "x", "matter.updated"},
		{"module", "matter.updated", "", "matter.updated"},
	} {
		if module, why := SplitReason(c.source, c.reason); module != c.module || why != c.why {
			t.Errorf("%s %q: %q %q", c.source, c.reason, module, why)
		}
	}
}

// TestPostgresPageReadsBoundedRows: a page of a large log comes from an index and reads
// about its own size, wherever the page is.
func TestPostgresPageReadsBoundedRows(t *testing.T) {
	ctx := context.Background()
	sqlDB := openCoreDB(t)
	if err := InstallPrivileges(ctx, sqlDB); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO audit_log (id, created_at, updated_at, created_by, actor_id, role, source, entity, entity_id, field, old_value, new_value, reason)
		 SELECT 'row-' || lpad(n::text, 6, '0'), n, n, 'u', 'actor-' || (n % 20), 'admin', 'ui', 'matter', 'm-' || (n % 500), 'name', 'a', 'b', ''
		 FROM generate_series(1, 20000) n`,
		`ANALYZE audit_log`,
	} {
		if _, err := sqlDB.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	store := NewPostgres(sqlDB)
	const limit = 51
	for name, c := range map[string]struct {
		q     PageQuery
		index string
	}{
		"first page":      {PageQuery{Limit: limit}, "audit_log_created_idx"},
		"a page far back": {PageQuery{Limit: limit, After: &Cursor{At: 5000, ID: "row-005000"}}, "audit_log_created_idx"},
		"newer":           {PageQuery{Limit: limit, After: &Cursor{At: 5000, ID: "row-005000"}, Newer: true}, "audit_log_created_idx"},
		"one actor":       {PageQuery{Limit: limit, ActorID: "actor-7"}, "audit_log_"},
	} {
		text, args := pageSQL(c.q)
		var raw string
		if err := store.asWriter(ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `EXPLAIN (ANALYZE, FORMAT JSON) `+text, args...).Scan(&raw)
		}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var plans []struct{ Plan planNode }
		if err := json.Unmarshal([]byte(raw), &plans); err != nil {
			t.Fatal(err)
		}
		indexes, read := plans[0].Plan.scans()
		if !slices.ContainsFunc(indexes, func(s string) bool { return strings.HasPrefix(s, c.index) }) || strings.Contains(raw, "Seq Scan") {
			t.Errorf("%s doesn't use %s: %s", name, c.index, raw)
		}
		// One actor holds one row in twenty.
		if read > limit*20+limit {
			t.Errorf("%s read %v rows of 20000: %s", name, read, raw)
		}
	}
}

// planNode is the part of an EXPLAIN plan the test reads.
type planNode struct {
	Index   string  `json:"Index Name"`
	Rows    float64 `json:"Actual Rows"`
	Removed float64 `json:"Rows Removed by Filter"`
	Plans   []planNode
}

// scans is the indexes the plan uses and the rows its scans read.
func (n planNode) scans() (indexes []string, read float64) {
	if n.Index != "" {
		indexes = append(indexes, n.Index)
	}
	if len(n.Plans) == 0 {
		read = n.Rows + n.Removed
	}
	for _, sub := range n.Plans {
		more, rows := sub.scans()
		indexes, read = append(indexes, more...), read+rows
	}
	return indexes, read
}
