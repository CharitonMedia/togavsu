package files

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// PostgreSQL itself refuses COMMIT of an ordinary upload, once with a
// serialization failure and once by answering ROLLBACK to a transaction that
// had already failed. Both are certain rollbacks, not unknown outcomes: no row,
// no stored object, no notice. The next upload commits and notifies once.
func TestPGCreateServerRollbackAtCommitDeletesBytes(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	before := e.objects()
	rows := func(name string) int {
		var n int
		if err := e.pool.QueryRowContext(ctx, `SELECT count(*) FROM files WHERE name = $1`, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	notices := func() int {
		e.versionMu.Lock()
		defer e.versionMu.Unlock()
		return len(e.versions)
	}

	// A deferred trigger runs at COMMIT, so the server's refusal is COMMIT's
	// own reply.
	for _, stmt := range []string{
		`CREATE FUNCTION synthetic_reject_at_commit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.name = 'Rejected.txt' THEN
				RAISE EXCEPTION 'synthetic serialization conflict at commit' USING ERRCODE = 'serialization_failure';
			END IF;
			RETURN NULL;
		END $$`,
		`CREATE CONSTRAINT TRIGGER synthetic_reject_at_commit AFTER INSERT ON files
			DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION synthetic_reject_at_commit()`,
	} {
		if _, err := e.pool.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	_, err := e.svc.Create(ctx, e.staff, NewFile{Name: "Rejected.txt", MatterID: e.open}, strings.NewReader("synthetic"), 9)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != serializationFailure || errors.Is(err, ErrCommitUnknown) {
		t.Fatalf("serialization failure at COMMIT: %v", err)
	}
	if rows("Rejected.txt") != 0 || e.objects() != before || notices() != 0 {
		t.Fatalf("a refused COMMIT left rows=%d objects=%d (was %d) notices=%d", rows("Rejected.txt"), e.objects(), before, notices())
	}

	// A statement fails inside the body and its error is dropped, so the
	// transaction is aborted and PostgreSQL answers COMMIT with ROLLBACK.
	_, err = e.svc.create(ctx, e.staff, NewFile{Name: "Aborted.txt", MatterID: e.open}, strings.NewReader("synthetic"), 9, "",
		func(ctx context.Context, _ fileRow, _ domain.FileVersion) error {
			tx := audit.Tx(ctx, e.pool)
			if tx == nil {
				return errors.New("no file transaction")
			}
			_, _ = tx.ExecContext(ctx, `SELECT 1/0`)
			return nil
		})
	if !errors.Is(err, pgx.ErrTxCommitRollback) || errors.Is(err, ErrCommitUnknown) {
		t.Fatalf("COMMIT answered with ROLLBACK: %v", err)
	}
	if rows("Aborted.txt") != 0 || e.objects() != before || notices() != 0 {
		t.Fatalf("a ROLLBACK reply left rows=%d objects=%d (was %d) notices=%d", rows("Aborted.txt"), e.objects(), before, notices())
	}

	f, err := e.svc.Create(ctx, e.staff, NewFile{Name: "Normal.txt", MatterID: e.open}, strings.NewReader("synthetic"), 9)
	if err != nil {
		t.Fatal(err)
	}
	e.versionMu.Lock()
	got := append([]VersionCreated(nil), e.versions...)
	errs := len(e.versionErrs)
	e.versionMu.Unlock()
	if len(got) != 1 || got[0].FileID != f.ID || errs != 0 || e.objects() != before+1 {
		t.Fatalf("normal upload: notices %+v errors=%d objects=%d", got, errs, e.objects())
	}
}
