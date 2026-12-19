package courtcal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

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
	running, ver2 := domain.ID("file-2"), domain.ID("ver-2")
	if _, err := store.Enqueue(ctx, Job{ID: domain.ID("job-run"), FileID: running, VersionID: ver2}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, `UPDATE court_calendar_jobs SET status = 'running', lease_owner = 'worker', lease_until = $1 WHERE file_id = $2`, domain.UnixMicroUTC(time.Now().Add(time.Minute)), string(running)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Enqueue(ctx, Job{ID: domain.ID("job-run-2"), FileID: running, VersionID: ver2, RenditionID: domain.ID("rend-late")}); err != nil {
		t.Fatal(err)
	}
	if err := store.Finish(ctx, domain.ID("job-run"), "worker", "old-claim"); err != nil {
		t.Fatal(err)
	}
	got, found, err = store.JobByVersion(ctx, running, ver2)
	if err != nil || !found || got.Status != jobQueued || got.RenditionID != "rend-late" {
		t.Fatalf("running job after its rendition arrived: found=%v err=%v %+v", found, err, got)
	}
	propID := domain.ID("prop-1")
	if _, _, err := store.Insert(ctx, Proposal{
		ID: propID, FileID: file, VersionID: version, Fingerprint: "fp-1", Kind: KindHearing, Title: "Hearing",
		Status: StatusPending, Date: "2026-03-03", LocationFrom: domain.ID("file-loc"), Supersedes: domain.ID("prop-old"),
	}); err != nil {
		t.Fatal(err)
	}
	updated, err := store.Update(ctx, propID, func(_ context.Context, p Proposal) (Proposal, []Decision, error) {
		p.VersionID = domain.ID("ver-new")
		p.RenditionID = domain.ID("rend-new")
		p.Excerpt = "cited passage"
		p.Page = "2"
		p.LocationFrom = domain.ID("file-loc-2")
		return p, []Decision{{ProposalID: propID, Action: "defer", Detail: "later"}}, nil
	})
	if err != nil || updated.VersionID != "ver-new" || updated.RenditionID != "rend-new" || updated.Excerpt != "cited passage" || updated.Page != "2" ||
		updated.LocationFrom != "file-loc-2" || updated.Supersedes != "prop-old" {
		t.Fatalf("stored version: %v %+v", err, updated)
	}
	err = audit.WithTx(ctx, pool, func(ctx context.Context) error {
		_, err := store.Update(ctx, propID, func(_ context.Context, p Proposal) (Proposal, []Decision, error) {
			p.Title = "should roll back"
			return p, nil, nil
		})
		if err != nil {
			return err
		}
		return errors.New("stop")
	})
	if err == nil || err.Error() != "stop" {
		t.Fatal(err)
	}
	kept, err := store.Get(ctx, propID)
	if err != nil || kept.Title != "Hearing" || kept.VersionID != "ver-new" {
		t.Fatalf("rolled back proposal: %v %+v", err, kept)
	}
	t.Run("attachment linking with an existing proposal", func(t *testing.T) {
		svc := &Service{d: Deps{Store: store}}
		const noticeID, attachmentID domain.ID = "unrelated-notice", "unrelated-attachment"
		if err := audit.WithTx(ctx, pool, func(ctx context.Context) error {
			return svc.NoteLinked(ctx, noticeID, attachmentID)
		}); err != nil {
			t.Fatal(err)
		}
		linked, err := store.Linked(ctx, noticeID)
		if err != nil || len(linked) != 1 || linked[0] != attachmentID {
			t.Fatalf("committed attachment link: %v %v", linked, err)
		}
	})
	notice := Proposal{
		ID: "prop-notice", FileID: "file-n", VersionID: version, MatterID: "matter-1",
		Fingerprint: "setting|2026-03-03||status conference|matter-1", Kind: KindHearing,
		Title: "Status conference", Date: "2026-03-03", Status: StatusPending,
	}
	attachment := Proposal{
		ID: "prop-attach", FileID: "file-a", VersionID: version, MatterID: "matter-1",
		Fingerprint: "setting|2026-03-03|9:00 AM|status conference|matter-1", Kind: KindHearing,
		Title: "Status conference", Date: "2026-03-03", Time: "9:00 AM", Status: StatusPending,
	}
	if _, _, err := store.Insert(ctx, notice); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Insert(ctx, attachment); err != nil {
		t.Fatal(err)
	}
	winner, merged, err := store.Combine(ctx, notice.ID, attachment.ID, func(_ context.Context, p Proposal) (Proposal, error) {
		p.Time = attachment.Time
		p.TimeFrom = attachment.FileID
		p.LocationFrom = attachment.FileID
		p.Fingerprint = attachment.Fingerprint
		return p, nil
	})
	if err != nil || !merged || winner.Fingerprint != attachment.Fingerprint || winner.Time != "9:00 AM" || winner.LocationFrom != attachment.FileID {
		t.Fatalf("combine: merged=%v err=%v %+v", merged, err, winner)
	}
	loser, err := store.Get(ctx, attachment.ID)
	if err != nil || loser.Status != StatusMerged {
		t.Fatalf("loser: %v %+v", err, loser)
	}
}
