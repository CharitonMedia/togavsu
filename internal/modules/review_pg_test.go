package modules_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// Regression tests for the Codex checkpoint of PR #38 (reviewed head 1417e16).

// AC-012: an event stamped before a later event but committed after the pump has
// passed the later one is still delivered (finding 2: the cursor skipped it).
func TestPGPumpDeliversLateCommittedEvent(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	// A pump whose clock runs an hour ahead: without the open-transaction guard its
	// lookback margin alone would put the horizon past the late event.
	// Drain the setup's own events first (practice writes core.events too), on the
	// wall clock so the horizon stays before the events below.
	if _, err := e.svc.Pump(e.ctx); err != nil {
		t.Fatal(err)
	}
	ahead := e.service(t, func() time.Time { return time.Now().Add(time.Hour) })
	insert := `INSERT INTO core.events (id, created_at, updated_at, created_by, actor_kind, actor_id, action, record_type, record_id, matter_id, summary, client_visible)
VALUES ($1,$2,$2,$3,'staff',$3,'matter.created','matter',$4,$4,'synthetic',0)`

	tx, err := e.app.Pool.BeginTx(e.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	lateID, _ := domain.NewID()
	lateAt := time.Now().UnixMicro()
	if _, err := tx.ExecContext(e.ctx, insert, string(lateID), lateAt, string(e.staff.UserID), string(e.open.ID)); err != nil {
		t.Fatal(err)
	}
	firstCommittedID, _ := domain.NewID()
	if _, err := e.app.Pool.ExecContext(e.ctx, insert, string(firstCommittedID), lateAt+1000, string(e.staff.UserID), string(e.open.ID)); err != nil {
		t.Fatal(err)
	}
	if n, err := ahead.Pump(e.ctx); err != nil || n != 1 {
		t.Fatalf("pump with an open writer: %d %v", n, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if n, err := ahead.Pump(e.ctx); err != nil || n != 1 {
		t.Fatalf("pump after the late commit: %d %v", n, err)
	}
	if e.count(`SELECT COUNT(*) FROM core.module_deliveries WHERE module_id = 'matter-clock' AND event_id = $1`, string(lateID)) != 1 {
		t.Fatal("the late-committed event was never queued")
	}
	if n, err := ahead.Pump(e.ctx); err != nil || n != 0 {
		t.Fatalf("rescan queued a duplicate: %d %v", n, err)
	}
	if e.count(`SELECT COUNT(*) FROM core.module_deliveries WHERE module_id = 'matter-clock' AND event_id IN ($1, $2)`, string(lateID), string(firstCommittedID)) != 2 {
		t.Fatal("each event should be queued exactly once")
	}
}

// AC-033 / PRD 9.3: an update that stops requesting a scope removes its approval, and
// the reissued token no longer carries it (finding 3).
func TestPGUpdateDropsUnrequestedScopes(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	if !strings.Contains(strings.Join(e.tokenScopes(t), ","), "time:read") {
		t.Fatal("setup: the installed token lacks time:read")
	}
	narrower := e.build(func(f map[string][]byte) {
		withVersion(f, "1.1.0")
		f[modules.ManifestFile] = []byte(strings.Replace(string(f[modules.ManifestFile]),
			"  - scope: time:read\n    reason: Add up the hours worked on each matter this month.\n", "", 1))
	})
	r := e.do("POST", "/api/v1/modules/matter-clock/update", narrower, e.as("admin")...)
	if r.code != http.StatusAccepted || r.json["outcome"] != "updated" {
		t.Fatalf("narrower update: %d %s", r.code, r.body)
	}
	if strings.Contains(strings.Join(e.tokenScopes(t), ","), "time:read") {
		t.Fatalf("the reissued token keeps a scope the manifest dropped: %v", e.tokenScopes(t))
	}
	if !strings.Contains(strings.Join(e.tokenScopes(t), ","), "events:read") {
		t.Fatalf("the reissued token lost a scope the manifest kept: %v", e.tokenScopes(t))
	}
	if e.count(`SELECT COUNT(*) FROM core.module_permissions WHERE module_id = 'matter-clock' AND scope = 'time:read'`) != 0 {
		t.Fatal("the dropped scope's approval survived the update")
	}
	if e.count(`SELECT COUNT(*) FROM core.audit_log WHERE entity = 'module:matter-clock' AND field = 'permission:time:read' AND new_value = 'removed'`) != 1 {
		t.Fatal("the removal isn't audited")
	}
	in, err := e.svc.Installed(e.ctx, "matter-clock")
	if err != nil || in.Approved["time:read"] {
		t.Fatalf("installed approvals still list time:read: %v", err)
	}
}

// AC-038 / PRD 9.9: Delete data with a named backup accepts only an archive this
// installation wrote after the module's data last changed (finding 1).
func TestPGUninstallRejectsStaleBackup(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	del := func(backup string) resp {
		body := map[string]any{"data": "delete", "confirmation": "matter-clock"}
		if backup != "" {
			body["backup_id"] = backup
		}
		return e.do("POST", "/api/v1/modules/matter-clock/uninstall", body, e.as("admin")...)
	}
	// First life: Delete data with a backup Togavsu takes itself. The login is locked
	// while the backup runs, so nothing can write between backup and drop.
	role := e.rt.Last("matter-clock").Secrets["togavsu_db_role"]
	canLogin := func() bool {
		return e.count(`SELECT COUNT(*) FROM pg_roles WHERE rolname = $1 AND rolcanlogin`, role) == 1
	}
	locked := false
	e.backups.During = func() { locked = !canLogin() }
	if r := del(""); r.code != http.StatusOK {
		t.Fatalf("first delete: %d %s", r.code, r.body)
	}
	e.backups.During = nil
	if !locked {
		t.Fatal("the module could still log in while its pre-delete backup ran")
	}
	b1 := e.backups.Made()[0].ID

	// Second life: reinstall, write new data, then name the first life's backup.
	e.installSample()
	if r := del(b1); r.code != http.StatusConflict {
		t.Fatalf("a backup from before the reinstall was accepted: %d %s", r.code, r.body)
	}
	if !e.schemaExists("matter-clock") {
		t.Fatal("the rejected delete dropped the schema")
	}
	// A backup taken while the module still runs can miss its later writes.
	running, _ := e.backups.Create(e.ctx, "while running")
	if r := del(running.ID); r.code != http.StatusConflict {
		t.Fatalf("a backup of a running module was accepted: %d %s", r.code, r.body)
	}

	// Disabled: the login is locked; only a later, local, complete archive counts.
	if r := e.do("POST", "/api/v1/modules/matter-clock/disable", nil, e.as("admin")...); r.code != http.StatusOK {
		t.Fatalf("disable: %d %s", r.code, r.body)
	}
	if canLogin() {
		t.Fatal("a disabled module can still log in")
	}
	if r := del(running.ID); r.code != http.StatusConflict {
		t.Fatalf("a backup from before the disable was accepted: %d %s", r.code, r.body)
	}
	time.Sleep(2 * time.Millisecond)
	for name, bk := range map[string]modules.Backup{
		"uploaded":   {Source: "upload"},
		"foreign":    {Source: "destination:offsite"},
		"deleting":   {Deleting: true},
		"incomplete": {SHA256: "-"},
	} {
		id, _ := domain.NewID()
		bk.ID, bk.CreatedAt, bk.Bytes = string(id), time.Now().UTC(), 1
		if bk.SHA256 == "-" {
			bk.SHA256 = ""
		} else {
			bk.SHA256 = "synthetic-sha"
		}
		e.backups.Add(bk)
		if r := del(bk.ID); r.code != http.StatusConflict {
			t.Fatalf("%s backup accepted: %d %s", name, r.code, r.body)
		}
	}

	// An update's migration changes the locked schema; an earlier backup no longer holds it.
	before, _ := e.backups.Create(e.ctx, "after disable")
	time.Sleep(2 * time.Millisecond)
	migrated := e.build(func(f map[string][]byte) {
		withVersion(f, "1.1.0")
		f["migrations/0002_target_reviews.sql"] = []byte("ALTER TABLE matter_targets ADD COLUMN reviewed_on TEXT NOT NULL DEFAULT '';")
	})
	if r := e.do("POST", "/api/v1/modules/matter-clock/update", migrated, e.as("admin")...); r.code != http.StatusAccepted || r.json["outcome"] != "updated" {
		t.Fatalf("update while disabled: %d %s", r.code, r.body)
	}
	if r := del(before.ID); r.code != http.StatusConflict {
		t.Fatalf("a backup from before the last migration was accepted: %d %s", r.code, r.body)
	}
	if !e.schemaExists("matter-clock") {
		t.Fatal("a rejected delete dropped the schema")
	}
	time.Sleep(2 * time.Millisecond)
	good, _ := e.backups.Create(e.ctx, "after the last change")
	if r := del(good.ID); r.code != http.StatusOK {
		t.Fatalf("a current backup was refused: %d %s", r.code, r.body)
	}
	if e.schemaExists("matter-clock") {
		t.Fatal("Delete data kept the schema")
	}
	if e.count(`SELECT COUNT(*) FROM core.audit_log WHERE entity = 'module:matter-clock' AND reason LIKE '%backup ' || $1 || '%'`, good.ID) != 1 {
		t.Fatal("the audit log doesn't name the backup used")
	}
}

// Delete data with a named backup also needs the module's files: a module that keeps a
// data folder needs an archive with a copy of that folder, a container that is
// confirmed stopped, and nothing is deleted while the container still runs.
func TestPGUninstallNeedsTheModuleFiles(t *testing.T) {
	e := newEnv(t)
	raw := e.build(func(f map[string][]byte) {
		f[modules.ManifestFile] = []byte(strings.Replace(string(f[modules.ManifestFile]), "  port: 8080\n", "  port: 8080\n  data_dir: /var/lib/clock\n", 1))
	})
	if r := e.do("POST", "/api/v1/modules", raw, e.as("admin")...); r.code != http.StatusAccepted {
		t.Fatalf("install: %d %s", r.code, r.body)
	}
	e.approveAll("matter-clock")
	del := func(backup string) resp {
		body := map[string]any{"data": "delete", "confirmation": "matter-clock"}
		if backup != "" {
			body["backup_id"] = backup
		}
		return e.do("POST", "/api/v1/modules/matter-clock/uninstall", body, e.as("admin")...)
	}

	// A disable whose stop failed leaves the module able to write its files, and
	// says so instead of reporting a clean disable.
	e.rt.StopFail = errors.New("synthetic: the container didn't stop")
	if r := e.do("POST", "/api/v1/modules/matter-clock/disable", nil, e.as("admin")...); r.code != http.StatusConflict || !strings.Contains(r.body, "confirmed stopped") {
		t.Fatalf("disable with a failed stop: %d %s", r.code, r.body)
	}
	time.Sleep(2 * time.Millisecond)
	e.backups.ModuleData = []string{"matter-clock"}
	after, _ := e.backups.Create(e.ctx, "after a disable that didn't stop the container")
	if r := del(after.ID); r.code != http.StatusConflict {
		t.Fatalf("a backup taken while the container may still run was accepted: %d %s", r.code, r.body)
	}
	// Togavsu's own backup needs the container stopped first.
	if r := del(""); r.code == http.StatusOK {
		t.Fatalf("delete went ahead with the container still running: %s", r.body)
	}
	if !e.schemaExists("matter-clock") || len(e.rt.DataRemoved()) != 0 {
		t.Fatal("a refused delete removed the module data")
	}

	// Stopped now: a later disable records the quiet point.
	e.rt.StopFail = nil
	if r := e.do("POST", "/api/v1/modules/matter-clock/enable", nil, e.as("admin")...); r.code != http.StatusOK {
		t.Fatalf("enable: %d %s", r.code, r.body)
	}
	if r := e.do("POST", "/api/v1/modules/matter-clock/disable", nil, e.as("admin")...); r.code != http.StatusOK {
		t.Fatalf("disable: %d %s", r.code, r.body)
	}
	time.Sleep(2 * time.Millisecond)
	e.backups.ModuleData = nil
	noFiles, _ := e.backups.Create(e.ctx, "without the module's files")
	if r := del(noFiles.ID); r.code != http.StatusConflict || !strings.Contains(r.body, "no copy of the module's files") {
		t.Fatalf("a backup without the module's files was accepted: %d %s", r.code, r.body)
	}
	e.backups.ModuleData = []string{"matter-clock"}
	withFiles, _ := e.backups.Create(e.ctx, "with the module's files")

	// The named backup is good, but the container won't confirm it stopped.
	e.rt.StopFail = errors.New("synthetic: the container didn't stop")
	if r := del(withFiles.ID); r.code != http.StatusConflict || !strings.Contains(r.body, "confirmed stopped") {
		t.Fatalf("delete went ahead without a confirmed stop: %d %s", r.code, r.body)
	}
	if !e.schemaExists("matter-clock") || len(e.rt.DataRemoved()) != 0 {
		t.Fatal("a refused delete removed the module data")
	}
	e.rt.StopFail = nil
	// The record lists the module, but the supervisor can't read the archive's copy
	// back (gone, or unreadable): refused while the schema and the container are
	// still there, for a named backup and for a new one.
	e.rt.CheckDataFail = fmt.Errorf("synthetic: %w", modules.ErrBackupLacksModuleData)
	stops := len(e.rt.Stopped())
	if r := del(withFiles.ID); r.code != http.StatusConflict || !strings.Contains(r.body, "can't be read back") {
		t.Fatalf("a backup whose copy can't be read was accepted: %d %s", r.code, r.body)
	}
	if len(e.rt.Stopped()) != stops {
		t.Fatal("the container was stopped before the backup's copy was checked")
	}
	if r := del(""); r.code != http.StatusConflict || !strings.Contains(r.body, "can't be read back") {
		t.Fatalf("a new backup whose copy can't be read was accepted: %d %s", r.code, r.body)
	}
	if !e.schemaExists("matter-clock") || len(e.rt.DataRemoved()) != 0 ||
		e.count(`SELECT COUNT(*) FROM core.modules WHERE id = 'matter-clock' AND delete_backup_id = ''`) != 1 {
		t.Fatal("a backup whose copy can't be read let the delete go ahead")
	}
	checked := e.rt.DataChecked()
	if len(checked) < 2 || checked[0] != "matter-clock@"+withFiles.ID {
		t.Fatalf("checks %v", checked)
	}
	e.rt.CheckDataFail = nil
	// The supervisor finds a volume the backup has no copy of (the update that
	// dropped data_dir left it): nothing is deleted, and the backup isn't kept for
	// a retry.
	e.rt.RemoveDataFail = fmt.Errorf("synthetic: %w", modules.ErrBackupLacksModuleData)
	if r := del(withFiles.ID); r.code != http.StatusConflict || !strings.Contains(r.body, "no copy of the module's files") {
		t.Fatalf("delete went ahead against a backup without the volume: %d %s", r.code, r.body)
	}
	if !e.schemaExists("matter-clock") || e.count(`SELECT COUNT(*) FROM core.modules WHERE id = 'matter-clock' AND delete_backup_id = ''`) != 1 {
		t.Fatal("a refused volume delete dropped the schema or kept the backup for a retry")
	}
	if pins := pinsOn(e, withFiles.ID); len(pins) != 0 {
		t.Fatalf("a backup the uninstall no longer relies on is still pinned: %v", pins)
	}
	// The volume can't be removed (a helper still mounts it, say): nothing is
	// deleted, and the same backup still works on the next try.
	e.rt.RemoveDataFail = errors.New("synthetic: volume in use")
	if r := del(withFiles.ID); r.code != http.StatusConflict {
		t.Fatalf("delete went ahead without removing the volume: %d %s", r.code, r.body)
	}
	if !e.schemaExists("matter-clock") {
		t.Fatal("a failed volume removal dropped the schema first")
	}
	// The delete relies on the backup now, so retention and backup delete leave it.
	if pins := pinsOn(e, withFiles.ID); len(pins) != 1 || pins[0] != modules.UninstallPin("matter-clock") {
		t.Fatalf("the backup an unfinished delete relies on isn't pinned: %v", pins)
	}
	// Starting again keeps the pin: the uninstall still relies on it.
	if err := e.svc.ReleaseStalePins(e.ctx); err != nil {
		t.Fatal(err)
	}
	if pins := pinsOn(e, withFiles.ID); len(pins) != 1 {
		t.Fatalf("a start dropped a pin an unfinished uninstall relies on: %v", pins)
	}
	e.rt.RemoveDataFail = nil
	// The retry reads the backup back first: one that can't be read stops it before
	// anything more is deleted, and the backup stays pinned for the next try.
	e.backups.CheckFail = errors.New("synthetic: checksum mismatch")
	removed := len(e.rt.DataRemoved())
	if r := del(""); r.code != http.StatusConflict || !strings.Contains(r.body, "nothing more was deleted") {
		t.Fatalf("the retry went ahead against a backup that can't be read back: %d %s", r.code, r.body)
	}
	if !e.schemaExists("matter-clock") || len(e.rt.DataRemoved()) != removed || len(pinsOn(e, withFiles.ID)) != 1 ||
		e.count(`SELECT COUNT(*) FROM core.modules WHERE id = 'matter-clock' AND delete_backup_id = $1`, withFiles.ID) != 1 {
		t.Fatal("a retry against an unreadable backup deleted something or let go of the backup")
	}
	e.backups.CheckFail = nil
	// A delete under way can't turn into a keep: some data may be gone already.
	keep := e.do("POST", "/api/v1/modules/matter-clock/uninstall", map[string]any{"data": "keep", "confirmation": "matter-clock"}, e.as("admin")...)
	if keep.code != http.StatusConflict {
		t.Fatalf("keep during a delete under way: %d %s", keep.code, keep.body)
	}
	// The retry finishes against the backup checked before anything was deleted,
	// without a new one (which couldn't hold files already gone).
	made := len(e.backups.Made())
	if r := del(""); r.code != http.StatusOK {
		t.Fatalf("the retry didn't finish against the checked backup: %d %s", r.code, r.body)
	}
	if len(e.backups.Made()) != made {
		t.Fatal("the retry took a new backup")
	}
	if pins := pinsOn(e, withFiles.ID); len(pins) != 0 {
		t.Fatalf("the finished uninstall left its pin: %v", pins)
	}
	if got := e.backups.Checked(); len(got) == 0 || got[len(got)-1] != withFiles.ID {
		t.Fatalf("the retry didn't read the backup back: %v", got)
	}
	if e.schemaExists("matter-clock") || len(e.rt.DataRemoved()) != 1 {
		t.Fatal("Delete data kept the module's data")
	}
	if n := e.count(`SELECT COUNT(*) FROM core.audit_log WHERE entity = 'module:matter-clock' AND field = 'status' AND reason = $1`, "uninstalled; data deleted after backup "+withFiles.ID); n != 1 {
		t.Fatalf("audit names the backup %d times", n)
	}
}

// pinsOn is the pin list on one of the fake supervisor's backups.
func pinsOn(e *env, id string) []string {
	for _, b := range e.backups.Made() {
		if b.ID == id {
			return b.Pins
		}
	}
	e.t.Fatalf("no backup %s", id)
	return nil
}

// A first delete against a backup that can't be read back stops before anything
// is deleted and leaves the backup unpinned. A pin no unfinished uninstall relies on
// goes when the core starts.
func TestPGUninstallReadsTheBackupBackFirst(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	e.backups.CheckFail = errors.New("synthetic: wrong passphrase")
	r := e.do("POST", "/api/v1/modules/matter-clock/uninstall", map[string]any{"data": "delete", "confirmation": "matter-clock"}, e.as("admin")...)
	if r.code != http.StatusConflict || !strings.Contains(r.body, "can't be read back") {
		t.Fatalf("delete against an unreadable backup: %d %s", r.code, r.body)
	}
	if !e.schemaExists("matter-clock") || e.count(`SELECT COUNT(*) FROM core.modules WHERE id = 'matter-clock' AND delete_backup_id = '' AND status <> 'uninstalling'`) != 1 {
		t.Fatal("a delete against an unreadable backup changed the module")
	}
	made := e.backups.Made()
	if len(made) != 1 || len(made[0].Pins) != 0 {
		t.Fatalf("backups after a refused delete: %+v", made)
	}
	e.backups.CheckFail = nil

	// A pin left behind (the core stopped before its unpin, or a restore brought back
	// a record from before the uninstall) goes on the next start.
	if err := e.backups.Pin(e.ctx, made[0].ID, modules.UninstallPin("matter-clock")); err != nil {
		t.Fatal(err)
	}
	if err := e.backups.Pin(e.ctx, made[0].ID, "something-else"); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.ReleaseStalePins(e.ctx); err != nil {
		t.Fatal(err)
	}
	if pins := pinsOn(e, made[0].ID); len(pins) != 1 || pins[0] != "something-else" {
		t.Fatalf("pins after start: %v", pins)
	}
}
