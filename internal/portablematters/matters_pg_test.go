package portablematters

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"testing"
	"testing/fstest"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/portabledocuments"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

type world struct {
	pool     *sql.DB
	store    *practice.Durable
	practice *practice.Service
	files    *files.Service
	writer   *Service
	admin    domain.Principal
}

var source = files.PortableSource{InstallationID: "install-synthetic", SourceSystem: "mycase", DatasetID: "dataset-synthetic"}

// Synthetic matters only. A run creates each titled matter with an exactly
// named active practice area and links it in the same transaction; it keeps a
// stored link unchanged, reports every other case with a fixed reason, and a
// second run creates nothing.
func TestCreateLinksNewMattersAndHonorsStoredLinks(t *testing.T) {
	w := openWorld(t)
	ctx := context.Background()
	probate, err := w.practice.CreateArea(ctx, w.admin, "Synthetic Probate", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	closed, err := w.practice.CreateArea(ctx, w.admin, "Synthetic Closed", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	off := false
	if _, err := w.practice.UpdateArea(ctx, w.admin, closed.ID, closed.Name, nil, &off); err != nil {
		t.Fatal(err)
	}
	existing, err := w.practice.CreateMatter(ctx, w.admin, practice.MatterInput{Name: "Synthetic Existing", PracticeAreaID: probate.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.pool.ExecContext(ctx, `INSERT INTO portable_matter_mapping (installation_id, source_system, dataset_id, source_matter_id, matter_id, created_at, created_by)
		VALUES ($1,$2,$3,'matters:5005',$4,0,$5)`, source.InstallationID, source.SourceSystem, source.DatasetID, string(existing.ID), string(w.admin.UserID)); err != nil {
		t.Fatal(err)
	}
	staged := []portabledocuments.StagedMatter{
		{SourceID: "matters:5001", Title: "Synthetic Estate Matter", PracticeArea: "Synthetic Probate"},
		{SourceID: "matters:5002", Title: "Synthetic Unknown Area", PracticeArea: "Synthetic Unknown"},
		{SourceID: "matters:5003", PracticeArea: "Synthetic Probate"},
		{SourceID: "matters:5004", Title: "Synthetic Inactive", PracticeArea: "Synthetic Closed"},
		{SourceID: "matters:5005", Title: "Renamed In Source", PracticeArea: "Synthetic Probate"},
		{SourceID: "matters:5006", Title: "Synthetic No Area"},
		{SourceID: "matters:has space", Title: "Synthetic Spaced", PracticeArea: "Synthetic Probate"},
	}
	before := countRows(t, w.pool, `SELECT count(*) FROM matters`)
	first, err := w.writer.Create(ctx, w.admin, Request{Source: source, Matters: staged})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Created) != 1 || first.Created[0].SourceMatterID != "matters:5001" || first.AlreadyLinked != 1 {
		t.Fatalf("first run %+v", first)
	}
	want := []Problem{
		{SourceMatterID: "matters:5002", Reason: PracticeAreaUnmapped},
		{SourceMatterID: "matters:5003", Reason: TitleUnavailable},
		{SourceMatterID: "matters:5004", Reason: PracticeAreaInactive},
		{SourceMatterID: "matters:5006", Reason: PracticeAreaUnavailable},
		{SourceMatterID: "matters:has space", Reason: SourceIDUnusable},
	}
	if len(first.NotCreated) != len(want) {
		t.Fatalf("not created %+v", first.NotCreated)
	}
	for i := range want {
		if first.NotCreated[i] != want[i] {
			t.Fatalf("not created %d %+v want %+v", i, first.NotCreated[i], want[i])
		}
	}
	if len(first.UnmappedAreas) != 1 || first.UnmappedAreas[0] != "Synthetic Unknown" {
		t.Fatalf("unmapped areas %v", first.UnmappedAreas)
	}
	if countRows(t, w.pool, `SELECT count(*) FROM matters`) != before+1 {
		t.Fatal("the run wrote the wrong number of matters")
	}
	created := first.Created[0].MatterID
	var name, area, status string
	if err := w.pool.QueryRowContext(ctx, `SELECT name, practice_area_id, status FROM matters WHERE id = $1`, string(created)).Scan(&name, &area, &status); err != nil {
		t.Fatal(err)
	}
	if name != "Synthetic Estate Matter" || area != string(probate.ID) || status != practice.StatusOpen {
		t.Fatalf("created matter %q %q %q", name, area, status)
	}
	if countRows(t, w.pool, `SELECT count(*) FROM matter_parties WHERE matter_id = $1`, string(created)) != 0 {
		t.Fatal("a party was invented")
	}
	stored, err := w.files.PortableMatterMappings(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2 || stored[0].SourceMatterID != "matters:5001" || stored[0].MatterID != created ||
		stored[1].SourceMatterID != "matters:5005" || stored[1].MatterID != existing.ID {
		t.Fatalf("stored links %+v", stored)
	}
	view, err := w.practice.GetMatter(ctx, w.admin, existing.ID)
	if err != nil || view.Matter.Name != "Synthetic Existing" {
		t.Fatalf("the linked matter changed: %+v %v", view.Matter, err)
	}

	// A verified upload in another retained namespace must replay these
	// mappings in the same firm database.
	retained := source
	retained.InstallationID = "retained-synthetic-install"
	again, err := w.writer.Create(ctx, w.admin, Request{Source: retained, Matters: staged})
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Created) != 0 || again.AlreadyLinked != 2 || len(again.NotCreated) != len(want) {
		t.Fatalf("second run %+v", again)
	}
	if countRows(t, w.pool, `SELECT count(*) FROM matters`) != before+1 || countRows(t, w.pool, `SELECT count(*) FROM portable_matter_mapping`) != 2 {
		t.Fatal("the second run wrote again")
	}

	// Another dataset is its own key: the same source id creates its own matter.
	other := source
	other.DatasetID = "dataset-synthetic-2"
	third, err := w.writer.Create(ctx, w.admin, Request{Source: other, Matters: staged[:1]})
	if err != nil || len(third.Created) != 1 || third.Created[0].MatterID == created {
		t.Fatalf("other dataset %+v %v", third, err)
	}
}

// A link that cannot be stored rolls its matter back: the matter row and the
// link commit together or not at all.
func TestAfterRowsFailureRollsTheMatterBack(t *testing.T) {
	w := openWorld(t)
	ctx := context.Background()
	area, err := w.practice.CreateArea(ctx, w.admin, "Synthetic Probate", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	before := countRows(t, w.pool, `SELECT count(*) FROM matters`)
	fault := errors.New("synthetic link failure")
	err = w.store.Transact(ctx, w.practice, func(ctx context.Context, local *practice.Service) error {
		matter, err := local.CreateMatter(ctx, w.admin, practice.MatterInput{Name: "Synthetic Rolled Back", PracticeAreaID: area.ID})
		if err != nil {
			return err
		}
		return practice.AfterRows(ctx, func(ctx context.Context) error {
			if err := w.files.LinkNewPortableMatter(ctx, w.admin, source, "matters:6001", matter.ID); err != nil {
				return err
			}
			return fault
		})
	})
	if !errors.Is(err, fault) {
		t.Fatalf("transact: %v", err)
	}
	if countRows(t, w.pool, `SELECT count(*) FROM matters`) != before || countRows(t, w.pool, `SELECT count(*) FROM portable_matter_mapping`) != 0 {
		t.Fatal("a failed link left a matter or a link behind")
	}
	rows, err := w.practice.ListMatters(ctx, w.admin, "", "")
	if err != nil || len(rows) != 0 {
		t.Fatalf("practice memory kept the rolled-back matter: %d %v", len(rows), err)
	}
	if err := w.files.LinkNewPortableMatter(ctx, w.admin, source, "matters:6001", area.ID); !errors.Is(err, files.ErrPortableNoTransaction) {
		t.Fatalf("link outside a transaction: %v", err)
	}
	if err := practice.AfterRows(ctx, func(context.Context) error { return nil }); !errors.Is(err, practice.ErrNoUnit) {
		t.Fatalf("after rows outside a unit: %v", err)
	}
}

// A source matter whose requested link was refused is excluded from the run:
// it is not created, not counted as linked, and not reported again here,
// whether it has no link yet or a stored link the administrator asked to
// change. The other staged matters are created as usual, and a later run
// without the exclusion creates the excluded one. Synthetic matters only.
func TestCreateLeavesExcludedSourceMattersAlone(t *testing.T) {
	w := openWorld(t)
	ctx := context.Background()
	probate, err := w.practice.CreateArea(ctx, w.admin, "Synthetic Probate", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	existing, err := w.practice.CreateMatter(ctx, w.admin, practice.MatterInput{Name: "Synthetic Existing", PracticeAreaID: probate.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.pool.ExecContext(ctx, `INSERT INTO portable_matter_mapping (installation_id, source_system, dataset_id, source_matter_id, matter_id, created_at, created_by)
		VALUES ($1,$2,$3,'matters:6003',$4,0,$5)`, source.InstallationID, source.SourceSystem, source.DatasetID, string(existing.ID), string(w.admin.UserID)); err != nil {
		t.Fatal(err)
	}
	staged := []portabledocuments.StagedMatter{
		{SourceID: "matters:6001", Title: "Synthetic Kept", PracticeArea: "Synthetic Probate"},
		{SourceID: "matters:6002", Title: "Synthetic Refused New", PracticeArea: "Synthetic Probate"},
		{SourceID: "matters:6003", Title: "Synthetic Refused Linked", PracticeArea: "Synthetic Probate"},
	}
	before := countRows(t, w.pool, `SELECT count(*) FROM matters`)
	out, err := w.writer.Create(ctx, w.admin, Request{Source: source, Matters: staged, Excluded: []string{"matters:6002", "matters:6003"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Created) != 1 || out.Created[0].SourceMatterID != "matters:6001" || out.AlreadyLinked != 0 || len(out.NotCreated) != 0 {
		t.Fatalf("excluded run %+v", out)
	}
	if countRows(t, w.pool, `SELECT count(*) FROM matters`) != before+1 ||
		countRows(t, w.pool, `SELECT count(*) FROM portable_matter_mapping WHERE source_matter_id = 'matters:6002'`) != 0 {
		t.Fatal("an excluded source matter was created or linked")
	}
	all, err := w.writer.Create(ctx, w.admin, Request{Source: source, Matters: staged[1:2], Excluded: []string{"matters:6002"}})
	if err != nil || len(all.Created) != 0 || len(all.NotCreated) != 0 || all.AlreadyLinked != 0 {
		t.Fatalf("a run that excludes every staged matter %+v %v", all, err)
	}
	later, err := w.writer.Create(ctx, w.admin, Request{Source: source, Matters: staged})
	if err != nil || len(later.Created) != 1 || later.Created[0].SourceMatterID != "matters:6002" || later.AlreadyLinked != 2 {
		t.Fatalf("a later run without the exclusion %+v %v", later, err)
	}
}

func openWorld(t *testing.T) *world {
	t.Helper()
	ctx := context.Background()
	pool := mattersDB(t)
	at := int64(0)
	admin, err := domain.ComposeV7(1_767_225_600_000, 4, 5)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		id    domain.ID
		roles string
	}{{domain.SystemUserID, `[]`}, {admin, `["admin"]`}} {
		if _, err := pool.ExecContext(ctx, `INSERT INTO users (id, created_at, updated_at, created_by, name, email, roles, active,
default_hourly_rate_cents, contact_id, bar_number, bar_state) VALUES ($1,$2,$2,$3,'Synthetic user',$4,$5,1,0,NULL,'','')
ON CONFLICT (id) DO NOTHING`, string(row.id), at, string(domain.SystemUserID), string(row.id)+"@example.invalid", row.roles); err != nil {
			t.Fatal(err)
		}
	}
	store, err := practice.OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.EnableProjection(ctx); err != nil {
		t.Fatal(err)
	}
	key := bytes.Repeat([]byte{7}, 32)
	svc := practice.NewWithKey(store, nil, key)
	aud, err := audit.New(audit.NewPostgres(pool), nil)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := settings.New(settings.NewMemory(), aud)
	if err != nil {
		t.Fatal(err)
	}
	documents, err := files.New(files.Config{
		Pool: pool, Audit: aud, Settings: reg, Directory: files.PracticeDirectory{Store: store},
		Matters: svc.Policy.Matters, Key: key, StagingDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	writer, err := New(store, svc, documents)
	if err != nil {
		t.Fatal(err)
	}
	return &world{
		pool: pool, store: store, practice: svc, files: documents, writer: writer,
		admin: domain.Principal{UserID: admin, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI},
	}
}

func countRows(t *testing.T, pool *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func mattersDB(t *testing.T) *sql.DB {
	t.Helper()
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
	sum := sha256.Sum256([]byte("portable-matters/" + t.Name()))
	name := "m" + hex.EncodeToString(sum[:8])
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
	ms, err := db.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	// Gather every migration before applying the ordered set, as the composed
	// core does. 1801 adds the matter intake columns practice writes.
	for _, name := range []string{"1550_event_module.sql", "1801_matter_intake.sql"} {
		extra, err := os.ReadFile("../core/migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		release, err := db.LoadFS(fstest.MapFS{name: {Data: extra}})
		if err != nil {
			t.Fatal(err)
		}
		ms = append(ms, release...)
	}
	if err := db.Apply(ctx, plain, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms}); err != nil {
		t.Fatal(err)
	}
	_ = plain.Close()
	out, err := db.OpenPostgres(u.String(), "core")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.Close() })
	if err := audit.InstallPrivileges(ctx, out); err != nil {
		t.Fatal(err)
	}
	return out
}
