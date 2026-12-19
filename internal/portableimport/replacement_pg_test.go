package portableimport_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentapproval"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentcommit"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/portablesource"
	"github.com/CharitonMedia/togavsu/internal/repository"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

const (
	replProfile   = "profile-1"
	replNamespace = "synthetic.namespace"
	replEvidence  = "evidence-1"
	replRevision  = "rev-2"
	replSystem    = "verified-system-9f3c2a7b"
	replDataset   = "verified-dataset-9f3c2a7b"
	replBody      = "synthetic-original-bytes-9f3c2a7b"
	replName      = "Letter.pdf"
	replSecret    = "raw-evidence-secret-9f3c2a7b"
	replSchema    = `{"type":"object","required":["id"],"properties":{"id":{"type":"string"}}}`
	replSavedAt   = "2026-12-16T15:30:00Z"
	replFile      = "file-1"
	replVersion   = "ver-1"
)

// A replacement with the same revision and no publication audit must not be
// committed. The seal rewrite used here is compiled only into these tests.
func TestCommitReplacementWithoutPublicationAudit(t *testing.T) {
	ctx := context.Background()
	w := newReplacementWorld(t)
	req := w.approve(t)
	scope := portableimport.Scope{Owner: w.install, Job: "job-1"}
	stored, ok, err := w.repo.DocumentApproval(ctx, scope)
	if err != nil || !ok || stored.OutcomeAuditID == "" || stored.OperationID == "" {
		t.Fatalf("approval %+v ok=%v %v", stored, ok, err)
	}
	before := replacementObjects(t, w.root)
	replacement, intent, outcome := replacementLabel(t), replacementLabel(t), replacementLabel(t)
	portabledocumentcommit.SetBeforeHold(func() error {
		return w.repo.ReplaceDocumentOperation(scope, replacement, intent, outcome)
	})
	t.Cleanup(func() { portabledocumentcommit.SetBeforeHold(nil) })
	if _, err := w.commit.Commit(ctx, w.admin, req); !errors.Is(err, portabledocumentapproval.ErrStale) {
		t.Fatalf("replacement: %v", err)
	}
	if replacementCount(t, w.pool, `SELECT count(*) FROM files`) != 0 || replacementCount(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 0 || replacementCount(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`) != 0 {
		t.Fatal("replacement wrote a file, provenance row, or file audit")
	}
	if replacementObjects(t, w.root) != before {
		t.Fatal("replacement left stored bytes")
	}
	if replacementCount(t, w.pool, `SELECT count(*) FROM audit_log WHERE id = $1`, outcome) != 0 {
		t.Fatal("replacement inherited or received a publication audit")
	}
	if replacementCount(t, w.pool, `SELECT count(*) FROM audit_log WHERE id = $1`, stored.OutcomeAuditID) != 1 {
		t.Fatal("the recovered operation's publication audit was removed")
	}
	held, ok, err := w.repo.DocumentApproval(ctx, scope)
	if err != nil || !ok || held.OperationID != replacement || held.Revision != stored.Revision || held.OutcomeAuditID != outcome {
		t.Fatalf("held replacement %+v ok=%v %v", held, ok, err)
	}
}

type replacementWorld struct {
	repo     *portableimport.Repository
	approval *portabledocumentapproval.Service
	commit   *portabledocumentcommit.Service
	source   *portablesource.Service
	admin    domain.Principal
	install  string
	pool     *sql.DB
	root     string
	matter   domain.ID
	folder   domain.ID
}

func newReplacementWorld(t *testing.T) *replacementWorld {
	t.Helper()
	ctx := context.Background()
	pool := replacementDB(t)
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	at := domain.UnixMicroUTC(now)
	sys := string(domain.SystemUserID)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.ExecContext(ctx, db.Rebind(q, "postgres"), args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	adminID := replacementLabel(t)
	exec(`INSERT INTO users (id, created_at, updated_at, created_by, name, email, roles, active, default_hourly_rate_cents, bar_number, bar_state)
VALUES (?,?,?,?,?,?,?,1,0,'','')`, adminID, at, at, sys, "Admin", adminID+"@example.invalid", `["admin","attorney"]`)
	// The administrator is signed in: a real browser session row, written
	// through the identity session store and live at the file service's
	// clock, as a request from the browser carries.
	sessionID := replacementLabel(t)
	cookie := make([]byte, 32)
	if _, err := rand.Read(cookie); err != nil {
		t.Fatal(err)
	}
	cookieSum := sha256.Sum256([]byte(hex.EncodeToString(cookie)))
	if err := identity.NewPG(pool).Sessions().Insert(ctx, domain.Session{
		Meta:   domain.Meta{ID: domain.ID(sessionID), CreatedAt: now, UpdatedAt: now, CreatedBy: domain.ID(adminID)},
		UserID: domain.ID(adminID), TokenHash: "s:" + hex.EncodeToString(cookieSum[:]),
		ExpiresAt: now.Add(8 * time.Hour), IdleExpiresAt: now.Add(8 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	admin := domain.Principal{UserID: domain.ID(adminID), Roles: []domain.Role{domain.RoleAdmin, domain.RoleAttorney}, Source: domain.SourceUI, SessionID: domain.ID(sessionID)}
	area := replacementLabel(t)
	exec(`INSERT INTO practice_areas (id, created_at, updated_at, created_by, name, matter_types, stages, active) VALUES (?,?,?,?,'Family','[]','[]',1)`, area, at, at, sys)
	matter := replacementLabel(t)
	exec(`INSERT INTO matters (id, created_at, updated_at, created_by, number, name, practice_area_id, status, stage, case_number, court, client_position,
opened_on, closed_on, close_reason, statute_of_limitations, billing_type, flat_fee_cents, matter_rate_cents, responsible_attorney_id)
VALUES (?,?,?,?,?,?,?,'open','','','','','','','','','hourly',0,0,?)`, matter, at, at, sys, "2026-0001", "Matter", area, adminID)
	reg, err := settings.New(settings.NewMemory(), replacementQuiet{})
	if err != nil {
		t.Fatal(err)
	}
	aud, err := audit.New(audit.NewPostgres(pool), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	directory := &replacementDir{matters: map[domain.ID]files.Matter{domain.ID(matter): {ID: domain.ID(matter), Number: "2026-0001", Status: "open"}}}
	svc, err := files.New(files.Config{
		Pool: pool, Audit: aud, Settings: reg, Directory: directory, Walls: directory, Mail: replacementQuiet{}, Key: key,
		StagingDir: filepath.Join(root, "staging"), Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.EnsureLocalDisk(ctx, admin, filepath.Join(root, "local")); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, `ALTER TABLE users ADD COLUMN IF NOT EXISTS must_change_password INTEGER NOT NULL DEFAULT 0`); err != nil {
		t.Fatal(err)
	}
	folder, err := svc.CreateFolder(ctx, admin, domain.ID(matter), "Imported", 0)
	if err != nil {
		t.Fatal(err)
	}
	repoKey := bytes.Repeat([]byte{7}, 32)
	repo, err := portableimport.OpenRepository(t.TempDir(), repoKey)
	if err != nil {
		t.Fatal(err)
	}
	users := replacementUsers{pool: pool}
	approval, err := portabledocumentapproval.New(repo, users, replacementDest{files: svc}, aud)
	if err != nil {
		t.Fatal(err)
	}
	gate, err := portablesource.NewInstallGate(users, repo.InstallationID())
	if err != nil {
		t.Fatal(err)
	}
	source, err := portablesource.New(repo, gate, aud)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := portabledocumentcommit.New(repo, approval, svc)
	if err != nil {
		t.Fatal(err)
	}
	raw := replacementArchive(t)
	w := &replacementWorld{
		repo: repo, approval: approval, commit: writer, source: source, admin: admin,
		install: repo.InstallationID(), pool: pool, root: root, matter: domain.ID(matter), folder: folder.ID,
	}
	if err := source.RegisterProfile(ctx, admin, portableimport.Profile{FirmID: w.install, ID: replProfile, Namespace: replNamespace, SourceSystem: replSystem, DatasetID: replDataset}); err != nil {
		t.Fatal(err)
	}
	if err := source.RegisterEvidence(ctx, admin, portableimport.Evidence{
		FirmID: w.install, Reference: replEvidence, Revision: replRevision, Namespace: replNamespace,
		SourceSystem: replSystem, DatasetID: replDataset, Payload: []byte(replSecret),
	}); err != nil {
		t.Fatal(err)
	}
	scope := portableimport.Scope{Owner: w.install, Job: "job-1"}
	if _, err := repo.Stage(ctx, scope, bytes.NewReader(raw), int64(len(raw))); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	payload := sha256.Sum256([]byte(replSecret))
	if err := source.RecordEvidenceReview(ctx, admin, portablesource.EvidenceReview{
		FirmID: w.install, ProfileID: replProfile, JobID: "job-1", ArchiveSHA256: hex.EncodeToString(sum[:]),
		Reference: replEvidence, Revision: replRevision, Namespace: replNamespace, SourceSystem: replSystem, DatasetID: replDataset,
		PayloadSHA256: hex.EncodeToString(payload[:]),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Confirm(ctx, admin, portablesource.Confirmation{FirmID: w.install, ProfileID: replProfile, JobID: "job-1", EvidenceReference: replEvidence, EvidenceRevision: replRevision}); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *replacementWorld) approve(t *testing.T) portabledocumentcommit.Request {
	t.Helper()
	ctx := context.Background()
	ask := portabledocumentapproval.Request{
		FirmID: w.install, JobID: "job-1", ProfileID: replProfile, EvidenceReference: replEvidence, EvidenceRevision: replRevision,
		MatterID: string(w.matter), FolderID: string(w.folder), DisplayName: replName,
	}
	revision, err := w.approval.Revision(ctx, w.admin, ask)
	if err != nil {
		t.Fatal(err)
	}
	ask.Revision = revision
	if _, err := w.approval.Approve(ctx, w.admin, ask); err != nil {
		t.Fatal(err)
	}
	return portabledocumentcommit.Request{FirmID: w.install, JobID: "job-1", Revision: revision}
}

type replacementQuiet struct{}

func (replacementQuiet) SettingChanged(context.Context, settings.Change) error { return nil }
func (replacementQuiet) MailAdmins(context.Context, string, string) error      { return nil }

type replacementDir struct {
	matters map[domain.ID]files.Matter
}

func (d *replacementDir) Matter(_ context.Context, id domain.ID) (files.Matter, error) {
	m, ok := d.matters[id]
	if !ok {
		return files.Matter{}, repository.ErrNotFound
	}
	return m, nil
}

func (d *replacementDir) OpenMatters(context.Context) ([]files.Matter, error) {
	out := make([]files.Matter, 0, len(d.matters))
	for _, m := range d.matters {
		out = append(out, m)
	}
	return out, nil
}

func (d *replacementDir) UserContact(context.Context, domain.ID) (domain.ID, error) {
	return "", nil
}

func (d *replacementDir) View(context.Context, domain.Principal, domain.ID) (domain.WallView, error) {
	return domain.WallView{}, nil
}

type replacementUsers struct {
	pool *sql.DB
}

func (d replacementUsers) Get(ctx context.Context, id domain.ID) (domain.User, error) {
	var row domain.User
	var got, createdBy string
	var created, updated int64
	var active int
	err := d.pool.QueryRowContext(ctx, `SELECT id, created_at, updated_at, created_by, name, email, roles, active, default_hourly_rate_cents FROM users WHERE id = $1`, string(id)).
		Scan(&got, &created, &updated, &createdBy, &row.Name, &row.Email, &row.Roles, &active, &row.DefaultHourlyRateCents)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.User{}, repository.ErrNotFound
	}
	if err != nil {
		return domain.User{}, err
	}
	row.ID = domain.ID(got)
	row.CreatedBy = domain.ID(createdBy)
	row.Active = active == 1
	return row, nil
}

type replacementDest struct {
	files *files.Service
}

func (g replacementDest) AuthorizeDestination(ctx context.Context, principal domain.Principal, matterID, folderID domain.ID) error {
	return g.files.AuthorizePortableDestination(ctx, principal, matterID, folderID)
}

func replacementLabel(t *testing.T) string {
	t.Helper()
	id, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	return string(id)
}

func replacementCount(t *testing.T, pool *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func replacementObjects(t *testing.T, root string) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(filepath.Join(root, "local"), func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			n++
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func replacementDB(t *testing.T) *sql.DB {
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
	sum := sha256.Sum256([]byte("portableimport/" + t.Name()))
	name := "p" + hex.EncodeToString(sum[:8])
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
	fileMigrations, err := files.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ValidateMigrationVersions(fileMigrations); err != nil {
		t.Fatal(err)
	}
	ms = append(ms, fileMigrations...)
	for _, mig := range []string{"1252_file_publication_grants.sql", "1302_library_files.sql", "1550_event_module.sql", "1801_matter_intake.sql"} {
		body, err := os.ReadFile(filepath.Join("..", "core", "migrations", mig))
		if err != nil {
			t.Fatal(err)
		}
		rel, err := db.LoadFS(fstest.MapFS{mig: {Data: body}})
		if err != nil {
			t.Fatal(err)
		}
		ms = append(ms, rel...)
	}
	if err := db.Apply(ctx, plain, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms}); err != nil {
		t.Fatal(err)
	}
	_ = plain.Close()
	pool, err := db.OpenPostgres(u.String(), "core")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	if err := audit.InstallPrivileges(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := db.ApplyReference(ctx, pool, "postgres"); err != nil {
		t.Fatal(err)
	}
	return pool
}

func replacementArchive(t *testing.T) []byte {
	t.Helper()
	folder := `{"entity":"folders","id":"folder-1"}`
	sum := sha256.Sum256([]byte(replBody))
	version := fmt.Sprintf(`{"id":%q,"file":{"entity":"files","id":%q},"number":1,"media_type":"application/pdf","size_bytes":%d,"sha256":%q,"saved_at":%q,"quarantined":false}`, replVersion, replFile, len(replBody), hex.EncodeToString(sum[:]), replSavedAt)
	streams := map[string]string{
		"matters":       `{"id":"matter-1"}`,
		"folders":       `{"id":"folder-1"}`,
		"files":         `{"id":"` + replFile + `","current_version":{"entity":"file_versions","id":"` + replVersion + `"},"matter":{"entity":"matters","id":"matter-1"},"contact":null,"folder":` + folder + `}`,
		"file_versions": version,
	}
	names := make([]string, 0, len(streams))
	for name := range streams {
		names = append(names, name)
	}
	slices.Sort(names)
	entities := make([]string, 0, len(names))
	for _, name := range names {
		entities = append(entities, fmt.Sprintf(`{"name":%q,"count":1,"schema":"schemas/%s.schema.json"}`, name, name))
	}
	manifest := fmt.Sprintf(`{"format":"togavsu-portable-data","format_version":1,"export_id":"synthetic","application_version":"dev","created_at":%q,"completeness":"complete","source_system":%q,"source_dataset_id":%q,"entities":[%s]}`, replSavedAt, replSystem, replDataset, strings.Join(entities, ","))
	members := map[string]string{
		"manifest.json": manifest, "README.txt": "Synthetic archive",
		"documents/" + replFile + "/" + replVersion + "/original": replBody,
	}
	for name, body := range streams {
		members["data/"+name+".jsonl"] = body + "\n"
		members["schemas/"+name+".schema.json"] = replSchema
	}
	order := make([]string, 0, len(members))
	for name := range members {
		order = append(order, name)
	}
	slices.Sort(order)
	var buffer bytes.Buffer
	var checksums strings.Builder
	archive := zip.NewWriter(&buffer)
	for _, name := range order {
		body := members[name]
		writer, err := archive.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(writer, body); err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256([]byte(body))
		fmt.Fprintf(&checksums, "%x  %s\n", digest, name)
	}
	writer, err := archive.Create("checksums.sha256")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(writer, checksums.String()); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}
