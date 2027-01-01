package core

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// backupsAdminApp opens a core on a fake supervisor that also answers the update routes,
// and returns the server, an admin and a staff user.
func backupsAdminApp(t *testing.T, with ...func(*Config)) (*App, *fakeSupervisor, chan bool, *client, *client) {
	t.Helper()
	sup := &fakeSupervisor{dests: map[string]map[string]any{}}
	inner := sup.handler(t)
	forced := make(chan bool, 4)
	outer := http.NewServeMux()
	outer.HandleFunc("/", inner.ServeHTTP)
	auth := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+supSecret {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
				return
			}
			h(w, r)
		}
	}
	outer.HandleFunc("GET /v1/updates", auth(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"updates": []any{
			map[string]any{"time": "2026-11-10T08:00:00Z", "kind": "update", "actor": "supervisor", "fields": map[string]string{"status": "applied", "from": "core@sha256:aa", "to": "core@sha256:bb"}},
			map[string]any{"time": "2026-11-11T08:00:00Z", "kind": "update", "actor": "supervisor", "fields": map[string]string{"status": "refused", "reason": "signature", "image": "core@sha256:cc"}},
		}})
	}))
	outer.HandleFunc("POST /v1/updates", auth(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]bool
		_ = json.NewDecoder(r.Body).Decode(&body)
		forced <- body["force"]
		writeJSON(w, http.StatusOK, map[string]any{"status": "current"})
	}))
	outer.HandleFunc("GET /v1/restores", auth(func(w http.ResponseWriter, _ *http.Request) {
		// Two restores, newest first, as the supervisor lists them.
		writeJSON(w, http.StatusOK, map[string]any{"restores": []any{
			map[string]any{"id": "restore-20261112T090200Z-00000000000000bb", "backup_id": "20261112T090000Z-0123456789abcdef", "status": "completed", "started": "2026-11-12T09:02:00Z"},
			map[string]any{"id": "restore-20261105T080000Z-00000000000000aa", "backup_id": "20261104T020000Z-00000000000000aa", "status": "failed", "error": "files_not_restored", "started": "2026-11-05T08:00:00Z"},
		}})
	}))
	supSrv := httptest.NewServer(outer)
	t.Cleanup(supSrv.Close)
	dsn := testDSN(t)
	passFile := filepath.Join(t.TempDir(), "backup_passphrase")
	if err := os.WriteFile(passFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{SetupLog: testkit.SetupLog(t), DatabaseURL: dsn, Key: testKey, Domain: "firm.example", DataDir: dataDir(t, dsn),
		SupervisorURL: supSrv.URL, SupervisorSecret: supSecret, BackupPassphraseFile: passFile, NoBackground: true, MailEvery: -1}
	for _, f := range with {
		f(&cfg)
	}
	app, err := Open(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(app.Handler())
	t.Cleanup(func() { srv.Close(); _ = app.Close() })
	admin := firstRun(t, srv.URL)
	staff, _ := enrollUser(t, app, srv.URL, admin, "Uma", "uma@firm.example", domain.RoleStaff)
	return app, sup, forced, admin, staff
}

// formOutcome reads the notice or error a tab form redirected back with.
func formOutcome(t *testing.T, r resp) (notice, failure string) {
	t.Helper()
	if r.code != http.StatusSeeOther {
		t.Fatalf("form answered %d, not a redirect: %s", r.code, r.body)
	}
	u, err := url.Parse(r.loc)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("notice"), u.Query().Get("error")
}

// restoreUpload posts the Restore form as a browser does: multipart, with the archive
// as a file and the CSRF token in the form.
func restoreUpload(t *testing.T, c *client, fields url.Values, name string, archive []byte) resp {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fields.Set("csrf", c.csrf)
	for k, vs := range fields {
		for _, v := range vs {
			_ = mw.WriteField(k, v)
		}
	}
	fw, _ := mw.CreateFormFile("archive", name)
	_, _ = fw.Write(archive)
	_ = mw.Close()
	req, err := http.NewRequest(http.MethodPost, c.base+"/admin/backups/restore", &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	res, err := c.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	return resp{code: res.StatusCode, loc: res.Header.Get("Location")}
}

// TestBackupsAndUpdatesTabs covers the admin screens for the six jobs that ran only
// through the API: back up now, download, add a destination, restore (from a backup on
// the server and from an uploaded file), Update now and the update history. Each form
// runs the API's own handler as the signed-in admin, so the supervisor sees the same
// calls and the audit log the same rows; staff get neither the screens nor the forms.
func TestBackupsAndUpdatesTabs(t *testing.T) {
	app, sup, forced, admin, staff := backupsAdminApp(t)
	const held = "20261112T090000Z-0123456789abcdef"

	page := admin.must(http.StatusOK, "GET", "/admin?tab=backups", nil).body
	newer, older := strings.Index(page, `id="restore-restore-20261112T090200Z`), strings.Index(page, `id="restore-restore-20261105T080000Z`)
	if newer < 0 || older < 0 || newer > older {
		t.Fatalf("Past restores is not newest first: newer at %d, older at %d", newer, older)
	}
	for _, want := range []string{"Back up now", "/api/v1/backups/" + held + "/download", "Backup destinations", "Restore a backup",
		`action="/admin/backups/restore"`, `enctype="multipart/form-data"`, `name="passphrase"`, `name="confirm"`,
		`name="delay"`, `max="240"`, `value="10"`, `name="reason"`} {
		if !strings.Contains(page, want) {
			t.Errorf("Backups tab has no %q", want)
		}
	}
	upd := admin.must(http.StatusOK, "GET", "/admin?tab=updates", nil).body
	for _, want := range []string{"Update now", "Update history", "core@sha256:bb", "failed its signature check"} {
		if !strings.Contains(upd, want) {
			t.Errorf("Updates tab has no %q", want)
		}
	}

	// Staff: no tabs, and the forms never reach the supervisor.
	for _, tab := range []string{"backups", "updates"} {
		if body := staff.do("GET", "/admin?tab="+tab, nil).body; strings.Contains(body, "Back up now") || strings.Contains(body, "Update now") {
			t.Errorf("staff see the %s tab", tab)
		}
	}
	for _, path := range []string{"/admin/backups/backup-now", "/admin/updates/update-now"} {
		r := staff.do("POST", path, url.Values{"csrf": {staff.csrf}})
		if r.code == http.StatusSeeOther {
			if n, _ := formOutcome(t, r); n != "" {
				t.Errorf("staff %s: %s", path, n)
			}
		}
	}
	sup.mu.Lock()
	if sup.createdBy != "" {
		t.Fatalf("a staff form reached the supervisor: %q", sup.createdBy)
	}
	sup.mu.Unlock()
	select {
	case <-forced:
		t.Fatal("a staff Update now reached the supervisor")
	default:
	}
	// A form without the CSRF token is refused before it reaches the API.
	if r := admin.do("POST", "/admin/backups/backup-now", url.Values{}, "X-CSRF-Token", ""); r.code == http.StatusSeeOther {
		if n, _ := formOutcome(t, r); n != "" {
			t.Fatalf("backup now without CSRF: %s", n)
		}
	}

	// Back up now.
	n, e := formOutcome(t, admin.do("POST", "/admin/backups/backup-now", url.Values{"csrf": {admin.csrf}}))
	if e != "" || !strings.Contains(n, "Backup made") {
		t.Fatalf("back up now: %q %q", n, e)
	}
	sup.mu.Lock()
	by := sup.createdBy
	sup.mu.Unlock()
	if by == "" {
		t.Fatal("back up now never reached the supervisor")
	}
	if r := auditFields(t, admin, "backup", held); r == "" {
		t.Fatal("back up now not audited")
	}

	// Download is the API's own route, by link.
	if dl := admin.do("GET", "/api/v1/backups/"+held+"/download", nil); dl.code != http.StatusOK || dl.body != "ARCHIVE" {
		t.Fatalf("download: %d %q", dl.code, dl.body)
	}

	// Add a destination: saved and tested at once; one that fails its test is still saved.
	n, e = formOutcome(t, admin.do("POST", "/admin/backups/destination", url.Values{"csrf": {admin.csrf}, "kind": {"local_path"},
		"name": {"Office NAS"}, "retention_days": {"30"}, "path": {"/srv/backups"}, "bucket": {"ignored"}}))
	if e != "" || !strings.Contains(n, "Office NAS is saved and passed its test") {
		t.Fatalf("add destination: %q %q", n, e)
	}
	n, e = formOutcome(t, admin.do("POST", "/admin/backups/destination", url.Values{"csrf": {admin.csrf}, "kind": {"network_path"},
		"name": {"Basement"}, "retention_days": {"14"}, "path": {"/unreachable"}}))
	if e != "" || !strings.Contains(n, "Basement is saved, but its test failed") {
		t.Fatalf("destination that fails its test: %q %q", n, e)
	}
	_, e = formOutcome(t, admin.do("POST", "/admin/backups/destination", url.Values{"csrf": {admin.csrf}, "kind": {"local_path"},
		"name": {"Bad days"}, "retention_days": {"a month"}, "path": {"/srv/other"}}))
	if !strings.Contains(e, "whole number") {
		t.Fatalf("retention that isn't a number: %q", e)
	}
	dests := items(t, admin.must(http.StatusOK, "GET", "/api/v1/backup-destinations", nil))
	if len(dests) != 2 {
		t.Fatalf("destinations: %v", dests)
	}
	var nas string
	for _, d := range dests {
		if d["name"] == "Office NAS" {
			nas = str(t, d, "id")
		}
	}
	page = admin.must(http.StatusOK, "GET", "/admin?tab=backups", nil).body
	if !strings.Contains(page, "Office NAS") || !strings.Contains(page, `value="`+nas+`"`) {
		t.Fatal("the new destination isn't on the Backups tab")
	}
	n, e = formOutcome(t, admin.do("POST", "/admin/backups/destination-test", url.Values{"csrf": {admin.csrf}, "destination_id": {nas}}))
	if e != "" || !strings.Contains(n, "Office NAS passed the test") {
		t.Fatalf("test destination: %q %q", n, e)
	}

	// Restore: the box, the passphrase and one source are required; a wrong passphrase
	// stops it before anyone is interrupted.
	_, e = formOutcome(t, admin.do("POST", "/admin/backups/restore", url.Values{"csrf": {admin.csrf}, "backup_id": {held}, "passphrase": {"synthetic-backup-passphrase"}}))
	if e == "" {
		t.Fatal("restore ran without the confirm box")
	}
	_, e = formOutcome(t, admin.do("POST", "/admin/backups/restore", url.Values{"csrf": {admin.csrf}, "backup_id": {held}, "passphrase": {"wrong"}, "confirm": {"yes"}}))
	if !strings.Contains(e, "passphrase") {
		t.Fatalf("wrong passphrase: %q", e)
	}
	sup.mu.Lock()
	if sup.restoredFrom != "" {
		t.Fatal("a refused restore reached the supervisor")
	}
	sup.mu.Unlock()
	// A warning delay sets the restore instead of starting it: the supervisor isn't
	// asked yet, and staff see the reason. Calling it off clears the way. The held
	// backup's archive passes the restore checks first.
	sup.mu.Lock()
	sup.archive = testArchive(t, held, "synthetic-backup-passphrase", testDumpSum)
	sup.mu.Unlock()
	n, e = formOutcome(t, admin.do("POST", "/admin/backups/restore", url.Values{"csrf": {admin.csrf}, "backup_id": {held},
		"passphrase": {"synthetic-backup-passphrase"}, "confirm": {"yes"}, "delay": {"5"}, "reason": {"Rolling back a bad import"}}))
	if e != "" || !strings.Contains(n, "Restore scheduled") {
		t.Fatalf("restore with a warning: %q %q", n, e)
	}
	sup.mu.Lock()
	if sup.restoredFrom != "" {
		t.Fatal("a restore with a warning reached the supervisor before its countdown")
	}
	sup.mu.Unlock()
	waiting := admin.do("GET", "/api/v1/restores/scheduled", nil)
	if waiting.code != http.StatusOK || !strings.Contains(string(waiting.body), "Rolling back a bad import") || !strings.Contains(string(waiting.body), `"warning_minutes":5`) {
		t.Fatalf("waiting restore: %d %s", waiting.code, waiting.body)
	}
	// The tab shows the waiting restore with Call off in place of the restore form,
	// which would be refused while one waits.
	page = admin.must(http.StatusOK, "GET", "/admin?tab=backups", nil).body
	for _, want := range []string{`id="restore-waiting"`, "Reason staff see: Rolling back a bad import", `action="/admin/backups/cancel-restore"`,
		"Call off the restore", "<code>" + held + "</code>"} {
		if !strings.Contains(page, want) {
			t.Fatalf("waiting restore on the tab: missing %q", want)
		}
	}
	if strings.Contains(page, `id="restore-backup"`) {
		t.Fatal("the restore form shows while a restore waits")
	}
	n, e = formOutcome(t, admin.do("POST", "/admin/backups/cancel-restore", url.Values{"csrf": {admin.csrf}}))
	if e != "" || !strings.Contains(n, "Restore called off") {
		t.Fatalf("call off: %q %q", n, e)
	}
	if r := admin.do("GET", "/api/v1/restores/scheduled", nil); r.code != http.StatusNotFound {
		t.Fatalf("the restore still waits after Call off: %d %s", r.code, r.body)
	}
	_, e = formOutcome(t, admin.do("POST", "/admin/backups/cancel-restore", url.Values{"csrf": {admin.csrf}}))
	if e == "" {
		t.Fatal("Call off with nothing waiting reported success")
	}
	page = admin.must(http.StatusOK, "GET", "/admin?tab=backups", nil).body
	if strings.Contains(page, `id="restore-waiting"`) || !strings.Contains(page, `id="restore-backup"`) {
		t.Fatal("the tab still shows a waiting restore after Call off")
	}
	n, e = formOutcome(t, admin.do("POST", "/admin/backups/restore", url.Values{"csrf": {admin.csrf}, "backup_id": {held},
		"passphrase": {"synthetic-backup-passphrase"}, "confirm": {"yes"}, "delay": {"0"}}))
	if e != "" || !strings.Contains(n, "Restore started") {
		t.Fatalf("restore: %q %q", n, e)
	}
	sup.mu.Lock()
	from := sup.restoredFrom
	sup.mu.Unlock()
	if from != held {
		t.Fatalf("restore asked the supervisor for %q", from)
	}

	// Restore from a backup file from elsewhere: uploaded under its file name, then
	// restored by its token. A refused restore leaves no uploaded copy behind.
	const other = "20261101T020000Z-fedcba9876543210"
	_, e = formOutcome(t, restoreUpload(t, admin, url.Values{"passphrase": {"wrong"}, "confirm": {"yes"}}, other+".tgbk", []byte("FOREIGN")))
	if !strings.Contains(e, "passphrase") {
		t.Fatalf("upload with a wrong passphrase: %q", e)
	}
	// The folder also keeps the restore audit rows; those are no upload.
	if left, _ := filepath.Glob(filepath.Join(app.backups.uploads, "*")); len(left) != 1 || filepath.Base(left[0]) != restoreAuditFile {
		t.Fatalf("a refused restore left its upload: %v", left)
	}
	n, e = formOutcome(t, restoreUpload(t, admin, url.Values{"passphrase": {"synthetic-backup-passphrase"}, "confirm": {"yes"}, "delay": {"0"}}, other+".tgbk", []byte("FOREIGN")))
	if e != "" || !strings.Contains(n, "Restore started") {
		t.Fatalf("restore from a file: %q %q", n, e)
	}
	sup.mu.Lock()
	body, name := sup.uploadBody, sup.uploadName
	sup.mu.Unlock()
	if body != "FOREIGN" || name != other+".tgbk" {
		t.Fatalf("uploaded archive: %q %q", body, name)
	}
	_, e = formOutcome(t, restoreUpload(t, admin, url.Values{"passphrase": {"synthetic-backup-passphrase"}, "confirm": {"yes"}, "backup_id": {held}}, held+".tgbk", []byte("HELD")))
	if e == "" {
		t.Fatal("a restore with two sources ran")
	}

	// Update now: a forced update, at once.
	n, e = formOutcome(t, admin.do("POST", "/admin/updates/update-now", url.Values{"csrf": {admin.csrf}}))
	if e != "" || !strings.Contains(n, "Update started") {
		t.Fatalf("update now: %q %q", n, e)
	}
	select {
	case f := <-forced:
		if !f {
			t.Fatal("Update now did not ask for an update outside the window")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Update now never reached the supervisor")
	}
}

// TestBackupsTabWithoutSupervisor: an install with no supervisor still opens both
// tabs and says why nothing is there, and a form says so too.
func TestBackupsTabWithoutSupervisor(t *testing.T) {
	dsn := testDSN(t)
	app, err := Open(context.Background(), Config{SetupLog: testkit.SetupLog(t), DatabaseURL: dsn, Key: testKey, Domain: "firm.example", DataDir: dataDir(t, dsn),
		NoBackground: true, MailEvery: -1})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(app.Handler())
	defer func() { srv.Close(); _ = app.Close() }()
	admin := firstRun(t, srv.URL)
	for _, tab := range []string{"backups", "updates"} {
		if page := admin.must(http.StatusOK, "GET", "/admin?tab="+tab, nil).body; !strings.Contains(page, "doesn&#39;t have one set up") {
			i := strings.Index(page, "admin-panel")
			t.Errorf("%s tab without a supervisor doesn't say why: %s", tab, page[max(i, 0):min(len(page), max(i, 0)+3000)])
		}
	}
	_, e := formOutcome(t, admin.do("POST", "/admin/backups/backup-now", url.Values{"csrf": {admin.csrf}}))
	if !strings.Contains(e, "doesn't have one set up") {
		t.Fatalf("back up now without a supervisor: %q", e)
	}
}

// TestRestoreFormReadsNoBodyFirst: the Restore form can carry a backup file of many
// gigabytes, so nothing reads its body before the session, the admin role and the CSRF
// token are checked, and an admin's upload streams to the uploads folder without a
// temporary copy. Each request goes straight to the handler with a body written only
// as fast as the handler reads it, in the order a browser sends the form's fields.
func TestRestoreFormReadsNoBodyFirst(t *testing.T) {
	app, _, _, admin, staff := backupsAdminApp(t)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	h := app.Handler()
	const large = 40 << 20 // past the 32 MiB a multipart parse keeps in memory
	const little = 1 << 20
	uploads := func() []string {
		left, _ := filepath.Glob(filepath.Join(app.backups.uploads, "*"))
		return left
	}

	// No session: a made-up cookie gets the sign-in page and the body stays unread.
	fake := &http.Cookie{Name: identity.SessionCookie("").Name, Value: "made-up-session"}
	r, read := streamRestore(t, h, admin, fake, "made-up-token", "synthetic-backup-passphrase", large)
	if r.code != http.StatusSeeOther || r.loc != "/login" {
		t.Fatalf("restore with a made-up session: %d %q", r.code, r.loc)
	}
	if read > little {
		t.Fatalf("restore with a made-up session read %d bytes of its body", read)
	}

	// Staff: refused before the body is read.
	r, read = streamRestore(t, h, staff, nil, staff.csrf, "synthetic-backup-passphrase", large)
	if _, e := formOutcome(t, r); e == "" {
		t.Fatal("staff ran a restore")
	}
	if read > little {
		t.Fatalf("a staff restore read %d bytes of its body", read)
	}

	// An admin's session with the wrong CSRF token: the upload API refuses before it
	// reads the archive.
	r, read = streamRestore(t, h, admin, nil, "not-the-token", "synthetic-backup-passphrase", large)
	if _, e := formOutcome(t, r); e == "" {
		t.Fatal("a restore with the wrong CSRF token ran")
	}
	if read > little {
		t.Fatalf("a restore with the wrong CSRF token read %d bytes of its body", read)
	}
	if left := uploads(); len(left) != 0 {
		t.Fatalf("a restore with the wrong CSRF token uploaded: %v", left)
	}

	// The admin, a large file and the wrong passphrase: the whole archive streams to the
	// uploads folder, the restore is refused, the upload is removed, and no temporary
	// copy was written along the way.
	r, read = streamRestore(t, h, admin, nil, admin.csrf, "wrong", large)
	if _, e := formOutcome(t, r); !strings.Contains(e, "passphrase") {
		t.Fatalf("a large upload with a wrong passphrase: %q", e)
	}
	if read < large {
		t.Fatalf("the upload read %d of %d bytes", read, large)
	}
	if left := uploads(); len(left) != 0 {
		t.Fatalf("a refused restore left its upload: %v", left)
	}
	if spilled, _ := os.ReadDir(tmp); len(spilled) != 0 {
		t.Fatalf("the upload wrote a temporary copy: %v", spilled)
	}
}

// streamRestore sends the Restore form to h as c, with an archive of size zero bytes
// written only as the handler reads it, and returns the answer and how many bytes of
// the body the handler read. A cookie, when given, replaces c's session.
func streamRestore(t *testing.T, h http.Handler, c *client, cookie *http.Cookie, csrf, pass string, size int64) (resp, int64) {
	t.Helper()
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		err := mw.WriteField("csrf", csrf)
		if err == nil {
			err = mw.WriteField("backup_id", "")
		}
		var fw io.Writer
		if err == nil {
			fw, err = mw.CreateFormFile("archive", "20261101T020000Z-fedcba9876543210.tgbk")
		}
		if err == nil {
			_, err = io.CopyN(fw, zeroes{}, size)
		}
		if err == nil {
			err = mw.WriteField("passphrase", pass)
		}
		if err == nil {
			err = mw.WriteField("confirm", "yes")
		}
		if err == nil {
			err = mw.Close()
		}
		_ = pw.CloseWithError(err)
	}()
	body := &countedReader{r: pr}
	base, err := url.Parse(c.base)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, c.base+"/admin/backups/restore", body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if cookie != nil {
		req.AddCookie(cookie)
	} else {
		for _, k := range c.http.Jar.Cookies(base) {
			req.AddCookie(k)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	_ = pr.CloseWithError(io.ErrClosedPipe)
	return resp{code: rec.Code, body: rec.Body.String(), loc: rec.Header().Get("Location")}, body.n
}

type zeroes struct{}

func (zeroes) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

type countedReader struct {
	r io.Reader
	n int64
}

func (c *countedReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
