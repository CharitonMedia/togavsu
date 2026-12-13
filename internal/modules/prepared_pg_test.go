package modules_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	matterclock "github.com/CharitonMedia/togavsu/examples/matter-clock"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// prepareOn runs stmts in one transaction on a session of d and prepares it as gid.
func prepareOn(t *testing.T, ctx context.Context, d *sql.DB, gid string, stmts ...string) {
	t.Helper()
	conn, err := d.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, st := range append(append([]string{`BEGIN`}, stmts...), `PREPARE TRANSACTION '`+gid+`'`) {
		if _, err := conn.ExecContext(ctx, st); err != nil {
			t.Fatalf("%s: %v", st, err)
		}
	}
}

// waitLog records what WaitCarryOver logs.
type waitLog struct {
	mu    sync.Mutex
	lines []string
}

func (w *waitLog) logf(format string, args ...any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lines = append(w.lines, format)
}

func (w *waitLog) waiting() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, l := range w.lines {
		if strings.Contains(l, "waiting for a bring-back") {
			n++
		}
	}
	return n
}

// A starting core waits while a bring-back's prepared transaction or writing session is
// in the database, logs that once, and goes on once neither is there.
func TestPGWaitCarryOver(t *testing.T) {
	e := newIso(t)
	wait := func(lg *waitLog) chan error {
		done := make(chan error, 1)
		go func() { done <- modules.WaitCarryOver(e.ctx, e.app, lg.logf, nil) }()
		return done
	}
	if err := modules.WaitCarryOver(e.ctx, e.app, (&waitLog{}).logf, nil); err != nil {
		t.Fatalf("no bring-back: %v", err)
	}

	// An unrelated prepared transaction with a matching prefix does not
	// hold startup when Supervisor has no corresponding work.
	prepareOn(t, e.ctx, e.app, "togavsu-carry-stray", `SELECT 1`)
	if err := modules.WaitCarryOver(e.ctx, e.app, (&waitLog{}).logf, func(context.Context) (bool, error) {
		return false, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.app.ExecContext(e.ctx, `ROLLBACK PREPARED 'togavsu-carry-stray'`); err != nil {
		t.Fatal(err)
	}

	// A prepared transaction of a step of a bring-back.
	prepareOn(t, e.ctx, e.app, "togavsu-carry-test-w1-1", `SELECT 1`)
	lg := &waitLog{}
	done := wait(lg)
	select {
	case err := <-done:
		t.Fatalf("returned while the bring-back's transaction is prepared: %v", err)
	case <-time.After(2500 * time.Millisecond):
	}
	if n := lg.waiting(); n != 1 {
		t.Fatalf("logged the wait %d times", n)
	}
	if _, err := e.app.ExecContext(e.ctx, `COMMIT PREPARED 'togavsu-carry-test-w1-1'`); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// A session the bring-back writes in, signed in as another role.
	u, err := url.Parse(e.appDSN)
	if err != nil {
		t.Fatal(err)
	}
	role, _ := e.provision("carry-writer")
	q := u.Query()
	q.Set("application_name", "togavsu-carry-test")
	u.RawQuery = q.Encode()
	u.User = url.UserPassword(role, e.pw["carry-writer"])
	writer, err := db.OpenPostgres(u.String(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	conn, err := writer.Conn(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(e.ctx, `SELECT 1`); err != nil {
		t.Fatal(err)
	}
	lg = &waitLog{}
	done = wait(lg)
	select {
	case err := <-done:
		t.Fatalf("returned while the bring-back's session is open: %v", err)
	case <-time.After(2500 * time.Millisecond):
	}
	_ = conn.Close()
	writer.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := lg.waiting(); n != 1 {
		t.Fatalf("logged the wait %d times", n)
	}
}

// A transaction a module prepares on its own is rolled back, and every admin gets one
// notice naming the module. Togavsu's own names are left to their owners, except a
// merge's module part whose merge ended without a decision, which the background pass
// rolls back too.
func TestPGStrayModulePreparedRolledBack(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	dep := e.rt.Last("matter-clock")
	mdb := e.moduleDB(dep.Secrets["togavsu_db_role"], dep.Secrets["togavsu_db_password"])
	prepareOn(t, e.ctx, mdb, "mod-own-1", `SELECT 1`)
	prepareOn(t, e.ctx, mdb, "togavsu-carry-job-w1-1", `SELECT 1`)
	mig := modules.GID("mig", "eeee", "module", "77", "matter-clock")
	relink := modules.GID("relink", "ffff", "module", "matters", "matter-clock")
	prepareOn(t, e.ctx, mdb, mig, `SELECT 1`)
	prepareOn(t, e.ctx, mdb, relink, `SELECT 1`)
	// The core's own prepared transaction that isn't Togavsu's is no module's.
	prepareOn(t, e.ctx, e.app.Pool, "core-own-1", `SELECT 1`)
	defer func() {
		for _, gid := range []string{"togavsu-carry-job-w1-1", "core-own-1"} {
			_, _ = e.app.Pool.ExecContext(context.Background(), `ROLLBACK PREPARED '`+gid+`'`)
		}
		_, _ = e.svc.Schemas().ResolvePrepared(context.Background())
	}()

	prepared := func(gid string) bool {
		return e.count(`SELECT COUNT(*) FROM pg_prepared_xacts WHERE gid = $1`, gid) == 1
	}
	if err := e.svc.SettlePrepared(e.ctx); err != nil {
		t.Fatal(err)
	}
	if prepared("mod-own-1") || prepared(relink) {
		t.Fatal("the module's own transaction or an undecided merge part is still prepared")
	}
	if !prepared("togavsu-carry-job-w1-1") || !prepared(mig) || !prepared("core-own-1") {
		t.Fatal("a bring-back's, a migration's or the core's prepared transaction was finished")
	}
	notices := func() int {
		return e.count(`SELECT COUNT(*) FROM core.notifications WHERE kind = $1 AND user_id = $2 AND title LIKE '%matter-clock%'`,
			modules.StrayPreparedNoticeKind, string(e.admin.UserID))
	}
	if n := notices(); n != 1 {
		t.Fatalf("admin notices: %d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM core.notifications WHERE kind = $1 AND user_id = $2`, modules.StrayPreparedNoticeKind, string(e.staff.UserID)); n != 0 {
		t.Fatalf("staff notices: %d", n)
	}
	// Again while the notice is unread: rolled back, no second notice.
	prepareOn(t, e.ctx, mdb, "togavsu-other-2", `SELECT 1`)
	if err := e.svc.SettlePrepared(e.ctx); err != nil {
		t.Fatal(err)
	}
	if prepared("togavsu-other-2") {
		t.Fatal("a module's transaction under a name Togavsu doesn't give is still prepared")
	}
	if n := notices(); n != 1 {
		t.Fatalf("admin notices after a second rollback: %d", n)
	}
}

// A committed merge with an unsettled participant stays unavailable until
// recovery follows the durable commit decision.
func TestPGRelinkFinishRetriedInBackground(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	dep := e.rt.Last("matter-clock")
	mdb := e.moduleDB(dep.Secrets["togavsu_db_role"], dep.Secrets["togavsu_db_password"])
	if err := matterclock.SetTarget(e.ctx, mdb, string(e.open.ID), 50, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	token, err := e.app.Identity.IssueToken(e.ctx, identity.Caller{Principal: e.admin},
		identity.Issue{Name: "Merge regression reader", UserID: e.attorney.UserID, Scopes: []string{"matters:read", "matters:write"}})
	if err != nil {
		t.Fatal(err)
	}
	read := func() int {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/api/v1/matters/"+string(e.open.ID), nil)
		r.Header.Set("Authorization", "Bearer "+token.Secret)
		e.app.Handler().ServeHTTP(w, r)
		return w.Code
	}
	if status := read(); status != http.StatusOK {
		t.Fatalf("matter read before merge: HTTP %d", status)
	}
	s := e.app.Modules.Schemas()
	failed := 0
	modules.SetRelinkFinish(s, func(_ context.Context, _, _ string, commit bool) error {
		failed++
		if !commit {
			t.Error("the committed merge attempted to roll back its module")
		}
		if status := read(); status != http.StatusServiceUnavailable {
			t.Errorf("matter read during module settlement: HTTP %d", status)
		}
		return errors.New("synthetic: the database connection dropped")
	})
	t.Cleanup(func() { modules.SetRelinkFinish(s, nil) })
	mergeRequest := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/matters/"+string(e.open.ID)+"/merge",
			strings.NewReader(`{"survivor_id":"`+string(e.walled.ID)+`"}`))
		req.Header.Set("Authorization", "Bearer "+token.Secret)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "synthetic-merge-recovery")
		w := httptest.NewRecorder()
		e.app.Handler().ServeHTTP(w, req)
		return w
	}
	w := mergeRequest()
	modules.SetRelinkFinish(s, nil)
	if failed != 1 || w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), domain.CodeMergePending) {
		t.Fatalf("merge returned HTTP %d %s (finish tried %d times)", w.Code, w.Body, failed)
	}
	if status := read(); status != http.StatusServiceUnavailable {
		t.Fatalf("matter read exposed pending merge: HTTP %d", status)
	}
	if replay := mergeRequest(); replay.Code != http.StatusServiceUnavailable {
		t.Fatalf("merge replay exposed pending settlement: HTTP %d %s", replay.Code, replay.Body)
	}
	var apiErr *domain.APIError
	if n, err := e.app.Modules.Pump(e.ctx); n != 0 || !errors.As(err, &apiErr) || apiErr.Code != domain.CodeMergePending {
		t.Fatalf("event pump during settlement: %d, %v", n, err)
	}
	if e.count(`SELECT COUNT(*) FROM core.matters WHERE id = $1 AND archived = 1`, string(e.open.ID)) != 1 {
		t.Fatal("the merge didn't commit")
	}
	if e.count(`SELECT COUNT(*) FROM core.module_two_phase`) != 1 || e.count(`SELECT COUNT(*) FROM pg_prepared_xacts WHERE gid LIKE 'togavsu-2pc.relink.%'`) != 1 {
		t.Fatal("the decision row or the prepared module part is gone before the retry")
	}
	if e.count(`SELECT COUNT(*) FROM mod_matter_clock.matter_targets WHERE matter_id = $1`, string(e.walled.ID)) != 0 {
		t.Fatal("the module row moved before its part was committed")
	}
	got, err := s.SettleDecided(e.ctx)
	if err != nil || got.Committed != 1 || got.RolledBack != 0 {
		t.Fatalf("background settle: %+v %v", got, err)
	}
	if e.count(`SELECT COUNT(*) FROM core.module_two_phase`) != 0 || e.count(`SELECT COUNT(*) FROM pg_prepared_xacts`) != 0 {
		t.Fatal("the retry left the decision row or the prepared transaction")
	}
	if e.count(`SELECT COUNT(*) FROM mod_matter_clock.matter_targets WHERE matter_id = $1`, string(e.walled.ID)) != 1 {
		t.Fatal("the retry didn't move the module row")
	}
	if status := read(); status != http.StatusOK {
		t.Fatalf("matter read after settlement: HTTP %d", status)
	}
	if replay := mergeRequest(); replay.Code != http.StatusOK || !strings.Contains(replay.Body.String(), string(e.walled.ID)) || !strings.Contains(replay.Body.String(), string(e.open.ID)) {
		t.Fatalf("settled merge did not replay its original result: HTTP %d %s", replay.Code, replay.Body)
	}
	if e.count(`SELECT COUNT(*) FROM core.events WHERE action = 'matter.merged' AND record_id = $1`, string(e.open.ID)) != 1 {
		t.Fatal("merge replay emitted a second event")
	}
}

// A disabled module (login off) is read as its role from a core session when that read
// runs none of its code: an empty referencing table doesn't hold a file, a table with a
// row pointing at it does, and a table that can't be read that way still holds it.
func TestPGHoldersOfDisabledModule(t *testing.T) {
	e := newIso(t)
	files := []string{"01900000-0000-7000-8000-0000000000f1", "01900000-0000-7000-8000-0000000000f2"}
	for _, id := range files {
		if _, err := e.app.ExecContext(e.ctx, `INSERT INTO core.files (id, created_at, updated_at, created_by, name, extension, folder, status, origin,
attorney_only, shared_with_client, source, arrived_name, locked_fields, current_version_id, trashed_at)
VALUES ($1, 1, 1, $2, 'synthetic', 'pdf', '', '', 'firm', 0, 0, 'upload', 'synthetic.pdf', '', '', 1)`, id, string(domain.SystemUserID)); err != nil {
			t.Fatal(err)
		}
	}
	type mod struct {
		name, ddl string
		safe      bool
	}
	mods := []mod{
		{"holdplain", `CREATE TABLE refs (id int PRIMARY KEY, file_id text REFERENCES core.files (id));
CREATE INDEX refs_file ON refs (file_id);`, true},
		// Row level security on: not read this way.
		{"holdrls", `CREATE TABLE refs (id int PRIMARY KEY, file_id text REFERENCES core.files (id));
ALTER TABLE refs ENABLE ROW LEVEL SECURITY;`, false},
		// An index expression with the module's function: not read this way.
		{"holdexpr", `CREATE FUNCTION f(text) RETURNS text LANGUAGE sql IMMUTABLE AS $f$ SELECT $1 $f$;
CREATE TABLE refs (id int PRIMARY KEY, file_id text REFERENCES core.files (id));
CREATE INDEX refs_expr ON refs (f(file_id));`, false},
	}
	for _, m := range mods {
		role, _ := e.provision(m.name)
		if _, err := e.s.Migrate(e.ctx, m.name, role, []db.Migration{migration(1, "0001_refs.sql", m.ddl)}); err != nil {
			t.Fatalf("%s: %v", m.name, err)
		}
	}
	// holdplain points at the second file.
	plainRole, err := e.s.RoleName(e.ctx, "holdplain")
	if err != nil {
		t.Fatal(err)
	}
	pdb, err := e.dbs[0].Conn(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pdb.ExecContext(e.ctx, `INSERT INTO refs VALUES (1, $1)`, files[1]); err != nil {
		t.Fatalf("insert as %s: %v", plainRole, err)
	}
	_ = pdb.Close()
	for _, m := range mods {
		if err := e.s.Lock(e.ctx, m.name); err != nil {
			t.Fatal(err)
		}
	}
	holders := func(id string) []string {
		t.Helper()
		got, err := e.schemas().Holders(e.ctx, "files", domain.ID(id))
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	// The first file: only the modules that can't be read this way hold it.
	if got := strings.Join(holders(files[0]), ","); got != "holdexpr,holdrls" {
		t.Fatalf("holders of the unreferenced file: %q", got)
	}
	if got := strings.Join(holders(files[1]), ","); got != "holdexpr,holdplain,holdrls" {
		t.Fatalf("holders of the referenced file: %q", got)
	}
	// The read ran in a core session that went back to the core's role.
	var who string
	if err := e.app.QueryRowContext(e.ctx, `SELECT current_user::text`).Scan(&who); err != nil || who == plainRole {
		t.Fatalf("core session role after the read: %q %v", who, err)
	}
}

// A failed authentication for a still-enabled module must not trigger a read
// in a core-authenticated session. Keep an existing module session alive to
// exercise the boundary the old fallback assumed had been closed.
func TestPGHoldersRejectEnabledModulePasswordFailure(t *testing.T) {
	e := newIso(t)
	const name = "holdauth"
	const id = "01900000-0000-7000-8000-0000000000f1"
	role, mod := e.provision(name)
	if _, err := e.s.Migrate(e.ctx, name, role, []db.Migration{migration(1, "0001_refs.sql",
		`CREATE TABLE refs (id int PRIMARY KEY, file_id text REFERENCES core.files (id));`)}); err != nil {
		t.Fatal(err)
	}
	live, err := mod.Conn(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	if _, err := live.ExecContext(e.ctx, "SELECT 1"); err != nil {
		t.Fatal(err)
	}
	failed := &modules.Schemas{DB: e.app, Password: func(context.Context, string) (string, error) {
		return "incorrect-synthetic-password", nil
	}}
	if err := failed.AsModule(e.ctx, modules.SchemaFor(name), func(*sql.Tx) error { return nil }); !errors.Is(err, modules.ErrLoginOff) {
		t.Fatalf("expected authentication failure, got %v", err)
	}
	got, err := failed.Holders(e.ctx, "files", domain.ID(id))
	if err != nil || strings.Join(got, ",") != name {
		t.Fatalf("unreadable live module must conservatively count as a holder: %v %v", got, err)
	}
	if _, err := live.ExecContext(e.ctx, "SELECT 1"); err != nil {
		t.Fatalf("existing session was disturbed: %v", err)
	}
}

// Simulate a recoverable migration whose module owner temporarily cannot be
// assumed by the coordinator. Its core record must remain prepared, and an
// install retry must not report success even if an old resolver published it.
func TestPGMigrationRecoveryPublishesDDLFirst(t *testing.T) {
	e := newIso(t)
	const name = "migrationorder"
	role, mod := e.provision(name)
	m := migration(1, "0001_marks.sql", `CREATE TABLE marks (id text PRIMARY KEY);`)
	const nonce = "syntheticorder"
	const modGID = "togavsu-2pc.mig." + nonce + ".module.1." + name
	const coreGID = "togavsu-2pc.mig." + nonce + ".core.1." + name
	appURL, err := url.Parse(e.appDSN)
	if err != nil {
		t.Fatal(err)
	}
	adminURL, err := url.Parse(testkit.AdminURL(t))
	if err != nil {
		t.Fatal(err)
	}
	adminURL.Path = appURL.Path
	admin, err := db.OpenPostgres(adminURL.String(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	q := func(d *sql.DB, query string, args ...any) {
		t.Helper()
		if _, err := d.ExecContext(e.ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	defer func() {
		for _, gid := range []string{modGID, coreGID} {
			_, _ = admin.ExecContext(e.ctx, "ROLLBACK PREPARED '"+gid+"'")
		}
	}()
	prepareOn(t, e.ctx, mod, modGID, `CREATE TABLE marks (id text PRIMARY KEY)`)
	coreTx, err := e.app.Conn(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer coreTx.Close()
	for _, sqlText := range []string{"BEGIN", "INSERT INTO core.schema_migrations (owner, version, checksum, applied_at) VALUES ('" + modules.Owner(name) + "', 1, '" + m.Checksum + "', 1)", "PREPARE TRANSACTION '" + coreGID + "'"} {
		if _, err := coreTx.ExecContext(e.ctx, sqlText); err != nil {
			t.Fatal(err)
		}
	}
	q(e.app, `INSERT INTO core.module_two_phase (nonce,module_id,kind,decided_at) VALUES ($1,$2,'mig',1)`, nonce, name)
	// Remove the core's SET ROLE ability but not the module or its prepared transaction.
	q(e.app, "REVOKE SET OPTION FOR "+role+" FROM CURRENT_USER")
	if _, err := e.app.ExecContext(e.ctx, "SET ROLE "+role); err == nil {
		q(e.app, "RESET ROLE")
		t.Fatal("fixture still has SET ROLE")
	}
	if _, err := e.s.SettleDecided(e.ctx); err == nil {
		t.Fatal("settlement unexpectedly succeeded")
	}
	if e.count(`SELECT count(*) FROM core.schema_migrations WHERE owner=$1 AND version=1`, modules.Owner(name)) != 0 {
		t.Fatal("published migration record before its module DDL")
	}
	if e.count(`SELECT count(*) FROM pg_prepared_xacts WHERE database=current_database()`) != 2 {
		t.Fatal("lost a prepared participant")
	}
	// Emulate the earlier resolver's partial publication.
	q(admin, "COMMIT PREPARED '"+coreGID+"'")
	if _, err := e.s.Migrate(e.ctx, name, role, []db.Migration{m}); err == nil {
		t.Fatal("retry reported success while module DDL was pending")
	}
	q(e.app, "GRANT "+role+" TO CURRENT_USER WITH SET TRUE")
	if ran, err := e.s.Migrate(e.ctx, name, role, []db.Migration{m}); err != nil || ran != 0 {
		t.Fatalf("recovery retry: ran=%d err=%v", ran, err)
	}
	if e.count(`SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname='marks'`, modules.SchemaFor(name)) != 1 {
		t.Fatal("module DDL did not settle")
	}
	e.noPrepared()
}
