package testkit

import (
	"context"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/db"
)

// Several packages create the same cluster-wide role at once on a fresh server. Every
// creator must succeed and the role must exist once.
func TestSharedRoleConcurrentCreate(t *testing.T) {
	raw := AdminURL(t)
	admin, err := db.OpenPostgres(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	ctx := context.Background()
	const role = "zz_testkit_shared_role_race"
	drop := func() { _, _ = admin.ExecContext(context.Background(), "DROP ROLE IF EXISTS "+role) }
	drop()
	t.Cleanup(drop)

	creators := 16
	admin.SetMaxOpenConns(creators)
	// Each creator holds its own connection, opened before any starts, so the creates
	// run together.
	var ready, done sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, creators)
	for i := zero; i < creators; i++ {
		c, err := admin.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		ready.Add(one)
		done.Add(one)
		go func() {
			defer done.Done()
			defer c.Close()
			ready.Done()
			<-start
			_, err := c.ExecContext(ctx, SharedRoleSQL(role))
			errs <- err
		}()
	}
	ready.Wait()
	close(start)
	done.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent create failed: %v", err)
		}
	}
	var count int
	if err := admin.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_roles WHERE rolname = $1`, role).Scan(&count); err != nil || count != one {
		t.Fatalf("role count %d: %v", count, err)
	}
}
