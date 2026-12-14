package courtcal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"os"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestPostgresEnqueueConflictKeepsTheTransaction(t *testing.T) {
	raw := os.Getenv("TOGAVSU_TEST_DATABASE_URL")
	if raw == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("TOGAVSU_TEST_DATABASE_URL is required in CI")
		}
		t.Skip("TOGAVSU_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	admin, err := db.OpenPostgres(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	sum := sha256.Sum256([]byte("courtcal/" + t.Name()))
	name := "cc" + hex.EncodeToString(sum[:8])
	if _, err := admin.ExecContext(ctx, "DROP DATABASE IF EXISTS "+name); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		admin, err := db.OpenPostgres(raw, "")
		if err != nil {
			return
		}
		defer admin.Close()
		_, _ = admin.ExecContext(context.Background(), `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, name)
		_, _ = admin.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+name)
	})
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	plain, err := db.OpenPostgres(u.String(), "")
	if err != nil {
		t.Fatal(err)
	}
	ms, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Apply(ctx, plain, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms}); err != nil {
		t.Fatal(err)
	}
	plain.Close()
	pool, err := db.OpenPostgres(u.String(), "core")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	store := NewPostgres(pool)
	file, version := domain.ID("file-1"), domain.ID("ver-1")
	err = audit.WithTx(ctx, pool, func(ctx context.Context) error {
		ok, err := store.Enqueue(ctx, Job{ID: domain.ID("job-1"), FileID: file, VersionID: version})
		if err != nil || !ok {
			t.Fatal(err, ok)
		}
		ok, err = store.Enqueue(ctx, Job{ID: domain.ID("job-2"), FileID: file, VersionID: version, RenditionID: domain.ID("rend-9")})
		if err != nil {
			return err
		}
		if ok {
			t.Fatal("repeat publication inserted a second job")
		}
		_, err = audit.Conn(ctx, pool).ExecContext(ctx, `INSERT INTO court_calendar_rules (id, phrase, anchor, offset_days, title, active) VALUES ('rule-1','x','hearing',1,'t',1)`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	got, found, err := store.JobByVersion(context.Background(), file, version)
	if err != nil || !found || got.RenditionID != "rend-9" || got.Status != jobQueued {
		t.Fatalf("waiting job: found=%v err=%v %+v", found, err, got)
	}
}
