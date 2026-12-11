package audit

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/db"
)

// InstallPrivileges runs at every core start, and the writer role it creates is shared by
// every database on the server. Several cores (or test packages) starting at once from no
// writer role must all install cleanly, and each must be able to write audit rows as the
// role afterwards. The installer runs here against a role name nobody else uses, so every
// round starts with the role absent; the real togavsu_audit_writer is left alone, since
// other test packages use it on the same server.
func TestPostgresInstallPrivilegesConcurrentFromAbsentRole(t *testing.T) {
	dsn, err := adminDSN()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	admin, err := db.OpenPostgres(dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	// Cleanups run last-registered first, so registering the pool close here keeps the pool
	// open until the fixture cleanup below has dropped every database and the role.
	t.Cleanup(func() { admin.Close() })
	tag := make([]byte, 4)
	if _, err := rand.Read(tag); err != nil {
		t.Fatal(err)
	}
	suffix := hex.EncodeToString(tag)
	role := "audit_race_w_" + suffix
	template := "audit_race_" + suffix + "_tmpl"
	var names []string
	var pools []*sql.DB
	dropDatabase := func(name string) error {
		if _, err := admin.ExecContext(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, name); err != nil {
			return fmt.Errorf("end sessions on %s: %w", name, err)
		}
		if _, err := admin.ExecContext(ctx, "DROP DATABASE IF EXISTS "+name); err != nil {
			return fmt.Errorf("drop database %s: %w", name, err)
		}
		return nil
	}
	t.Cleanup(func() {
		for _, p := range pools {
			p.Close()
		}
		for _, name := range names {
			if err := dropDatabase(name); err != nil {
				t.Error(err)
			}
		}
		if _, err := admin.ExecContext(ctx, "DROP ROLE IF EXISTS "+role); err != nil {
			t.Errorf("drop role %s: %v", role, err)
		}
	})
	// Every round's databases are copies of one migrated template, so each has the core
	// schema and audit_log the installer expects without running the migrations again.
	names = append(names, template)
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+template); err != nil {
		t.Fatal(err)
	}
	templateDSN, err := withDatabase(dsn, template)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := db.OpenPostgres(templateDSN, "")
	if err != nil {
		t.Fatal(err)
	}
	ms, err := db.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	err = db.Apply(ctx, plain, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms})
	plain.Close()
	if err != nil {
		t.Fatal(err)
	}
	const n = 4
	for round := range 3 {
		dbs := make([]*sql.DB, n)
		roundNames := make([]string, n)
		for i := range n {
			roundNames[i] = fmt.Sprintf("audit_race_%s_%d_%d", suffix, round, i)
			names = append(names, roundNames[i])
			if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+roundNames[i]+" TEMPLATE "+template); err != nil {
				t.Fatal(err)
			}
			u, err := withDatabase(dsn, roundNames[i])
			if err != nil {
				t.Fatal(err)
			}
			if dbs[i], err = db.OpenPostgres(u, "core"); err != nil {
				t.Fatal(err)
			}
			pools = append(pools, dbs[i])
		}
		// Another start's transaction creates the role and stays open. Each installer's
		// check doesn't see the uncommitted role, so its CREATE ROLE waits on that row.
		// Once all of them wait, the commit turns every CREATE into a duplicate that the
		// installer's handler has to absorb.
		holder, err := admin.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := holder.ExecContext(ctx, "CREATE ROLE "+role+" NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE"); err != nil {
			_ = holder.Rollback()
			t.Fatalf("round %d: hold role: %v", round, err)
		}
		errs := make([]error, n)
		done := make(chan struct{})
		var wg sync.WaitGroup
		for i, sqlDB := range dbs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = installPrivileges(ctx, sqlDB, role)
			}()
		}
		go func() {
			wg.Wait()
			close(done)
		}()
		for waiting := 0; waiting < n; {
			select {
			case <-done:
				_ = holder.Rollback()
				t.Fatalf("round %d: the installers ended before all %d waited on the held role: %v", round, n, errs)
			default:
			}
			if err := admin.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity
				WHERE datname = ANY($1) AND wait_event_type = 'Lock' AND wait_event = 'transactionid'`, roundNames).Scan(&waiting); err != nil {
				_ = holder.Rollback()
				t.Fatal(err)
			}
		}
		if err := holder.Commit(); err != nil {
			t.Fatalf("round %d: commit held role: %v", round, err)
		}
		<-done
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d, database %d: %v", round, i, err)
			}
		}
		for i, sqlDB := range dbs {
			if err := appendAs(ctx, sqlDB, role, fmt.Sprintf("race-%d-%d", round, i)); err != nil {
				t.Fatalf("round %d, database %d: write as %s: %v", round, i, role, err)
			}
		}
		// Drop this round's databases and the role, so the next round starts without it.
		for _, sqlDB := range dbs {
			sqlDB.Close()
		}
		for _, name := range roundNames {
			if err := dropDatabase(name); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := admin.ExecContext(ctx, "DROP ROLE "+role); err != nil {
			t.Fatalf("round %d: drop role: %v", round, err)
		}
	}
}

// appendAs checks that the session role is a member of role, then inserts one audit row as
// role and reads it back, which needs the USAGE, INSERT and SELECT the installer grants.
func appendAs(ctx context.Context, sqlDB *sql.DB, role, id string) error {
	tx, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var member bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_auth_members m
		JOIN pg_roles r ON r.oid = m.roleid JOIN pg_roles u ON u.oid = m.member
		WHERE r.rolname = $1 AND u.rolname = current_user)`, role).Scan(&member); err != nil {
		return err
	}
	if !member {
		return fmt.Errorf("the session role is not a member of %s", role)
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL ROLE "+role); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO core.audit_log (
		id, created_at, updated_at, created_by, actor_id, role, source, entity, entity_id, field, old_value, new_value, reason
	) VALUES ($1, 1, 1, 'race', 'race', 'admin', 'ui', 'matter', 'race', 'name', 'A', 'B', 'race')`, id); err != nil {
		return err
	}
	var got string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM core.audit_log WHERE id = $1`, id).Scan(&got); err != nil {
		return err
	}
	return tx.Commit()
}
