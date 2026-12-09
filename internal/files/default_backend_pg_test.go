package files

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// TestPGNewFilesGoToTheDefaultBackendSetting: files.default_backend picks the kind of
// storage new files go to, and marking a storage default saves its kind there.
func TestPGNewFilesGoToTheDefaultBackendSetting(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	_, s3 := e.s3()
	landed := func(name string) domain.ID {
		t.Helper()
		f := e.create(e.staff, NewFile{Name: name, MatterID: e.open}, "body")
		v, err := e.svc.st.getVersion(ctx, *f.CurrentVersionID)
		if err != nil {
			t.Fatal(err)
		}
		return v.StorageBackendID
	}
	if got := landed("a.txt"); got != e.local.ID {
		t.Fatalf("default local disk: landed on %s", got)
	}
	if _, err := e.reg.Set(ctx, "files.default_backend", "s3", e.admin); err != nil {
		t.Fatal(err)
	}
	if got := landed("b.txt"); got != s3.ID {
		t.Fatalf("setting s3: landed on %s", got)
	}
	// No Dropbox storage yet: the storage marked default takes new files.
	if _, err := e.reg.Set(ctx, "files.default_backend", "dropbox", e.admin); err != nil {
		t.Fatal(err)
	}
	if got := landed("c.txt"); got != e.local.ID {
		t.Fatalf("no dropbox: landed on %s", got)
	}
	// Marking S3 default saves s3 in the setting.
	e.makeDefault(s3)
	if v, err := e.reg.Get(ctx, "files.default_backend"); err != nil || v != "s3" {
		t.Fatalf("setting after marking s3 default = %q %v", v, err)
	}
	if got := landed("d.txt"); got != s3.ID {
		t.Fatalf("s3 marked default: landed on %s", got)
	}
	// Saving local disk again sends new files to local disk, though S3 stays marked
	// default. Saving the default value removes the setting's row, so a missing row
	// has to mean local disk.
	if _, err := e.reg.Set(ctx, "files.default_backend", "local_disk", e.admin); err != nil {
		t.Fatal(err)
	}
	if got := landed("e.txt"); got != e.local.ID {
		t.Fatalf("local disk saved, s3 marked default: landed on %s", got)
	}
}

// TestPGMigration2100SavesTheMarkedKind: an older install that marked S3 default and
// never saved files.default_backend gets s3 saved, so new files stay on S3 after the
// upgrade. A value already saved is left alone.
func TestPGMigration2100SavesTheMarkedKind(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	_, s3 := e.s3()
	e.makeDefault(s3)
	b, err := os.ReadFile("../core/migrations/2100_default_backend_from_marked.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, _, _ := strings.Cut(string(b), "-- +goose Down")
	if !strings.Contains(up, "'"+string(domain.SystemUserID)+"'") {
		t.Fatal("migration 2100 doesn't name the system user that writes the install rows")
	}
	saved := func() string {
		t.Helper()
		var v string
		err := e.pool.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'files.default_backend'`).Scan(&v)
		if errors.Is(err, sql.ErrNoRows) {
			return ""
		}
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	exec := func(q string) {
		t.Helper()
		if _, err := e.pool.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`DELETE FROM settings WHERE key = 'files.default_backend'`)
	exec(up)
	if got := saved(); got != "s3" {
		t.Fatalf("after migration 2100 with s3 marked default: setting = %q", got)
	}
	var audited int
	if err := e.pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE entity = 'setting' AND entity_id = 'files.default_backend' AND new_value = 's3' AND source = 'system'`).Scan(&audited); err != nil || audited != 1 {
		t.Fatalf("audit rows for migration 2100 = %d %v", audited, err)
	}
	exec(`UPDATE settings SET value = 'dropbox' WHERE key = 'files.default_backend'`)
	exec(up)
	if got := saved(); got != "dropbox" {
		t.Fatalf("migration 2100 changed a saved value: %q", got)
	}
	// The row the reference seed wrote at install counts as never saved.
	exec(`DELETE FROM settings WHERE key = 'files.default_backend'`)
	exec(`INSERT INTO settings (id, created_at, updated_at, created_by, key, value) VALUES ('ref', 5, 5, '` + string(domain.SystemUserID) + `', 'files.default_backend', 'local_disk')`)
	exec(up)
	if got := saved(); got != "s3" {
		t.Fatalf("after migration 2100 over the install row: setting = %q", got)
	}
	// A row an admin saved since keeps its value.
	exec(`UPDATE settings SET value = 'local_disk', updated_at = 9 WHERE key = 'files.default_backend'`)
	exec(up)
	if got := saved(); got != "local_disk" {
		t.Fatalf("migration 2100 changed a row an admin saved: %q", got)
	}
	exec(`DELETE FROM settings WHERE key = 'files.default_backend'`)
	exec(`UPDATE storage_backends SET is_default = CASE WHEN id = '` + string(e.local.ID) + `' THEN 1 ELSE 0 END`)
	exec(up)
	if got := saved(); got != "" {
		t.Fatalf("migration 2100 with local disk marked default saved %q", got)
	}
}

// TestPGNewFilesSkipDropFolders: with network_path as the kind, new files go to a
// network path that isn't a drop folder, or to the marked storage when every
// network path is one.
func TestPGNewFilesSkipDropFolders(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	yes := true
	share := func(name string, drop bool) BackendView {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"path": filepath.Join(e.root, name)})
		msg := json.RawMessage(raw)
		w := BackendWrite{Kind: "network_path", Name: name, Settings: &msg}
		if drop {
			w.DropFolder = &yes
		}
		b, err := e.svc.CreateBackend(ctx, e.admin, w)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	landed := func(name string) domain.ID {
		t.Helper()
		f := e.create(e.staff, NewFile{Name: name, MatterID: e.open}, "body")
		v, err := e.svc.st.getVersion(ctx, *f.CurrentVersionID)
		if err != nil {
			t.Fatal(err)
		}
		return v.StorageBackendID
	}
	drop := share("drop-nas", true)
	if _, err := e.reg.Set(ctx, "files.default_backend", "network_path", e.admin); err != nil {
		t.Fatal(err)
	}
	if got := landed("a.txt"); got != e.local.ID {
		t.Fatalf("only a drop folder of that kind: landed on %s, drop folder is %s", got, drop.ID)
	}
	nas := share("plain-nas", false)
	if got := landed("b.txt"); got != nas.ID {
		t.Fatalf("a plain network path: landed on %s, drop folder is %s", got, drop.ID)
	}
}

// refusingSettings reads like the registry but refuses every save.
type refusingSettings struct{ *settings.Registry }

func (refusingSettings) Set(context.Context, string, string, domain.Principal) (settings.Change, error) {
	return settings.Change{}, errors.New("settings store is read-only")
}

// TestPGMarkDefaultSucceedsWhenTheSettingSaveFails: the storage change has committed
// by the time files.default_backend is saved, so a failed save doesn't fail the call.
func TestPGMarkDefaultSucceedsWhenTheSettingSaveFails(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	cfg := e.cfg
	cfg.Settings = refusingSettings{e.reg}
	svc, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, s3 := e.s3()
	yes := true
	b, err := svc.UpdateBackend(ctx, e.admin, s3.ID, BackendWrite{Default: &yes})
	if err != nil || !b.Default {
		t.Fatalf("mark default = %+v %v", b, err)
	}
	raw, _ := json.Marshal(map[string]string{"path": filepath.Join(e.root, "nas")})
	msg := json.RawMessage(raw)
	if b, err = svc.CreateBackend(ctx, e.admin, BackendWrite{Kind: "network_path", Name: "NAS", Default: &yes, Settings: &msg}); err != nil || !b.Default {
		t.Fatalf("create default = %+v %v", b, err)
	}
	if v, err := e.reg.Get(ctx, "files.default_backend"); err != nil || v != "local_disk" {
		t.Fatalf("setting = %q %v", v, err)
	}
}
