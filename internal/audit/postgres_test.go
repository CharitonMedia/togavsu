package audit

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestNonOwnerRoleCannotChangeAuditRows(t *testing.T) {
	ctx := context.Background()
	sqlDB := openCoreDB(t)
	if err := InstallPrivileges(ctx, sqlDB); err != nil {
		t.Fatal(err)
	}
	store := NewPostgres(sqlDB)
	svc, err := New(store, func() time.Time { return time.Unix(1_700_000_000, 0).UTC() })
	if err != nil {
		t.Fatal(err)
	}
	who := domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceAPIToken, ModuleID: "mod-test"}
	row, err := svc.Record(ctx, who, Change{
		Entity: "matter", EntityID: domain.SystemUserID, Field: "name", Old: "A", New: "B", Reason: "rename",
	})
	if err != nil {
		t.Fatal(err)
	}
	if row.Source != string(domain.SourceAPIToken) || !strings.Contains(row.Reason, "module=mod-test") {
		t.Fatalf("provenance %+v", row)
	}
	if err := RawAsWriter(ctx, sqlDB, "UPDATE audit_log SET reason = 'raw' WHERE id = $1", string(row.ID)); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatal(err)
	}
	if err := RawAsWriter(ctx, sqlDB, "DELETE FROM audit_log WHERE id = $1", string(row.ID)); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatal(err)
	}
	got, err := svc.Get(ctx, row.ID)
	if err != nil || got.NewValue != "B" || got.Reason != row.Reason {
		t.Fatalf("row changed: %+v %v", got, err)
	}
	if err := svc.Mutate(ctx, row.ID); err == nil {
		t.Fatal("service mutate")
	}
	typ := reflect.TypeOf(store)
	for i := 0; i < typ.NumMethod(); i++ {
		name := typ.Method(i).Name
		if strings.Contains(name, "Update") || strings.Contains(name, "Delete") {
			t.Fatalf("production store has %s", name)
		}
	}
}

func openCoreDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn, err := adminDSN()
	if err != nil {
		t.Fatal(err)
	}
	admin, err := db.OpenPostgres(dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if err := admin.PingContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(t.Name()))
	name := "t" + hex.EncodeToString(sum[:8])
	if _, err := admin.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+name); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.ExecContext(context.Background(), "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		admin, err := db.OpenPostgres(dsn, "")
		if err != nil {
			return
		}
		defer admin.Close()
		_, _ = admin.ExecContext(context.Background(), `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, name)
		_, _ = admin.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+name)
	})
	testDSN, err := withDatabase(dsn, name)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := db.OpenPostgres(testDSN, "")
	if err != nil {
		t.Fatal(err)
	}
	ms, err := db.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Apply(context.Background(), plain, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms}); err != nil {
		t.Fatal(err)
	}
	_ = plain.Close()
	out, err := db.OpenPostgres(testDSN, "core")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.Close() })
	return out
}

func adminDSN() (string, error) {
	raw := os.Getenv("TOGAVSU_TEST_DATABASE_URL")
	if raw == "" {
		return "", errors.New("TOGAVSU_TEST_DATABASE_URL is required")
	}
	return raw, nil
}

func withDatabase(raw, name string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	u.Path = "/" + name
	return u.String(), nil
}

func TestPostgresURLIsRequired(t *testing.T) {
	t.Setenv("TOGAVSU_TEST_DATABASE_URL", "")
	if _, err := adminDSN(); err == nil {
		t.Fatal("expected a missing database URL to fail")
	}
}

func TestPerTestDatabaseKeepsAdminURL(t *testing.T) {
	raw := "postgres://togavsu:synthetic-postgres-password@127.0.0.1:5432/togavsu?sslmode=disable"
	got, err := withDatabase(raw, "t0123")
	if err != nil {
		t.Fatal(err)
	}
	want := "postgres://togavsu:synthetic-postgres-password@127.0.0.1:5432/t0123?sslmode=disable"
	if got != want {
		t.Fatalf("got %s", got)
	}
}

// A row an earlier database held goes back with its own id, time, actor and source,
// and a row the log already has is left alone.
func TestRecoverPutsBackARowAsItWas(t *testing.T) {
	ctx := context.Background()
	sqlDB := openCoreDB(t)
	if err := InstallPrivileges(ctx, sqlDB); err != nil {
		t.Fatal(err)
	}
	svc, err := New(NewPostgres(sqlDB), func() time.Time { return time.Unix(1_700_000_000, 0).UTC() })
	if err != nil {
		t.Fatal(err)
	}
	who := domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceAPIToken, TokenID: "tok-1"}
	row, err := svc.Record(ctx, who, Change{Entity: "restore", EntityID: domain.SystemUserID, Field: "scheduled", New: "backup b-1"})
	if err != nil {
		t.Fatal(err)
	}
	if added, err := svc.Recover(ctx, row); err != nil || added {
		t.Fatalf("recover of a row the log has: %v %v", added, err)
	}
	lost := row
	lost.ID, err = domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	lost.CreatedAt = time.Unix(1_600_000_000, 0).UTC()
	lost.UpdatedAt = lost.CreatedAt
	lost.Field = "cancelled"
	if added, err := svc.Recover(ctx, lost); err != nil || !added {
		t.Fatalf("recover of a lost row: %v %v", added, err)
	}
	got, err := svc.Get(ctx, lost.ID)
	if err != nil || !got.CreatedAt.Equal(lost.CreatedAt) || got.ActorID != lost.ActorID || got.Source != lost.Source ||
		got.Reason != lost.Reason || got.Field != "cancelled" {
		t.Fatalf("got %+v %v, want %+v", got, err, lost)
	}
}

// TestRowsLooksUpOnlyTheGivenIDs: a lookup by ids returns only those rows of
// the record, and an empty list returns none.
func TestRowsLooksUpOnlyTheGivenIDs(t *testing.T) {
	ctx := context.Background()
	sqlDB := openCoreDB(t)
	if err := InstallPrivileges(ctx, sqlDB); err != nil {
		t.Fatal(err)
	}
	store := NewPostgres(sqlDB)
	svc, err := New(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	who := domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
	record := func(entity domain.ID, value string) domain.ID {
		t.Helper()
		row, err := svc.Record(ctx, who, Change{Entity: "backup_upload", EntityID: entity, Field: "received", New: value})
		if err != nil {
			t.Fatal(err)
		}
		return row.ID
	}
	mine, other := domain.ID("rows-by-id-upload"), domain.ID("rows-by-id-other")
	first, _, third := record(mine, "a"), record(mine, "b"), record(mine, "c")
	elsewhere := record(other, "d")
	got, err := store.Rows(ctx, RowQuery{Entity: "backup_upload", EntityID: mine, Field: "received", IDs: []domain.ID{third, first, elsewhere, "missing"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID == got[1].ID || (got[0].ID != first && got[0].ID != third) || (got[1].ID != first && got[1].ID != third) {
		t.Fatalf("rows by id: %+v", got)
	}
	all, err := store.Rows(ctx, RowQuery{Entity: "backup_upload", Field: "received"})
	if err != nil || len(all) != 4 {
		t.Fatalf("rows across records: %+v, %v", all, err)
	}
	none, err := store.Rows(ctx, RowQuery{Entity: "backup_upload", EntityID: mine, IDs: []domain.ID{}})
	if err != nil || len(none) != 0 {
		t.Fatalf("rows for no ids: %+v, %v", none, err)
	}
}

// A row that only says something was looked at doesn't wait for the disk. Every other row
// does, and so does a look recorded inside a caller's transaction.
func TestOnlyReadRowsSkipTheDiskWait(t *testing.T) {
	ctx := context.Background()
	sqlDB := openCoreDB(t)
	if err := InstallPrivileges(ctx, sqlDB); err != nil {
		t.Fatal(err)
	}
	store := NewPostgres(sqlDB)
	setting := func(ctx context.Context) (got string) {
		t.Helper()
		if err := store.asWriter(ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, "SHOW synchronous_commit").Scan(&got)
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	read := context.WithValue(ctx, readKey{}, true)
	if got := setting(read); got != "off" {
		t.Errorf("a look commits with synchronous_commit %s", got)
	}
	if got := setting(ctx); got != "on" {
		t.Errorf("a change commits with synchronous_commit %s", got)
	}
	if err := WithTx(read, sqlDB, func(ctx context.Context) error {
		if got := setting(ctx); got != "on" {
			t.Errorf("a look inside a transaction set synchronous_commit %s", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	svc, err := New(store, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	who := domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceModule, ModuleID: "mod-test"}
	row, err := svc.Record(ctx, who, Change{Entity: "module:mod-test", EntityID: domain.SystemUserID, Field: "settings_read", Read: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Get(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
}
