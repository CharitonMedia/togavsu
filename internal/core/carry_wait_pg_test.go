package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestStartWaitsForCarryOver: a core that starts while a bring-back's prepared
// transaction holds a trust ledger row waits for it. Once the bring-back commits, startup
// finishes, the rebuilt balance includes the row, and the balance it takes below zero
// raises a flag.
func TestStartWaitsForCarryOver(t *testing.T) {
	f := newFin(t)
	matter, clientID := f.matter("Carry Wait Estate", "carry.wait@example.com", nil)
	f.post(f.staff, matter, clientID, "deposit", 100_00)
	if err := f.app.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	side, err := db.OpenPostgres(f.cfg.DatabaseURL, "core")
	if err != nil {
		t.Fatal(err)
	}
	defer side.Close()
	entry, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	const gid = "togavsu-carry-test-w1-1"
	conn, err := side.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range []string{`BEGIN`,
		`INSERT INTO core.trust_ledger (id, created_at, updated_at, created_by, trust_account_id, client_id, matter_id, entry_type, amount_cents, method, description)
VALUES ('` + string(entry) + `', 1, 1, '` + f.adminID + `', '` + f.account + `', '` + clientID + `', '` + matter + `', 'withdrawal', -30000, 'check', 'Brought back from a backup')`,
		`PREPARE TRANSACTION '` + gid + `'`} {
		if _, err := conn.ExecContext(ctx, st); err != nil {
			t.Fatalf("%s: %v", st, err)
		}
	}
	_ = conn.Close()
	defer func() { _, _ = side.ExecContext(context.Background(), `ROLLBACK PREPARED '`+gid+`'`) }()

	// The real startup path asks the supervisor to confirm ownership of a
	// matching prepared transaction. Exercise that contract with a synthetic
	// supervisor rather than relying on an unconfigured production endpoint.
	seen := make(chan struct{})
	var once sync.Once
	inner := (&fakeSupervisor{dests: map[string]map[string]any{}}).handler(t)
	sup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/carryover-write-status" || r.Method != http.MethodGet {
			inner.ServeHTTP(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+supSecret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"active":true}`))
		once.Do(func() { close(seen) })
	}))
	defer sup.Close()
	f.cfg.SupervisorURL, f.cfg.SupervisorSecret = sup.URL, supSecret

	type opened struct {
		app *App
		err error
	}
	done := make(chan opened, 1)
	go func() {
		app, err := Open(ctx, f.cfg)
		done <- opened{app, err}
	}()
	select {
	case <-seen:
	case o := <-done:
		if o.app != nil {
			_ = o.app.Close()
		}
		t.Fatalf("core did not verify the active bring-back: %v", o.err)
	case <-time.After(45 * time.Second):
		t.Fatal("core did not ask the supervisor about the active bring-back")
	}
	select {
	case o := <-done:
		if o.app != nil {
			_ = o.app.Close()
		}
		t.Fatalf("the core started while the bring-back was still writing: %v", o.err)
	case <-time.After(3 * time.Second):
	}
	if _, err := side.ExecContext(ctx, `COMMIT PREPARED '`+gid+`'`); err != nil {
		t.Fatal(err)
	}
	o := <-done
	if o.err != nil {
		t.Fatal(o.err)
	}
	f.app = o.app
	h := o.app.Handler()
	f.handler.Store(&h)

	if n := f.count(`SELECT balance_cents FROM core.trust_balance_cache WHERE matter_id = $1`, matter); n != -200_00 {
		t.Fatalf("rebuilt matter balance %d, want -20000", n)
	}
	if n := f.count(`SELECT COUNT(*) FROM core.trust_flags WHERE trust_entry_id = $1 AND matter_id = $2 AND resolved_at = 0`, string(entry), matter); n < 1 {
		t.Fatal("the brought-back withdrawal raised no below-zero flag")
	}
	f.admin.must(http.StatusOK, "GET", "/api/v1/me", nil)
}
