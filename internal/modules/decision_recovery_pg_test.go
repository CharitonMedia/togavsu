package modules

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/bootstrap"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestPGDecisionRecoveryWaitsForWriter(t *testing.T) {
	raw := bootstrap.TestDatabaseURL()
	if raw == "" {
		if bootstrap.InCI() {
			t.Fatal(bootstrap.TestDatabaseURLName + " is required in CI")
		}
		t.Skip(bootstrap.TestDatabaseURLName + " is not set")
	}
	dsn, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := db.OpenPostgres(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	catalog, err := newNonce()
	if err != nil {
		t.Fatal(err)
	}
	name := "module_decision_test_" + catalog[:12]
	execDecisionTest(t, t.Context(), admin, "CREATE DATABASE "+quoteIdent(name))
	defer func() { execDecisionTest(t, context.Background(), admin, "DROP DATABASE "+quoteIdent(name)) }()
	dsn.Path = "/" + name
	pool, err := db.OpenPostgres(dsn.String(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	s := &Schemas{DB: pool}
	if err := s.TwoPhaseReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"CREATE SCHEMA core",
		"CREATE TABLE core.module_two_phase (nonce text PRIMARY KEY, module_id text, kind text, decided_at bigint)",
		"CREATE TABLE core.schema_migrations (owner text, version int, checksum text, PRIMARY KEY (owner, version))",
		"CREATE TABLE core.synthetic_changes (id text PRIMARY KEY)",
	} {
		execDecisionTest(t, t.Context(), pool, statement)
	}
	for i, tc := range []struct {
		label, kind          string
		commit, resolveFirst bool
	}{
		{"migration_committed", kindMig, true, false},
		{"migration_resolver_first", kindMig, true, true},
		{"relink_committed", kindRelink, true, false},
		{"relink_aborted", kindRelink, false, false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			label := tc.label
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			const module = "synthetic"
			q := func(query string, args ...any) int {
				t.Helper()
				var n int
				if err := pool.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			waitForLock := func(key int64, early <-chan error) {
				t.Helper()
				for q(`SELECT count(*) FROM pg_locks
WHERE locktype = 'advisory' AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
AND objsubid = 1 AND ((classid::bigint << 32) | objid::bigint) = $1 AND NOT granted`, key) == 0 {
					select {
					case err := <-early:
						t.Fatalf("settlement returned before the decision became visible: %v", err)
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					case <-time.After(10 * time.Millisecond):
					}
				}
			}
			var owner string
			if err := pool.QueryRowContext(ctx, "SELECT current_user").Scan(&owner); err != nil {
				t.Fatal(err)
			}
			sides := []string{sideModule}
			if tc.kind == kindMig {
				sides = append(sides, sideCore)
			}
			migration := db.Migration{Name: "synthetic", Version: i + 1, Checksum: "synthetic-checksum"}
			var parts []prepared
			for _, side := range sides {
				gid := gidParts{Kind: tc.kind, Nonce: label, Side: side, Tag: "1", Module: module}.String()
				part, err := pool.Conn(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer part.Close()
				execDecisionTest(t, ctx, part, "BEGIN")
				execDecisionTest(t, ctx, part, "INSERT INTO core.synthetic_changes VALUES ($1)", gid)
				if side == sideCore {
					execDecisionTest(t, ctx, part, "INSERT INTO core.schema_migrations VALUES ($1, $2, $3)",
						Owner(module), migration.Version, migration.Checksum)
				}
				execDecisionTest(t, ctx, part, "PREPARE TRANSACTION "+quoteLit(gid))
				t.Cleanup(func() {
					_ = s.finishPrepared(context.Background(), gid, owner, false)
				})
				parts = append(parts, prepared{GID: gid, Owner: owner})
			}
			writer, err := pool.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Close()
			defer func() { _, _ = writer.ExecContext(context.Background(), "SELECT pg_advisory_unlock_all()") }()
			tx, err := writer.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err := lockModuleDecision(ctx, tx); err != nil {
				t.Fatal(err)
			}
			execDecisionTest(t, ctx, tx, "SELECT pg_advisory_xact_lock_shared($1)", twoPhaseKey(module))
			if err := lockDecisionWriter(ctx, tx, label); err != nil {
				t.Fatal(err)
			}
			// Keep settlement paused after COMMIT so the backup can take its fence.
			execDecisionTest(t, ctx, tx, "SELECT pg_advisory_lock($1)", decisionKey(label))
			if err := recordDecision(ctx, tx, module, tc.kind, label, time.Now()); err != nil {
				t.Fatal(err)
			}
			finishing := make(chan error, 1)
			finish := func() {
				if tc.kind == kindRelink {
					p := parts[0]
					if s.finishRelink(ctx, []relinkPart{{gid: p.GID, role: p.Owner, nonce: label}}) {
						finishing <- nil
					} else {
						finishing <- errors.New("relink settlement still pending")
					}
					return
				}
				finishing <- s.finishMigration(ctx, module, migration, label, parts, errors.New("COMMIT answer lost"))
			}
			if !tc.resolveFirst {
				go finish()
				waitForLock(decisionKey(label), finishing)
			}
			expiring, stop := context.WithTimeout(ctx, 100*time.Millisecond)
			_, waitErr := s.finishDecision(expiring, label, func(*sql.Conn, bool) error {
				return errors.New("settled without the decision lock")
			})
			stop()
			if !errors.Is(waitErr, context.DeadlineExceeded) {
				t.Fatalf("uncertain decision should leave its parts prepared: %v", waitErr)
			}
			resolved := make(chan error, 1)
			go func() {
				_, err := s.ResolvePrepared(ctx)
				resolved <- err
			}()
			waitForLock(twoPhaseKey(module), resolved)
			if n := q("SELECT count(*) FROM pg_prepared_xacts WHERE database = current_database()"); n != len(parts) {
				t.Fatalf("while outcome was unknown, %d of %d parts remained", n, len(parts))
			}
			if tc.commit {
				err = tx.Commit()
			} else {
				err = tx.Rollback()
			}
			if err != nil {
				t.Fatal(err)
			}
			backup, err := pool.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer backup.Close()
			defer func() { _, _ = backup.ExecContext(context.Background(), "SELECT pg_advisory_unlock_all()") }()
			execDecisionTest(t, ctx, backup, "SELECT pg_advisory_lock($1)", domain.ModuleSnapshotLock)
			execDecisionTest(t, ctx, writer, "SELECT pg_advisory_unlock($1)", decisionKey(label))
			waitDone := func(done <-chan error) {
				t.Helper()
				select {
				case err := <-done:
					if err != nil {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal("settlement blocked while backup held the fence")
				}
			}
			waitDone(resolved)
			if tc.resolveFirst {
				go finish()
			}
			waitDone(finishing)
			if q("SELECT count(*) FROM core.module_two_phase") != 0 ||
				q("SELECT count(*) FROM pg_prepared_xacts WHERE database = current_database()") != 0 {
				t.Fatal("decision or prepared parts still pending")
			}
			for _, p := range parts {
				got := q("SELECT count(*) FROM core.synthetic_changes WHERE id = $1", p.GID)
				if (got == 1) != tc.commit {
					t.Fatalf("part %s: committed=%t, want %t", p.GID, got == 1, tc.commit)
				}
			}
		})
	}
}

func execDecisionTest(t *testing.T, ctx context.Context, q interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, statement string, args ...any) {
	t.Helper()
	if _, err := q.ExecContext(ctx, statement, args...); err != nil {
		t.Fatal(err)
	}
}
