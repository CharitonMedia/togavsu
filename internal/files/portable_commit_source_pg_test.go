package files_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// A verified source whose system and dataset names are unusual but valid
// passes registration, staging, and approval, and the approved commit stores
// it with the names exactly as approved: inner spaces, a slash, a backslash,
// and dots. The names are opaque labels. Names that registration refuses, and
// source ids with spaces, are still refused by the writer.
func TestCommitStoresSourceNamesExactlyAsApproved(t *testing.T) {
	for _, names := range [][2]string{
		{"Legacy DMS", "Smith Firm 2019 export"},
		{`Legacy\DMS`, "Smith/2019"},
		{"..", "./exports/../2019 Ünïcode"},
	} {
		t.Run(names[0]+" "+names[1], func(t *testing.T) {
			ctx := context.Background()
			w := newSourceWorld(t, names[0], names[1])
			req := w.approve(t)
			before := w.env.Notified()
			first, err := w.commit.Commit(ctx, w.admin, req)
			if err != nil || first.Repeated {
				t.Fatalf("commit %+v %v", first, err)
			}
			assertCommittedOriginal(t, w, first)
			assertOneArrival(t, w, before, first)
			var system, dataset string
			if err := w.pool.QueryRowContext(ctx, `SELECT source_system, dataset_id FROM portable_document_provenance WHERE file_id = $1`, string(first.FileID)).Scan(&system, &dataset); err != nil {
				t.Fatal(err)
			}
			if system != names[0] || dataset != names[1] {
				t.Fatalf("stored %q %q, approved %q %q", system, dataset, names[0], names[1])
			}
			again, err := w.commit.Commit(ctx, w.admin, req)
			if err != nil || !again.Repeated || again.FileID != first.FileID || again.VersionID != first.VersionID {
				t.Fatalf("replay %+v %v", again, err)
			}
			if w.env.Notified() != before+1 {
				t.Fatal("replay notified again")
			}
		})
	}

	ctx := context.Background()
	w := newSourceWorld(t, "Legacy DMS", "Smith/2019")
	w.approve(t)
	svc := w.env.Service()
	for name, hurt := range map[string]func(*files.PortableOriginal){
		"leading space":  func(in *files.PortableOriginal) { in.SourceSystem = " Legacy DMS" },
		"trailing space": func(in *files.PortableOriginal) { in.DatasetID = "Smith/2019 " },
		"tab":            func(in *files.PortableOriginal) { in.SourceSystem = "Legacy\tDMS" },
		"newline":        func(in *files.PortableOriginal) { in.DatasetID = "Smith\n2019" },
		"nul":            func(in *files.PortableOriginal) { in.DatasetID = "Smith\x002019" },
		"not utf-8":      func(in *files.PortableOriginal) { in.SourceSystem = "Legacy\xffDMS" },
		"too long":       func(in *files.PortableOriginal) { in.SourceSystem = strings.Repeat("s", 1<<8+1) },
		"empty":          func(in *files.PortableOriginal) { in.SourceSystem = "" },
		"spaced file id": func(in *files.PortableOriginal) { in.SourceFileID = "file 1" },
		"slashed file":   func(in *files.PortableOriginal) { in.SourceFileID = "file/1" },
		"spaced version": func(in *files.PortableOriginal) { in.SourceVersionID = "ver 1" },
		"spaced install": func(in *files.PortableOriginal) { in.InstallationID = "install 1" },
	} {
		in := w.replayOriginal(w.admin)
		in.BeforeCommit = nil
		hurt(&in)
		_, err := svc.ImportPortableOriginal(ctx, w.admin, in, strings.NewReader(originalBody))
		var api *domain.APIError
		if !errors.As(err, &api) || api.Code != domain.CodeValidation {
			t.Errorf("%s: %v", name, err)
		}
	}
	if count(t, w.pool, `SELECT count(*) FROM files`) != 0 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 0 {
		t.Fatal("a refused identity wrote a file or provenance row")
	}
}

// PostgreSQL refuses the approved commit at COMMIT with a serialization
// failure. That is a certain rollback: the stored bytes are deleted, no row or
// notice is left, and it is not reported as unknown. The same request then
// commits and notifies once.
func TestCommitSerializationFailureAtCommitDeletesBytes(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	req := w.approve(t)
	before := w.env.Notified()
	objects := localObjects(t, w)
	for _, stmt := range []string{
		`CREATE FUNCTION synthetic_reject_at_commit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			RAISE EXCEPTION 'synthetic serialization conflict at commit' USING ERRCODE = 'serialization_failure';
		END $$`,
		`CREATE CONSTRAINT TRIGGER synthetic_reject_at_commit AFTER INSERT ON portable_document_provenance
			DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION synthetic_reject_at_commit()`,
	} {
		if _, err := w.pool.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	_, err := w.commit.Commit(ctx, w.admin, req)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "40001" || errors.Is(err, files.ErrCommitUnknown) {
		t.Fatalf("serialization failure at COMMIT: %v", err)
	}
	assertNoFile(t, w)
	if localObjects(t, w) != objects {
		t.Fatal("a refused COMMIT left stored bytes")
	}
	if w.env.Notified() != before {
		t.Fatal("a refused COMMIT sent an arrival notice")
	}

	if _, err := w.pool.ExecContext(ctx, `DROP TRIGGER synthetic_reject_at_commit ON portable_document_provenance`); err != nil {
		t.Fatal(err)
	}
	got, err := w.commit.Commit(ctx, w.admin, req)
	if err != nil || got.Repeated {
		t.Fatalf("commit after the refused COMMIT %+v %v", got, err)
	}
	assertCommittedOriginal(t, w, got)
	assertOneArrival(t, w, before, got)
	if localObjects(t, w) != objects+1 {
		t.Fatal("the committed original is not the only stored object")
	}
}

// A statement in the import transaction fails and its error is dropped, so
// PostgreSQL answers COMMIT with ROLLBACK. That is a certain rollback: the
// bytes are deleted and no row or notice is left. The approved commit then
// writes the original and notifies once.
func TestImportAnsweredWithRollbackDeletesBytes(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	req := w.approve(t)
	before := w.env.Notified()
	objects := localObjects(t, w)
	in := w.replayOriginal(w.admin)
	check := in.BeforeCommit
	in.NotifyArrival = true
	in.BeforeCommit = func(ctx context.Context) error {
		if err := check(ctx); err != nil {
			return err
		}
		tx := audit.Tx(ctx, w.pool)
		if tx == nil {
			return errors.New("no file transaction")
		}
		_, _ = tx.ExecContext(ctx, `SELECT 1/0`)
		return nil
	}
	_, err := w.env.Service().ImportPortableOriginal(ctx, w.admin, in, strings.NewReader(originalBody))
	if !errors.Is(err, pgx.ErrTxCommitRollback) || errors.Is(err, files.ErrCommitUnknown) {
		t.Fatalf("COMMIT answered with ROLLBACK: %v", err)
	}
	assertNoFile(t, w)
	if localObjects(t, w) != objects {
		t.Fatal("a ROLLBACK reply left stored bytes")
	}
	if w.env.Notified() != before {
		t.Fatal("a ROLLBACK reply sent an arrival notice")
	}

	got, err := w.commit.Commit(ctx, w.admin, req)
	if err != nil || got.Repeated {
		t.Fatalf("commit after the ROLLBACK reply %+v %v", got, err)
	}
	assertCommittedOriginal(t, w, got)
	assertOneArrival(t, w, before, got)
	if localObjects(t, w) != objects+1 {
		t.Fatal("the committed original is not the only stored object")
	}
}
