package modules_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	matterclock "github.com/CharitonMedia/togavsu/examples/matter-clock"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

func code(err error) string {
	var api *domain.APIError
	if errors.As(err, &api) {
		return api.Code
	}
	return ""
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func sampleManifest(t *testing.T) []byte {
	t.Helper()
	files, err := matterclock.Files()
	if err != nil {
		t.Fatal(err)
	}
	return files[modules.ManifestFile]
}

// quiesceLine is a manifest's container.quiesce line.
var quiesceLine = regexp.MustCompile(`(?m)^  quiesce: .*\n`)

// withContainer drops the manifest's quiesce line, if any, and adds lines to its
// container after the port, so a test sets data_dir and quiesce as it needs.
func withContainer(manifest, lines string) string {
	return strings.Replace(quiesceLine.ReplaceAllString(manifest, ""), "  port: 8080\n", "  port: 8080\n"+lines, 1)
}

func TestSampleManifestParses(t *testing.T) {
	m, err := modules.ParseManifest(sampleManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != "matter-clock" || m.Version != "1.0.0" || m.Schema() != "mod_matter_clock" {
		t.Fatalf("manifest: %+v", m)
	}
	if len(m.Widgets) != 1 || m.Widgets[0].Target == nil || m.Widgets[0].Target.Tab != "hours" {
		t.Fatalf("widget: %+v", m.Widgets)
	}
	ws, err := m.DashboardWidgets()
	if err != nil || ws[0].Target != "/modules/matter-clock/tabs/hours" || ws[0].W != 4 {
		t.Fatalf("dashboard widget %+v %v", ws, err)
	}
	if !strings.Contains(m.Help.Pages[0].Body, "Hours this month") || !strings.HasSuffix(m.Help.Pages[0].Body, "\n") {
		t.Fatalf("block text: %q", m.Help.Pages[0].Body)
	}
	if got := m.Data.Extends[0]; got.Name != "targets" || got.Table != "matter_targets" || !got.Columns[1].AttorneyOnly {
		t.Fatalf("extends: %+v", got)
	}
	if m.Data.Views[0].Name != "monthly_targets" || !m.Permissions[0].IsRequired() {
		t.Fatalf("views/permissions: %+v %+v", m.Data.Views, m.Permissions)
	}
}

func TestYAMLSubsetRefusals(t *testing.T) {
	base := string(sampleManifest(t))
	cases := map[string]string{
		"anchor":        strings.Replace(base, "name: Matter Clock", "name: &a Matter Clock", 1),
		"tab indent":    strings.Replace(base, "  image:", "\timage:", 1),
		"duplicate key": base + "\nname: Again\n",
		"flow map":      strings.Replace(base, "    size:\n      w: 4\n      h: 2\n", "    size: {w: 4, h: 2}\n", 1),
		"unknown key":   base + "\nsurprise: true\n",
		"two documents": base + "\n---\nid: other\n",
		"lone {":        strings.Replace(base, "name: Matter Clock", "name: {", 1),
	}
	for name, src := range cases {
		if _, err := modules.ParseManifest([]byte(src)); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

func TestManifestRefusals(t *testing.T) {
	base := quiesceLine.ReplaceAllString(string(sampleManifest(t)), "")
	cases := map[string]struct{ from, to string }{
		// AC-011: a widget with no click-through target is refused at install.
		"widget without target":  {"    target:\n      tab: hours\n      params: [matter_id]\n", ""},
		"target tab undeclared":  {"      tab: hours\n      params", "      tab: nowhere\n      params"},
		"forbidden scope":        {"  - scope: events:read\n", "  - scope: tokens:write\n"},
		"events need scope":      {"  - scope: events:read\n    reason: Hear about new time entries and matters.\n", ""},
		"bad id":                 {"id: matter-clock", "id: Matter_Clock"},
		"bad replaces":           {"settings:\n", "replaces: notes\nsettings:\n"},
		"trust needs flag":       {"settings:\n", "replaces: trust\nsettings:\n"},
		"unquoted version":       {`version: "1.0.0"`, "version: 1.0"},
		"no digest":              {"  digest: sha256:", "  digest: md5:"},
		"page outside module":    {"    path: /widget", "    path: //evil.example/widget"},
		"unknown record":         {"      record: matter\n      table", "      record: wiki\n      table"},
		"data folder relative":   {"  port: 8080\n", "  port: 8080\n  data_dir: data\n  quiesce: /quiesce\n"},
		"data folder system":     {"  port: 8080\n", "  port: 8080\n  data_dir: /etc/clock\n  quiesce: /quiesce\n"},
		"data folder secrets":    {"  port: 8080\n", "  port: 8080\n  data_dir: /run/secrets\n  quiesce: /quiesce\n"},
		"data folder no quiesce": {"  port: 8080\n", "  port: 8080\n  data_dir: /var/lib/clock\n"},
		"quiesce relative":       {"  port: 8080\n", "  port: 8080\n  data_dir: /var/lib/clock\n  quiesce: quiesce\n"},
		"quiesce query":          {"  port: 8080\n", "  port: 8080\n  data_dir: /var/lib/clock\n  quiesce: /quiesce?now=1\n"},
		"quiesce fragment":       {"  port: 8080\n", "  port: 8080\n  data_dir: /var/lib/clock\n  quiesce: \"/quiesce#x\"\n"},
		"quiesce dots":           {"  port: 8080\n", "  port: 8080\n  data_dir: /var/lib/clock\n  quiesce: /a/../quiesce\n"},
		"quiesce space":          {"  port: 8080\n", "  port: 8080\n  data_dir: /var/lib/clock\n  quiesce: \"/qui esce\"\n"},
		"quiesce host":           {"  port: 8080\n", "  port: 8080\n  quiesce: //evil.example/quiesce\n"},
		"quiesce unclean":        {"  port: 8080\n", "  port: 8080\n  quiesce: /quiesce/\n"},
	}
	for name, c := range cases {
		if !strings.Contains(base, c.from) {
			t.Fatalf("%s: fixture text missing", name)
		}
		_, err := modules.ParseManifest([]byte(strings.Replace(base, c.from, c.to, 1)))
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	ok := strings.Replace(base, "settings:\n", "replaces: trust\nemits: [trust.flag_raised]\nsettings:\n", 1)
	if _, err := modules.ParseManifest([]byte(ok)); err != nil {
		t.Fatalf("trust replacement with flag: %v", err)
	}
	withData := strings.Replace(base, "  port: 8080\n", "  port: 8080\n  data_dir: /var/lib/clock\n  quiesce: /quiesce\n", 1)
	if m, err := modules.ParseManifest([]byte(withData)); err != nil || m.Container.DataDir != "/var/lib/clock" || m.Container.Quiesce != "/quiesce" {
		t.Fatalf("data folder: %+v %v", m.Container, err)
	}
	// A module with no data folder may still name a quiesce path.
	quiesceOnly := strings.Replace(base, "  port: 8080\n", "  port: 8080\n  quiesce: /hooks/quiesce\n", 1)
	if m, err := modules.ParseManifest([]byte(quiesceOnly)); err != nil || m.Container.Quiesce != "/hooks/quiesce" {
		t.Fatalf("quiesce without data folder: %+v %v", m.Container, err)
	}
}

// TestManifestDataFolderNeedsQuiesce: a backup asks a module with a data folder to
// finish its writes first, so the manifest must say where.
func TestManifestDataFolderNeedsQuiesce(t *testing.T) {
	src := withContainer(string(sampleManifest(t)), "  data_dir: /var/lib/clock\n")
	_, err := modules.ParseManifest([]byte(src))
	var api *domain.APIError
	if !errors.As(err, &api) || api.Field != "container.quiesce" || !strings.Contains(api.Message, "quiesce path") {
		t.Fatalf("data folder without quiesce: %v", err)
	}
	for _, p := range []string{"/quiesce", "/internal/quiesce", "/v1/backup-quiesce", "/a_b.c~d"} {
		if !modules.ValidQuiescePath(p) {
			t.Errorf("%s refused", p)
		}
	}
	for _, p := range []string{"", "quiesce", "//host/q", "/a/../b", "/a/./b", "/a//b", "/q/", "/q?x=1", "/q#x", "/q x", "/q%20", "/q\\x"} {
		if modules.ValidQuiescePath(p) {
			t.Errorf("%q accepted", p)
		}
	}
}

// TestReservedContractOperationNames: CORE-31 reserves events and providers so they
// cannot collide with POST …/events and GET …/providers (Codex P2).
func TestReservedContractOperationNames(t *testing.T) {
	base := string(sampleManifest(t))
	base = strings.Replace(base, "permissions:\n",
		"permissions:\n  - scope: contracts:provide\n    reason: Provide.\n", 1)
	provide := "provides:\n  - contract: phone.provider.v1\n    operations:\n      - name: echo\n        path: /contracts/echo\n"
	if !strings.HasSuffix(base, "\n") {
		base += "\n"
	}
	okSrc := base + provide
	if _, err := modules.ParseManifest([]byte(okSrc)); err != nil {
		t.Fatalf("echo operation should parse: %v", err)
	}
	for _, reserved := range []string{"events", "providers"} {
		bad := base + "provides:\n  - contract: phone.provider.v1\n    operations:\n      - name: " + reserved + "\n        path: /contracts/" + reserved + "\n"
		_, err := modules.ParseManifest([]byte(bad))
		if err == nil {
			t.Fatalf("operation name %q accepted", reserved)
		}
		if !strings.Contains(err.Error(), "reserved") && !strings.Contains(err.Error(), reserved) {
			t.Fatalf("operation %q refusal: %v", reserved, err)
		}
	}
}

// Signature checks belong to the marketplace component (Deps.Signing); ReadPackage only
// unpacks bytes it verified and parses the manifest.
func TestReadPackage(t *testing.T) {
	raw, err := matterclock.Archive(nil)
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := modules.ReadPackage(raw)
	if err != nil || pkg.Manifest.ID != "matter-clock" || !strings.HasPrefix(pkg.Digest, "sha256:") {
		t.Fatalf("read %+v %v", pkg, err)
	}
	noManifest, _ := matterclock.Archive(func(f map[string][]byte) { delete(f, modules.ManifestFile) })
	if _, err := modules.ReadPackage(noManifest); err == nil {
		t.Fatal("package without a manifest accepted")
	}
	if _, err := modules.ReadPackage([]byte("not a tarball")); err == nil {
		t.Fatal("garbage accepted")
	}
}

func TestPackageMigrations(t *testing.T) {
	raw, err := matterclock.Archive(func(f map[string][]byte) {
		f["migrations/0002_more.sql"] = []byte("CREATE INDEX received_events_action_idx ON received_events (action);")
	})
	if err != nil {
		t.Fatal(err)
	}
	pkg, _ := modules.ReadPackage(raw)
	ms, err := pkg.Migrations()
	if err != nil || len(ms) != 2 || ms[0].Version != 1 || ms[1].Version != 2 || ms[0].Checksum == "" {
		t.Fatalf("migrations %+v %v", ms, err)
	}
	raw, _ = matterclock.Archive(func(f map[string][]byte) { f["migrations/bad.sql"] = []byte("SELECT 1") })
	pkg, _ = modules.ReadPackage(raw)
	if _, err := pkg.Migrations(); code(err) != modules.CodeMigration {
		t.Fatalf("badly named migration: %v", err)
	}
}

// A FROM inside EXTRACT, SUBSTRING, TRIM or OVERLAY is call syntax, not a relation the
// view reads; a subquery inside such a call is still checked.
func TestViewCallFromIsNotARelation(t *testing.T) {
	check := func(view string) error {
		raw, err := matterclock.Archive(func(f map[string][]byte) {
			f["migrations/0002_view.sql"] = []byte(view)
		})
		if err != nil {
			t.Fatal(err)
		}
		pkg, err := modules.ReadPackage(raw)
		if err != nil {
			t.Fatal(err)
		}
		_, err = pkg.CheckedMigrations()
		return err
	}
	ok := "CREATE VIEW event_ages AS SELECT e.event_id, extract(epoch FROM to_timestamp(e.received_at)) AS secs, " +
		"substring(e.action FROM 1 FOR 3) AS verb, trim(both ' ' FROM e.record_id) AS rec FROM received_events e;"
	if err := check(ok); err != nil {
		t.Fatalf("call FROM read as a relation: %v", err)
	}
	bad := "CREATE VIEW leak AS SELECT extract(epoch FROM (SELECT max(m.opened_at) FROM core.matters m)) AS secs FROM received_events;"
	if err := check(bad); code(err) != modules.CodeMigration || !strings.Contains(err.Error(), "core.matters") {
		t.Fatalf("subquery inside EXTRACT not checked: %v", err)
	}
}

func TestWebhookSignature(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	body := []byte(`{"id":"e1"}`)
	sig := modules.SignWebhookHeaders("s3cret", now, body)
	if !strings.HasPrefix(sig.Get(modules.SignatureHeader), "t=1800000000,v1=") || sig.Get(modules.TimestampHeader) != "1800000000" {
		t.Fatalf("contract format: %q", sig)
	}
	if err := modules.VerifyWebhookHeaders("s3cret", sig, body, now, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := modules.VerifyWebhookHeaders("other", sig, body, now, time.Minute); err == nil {
		t.Fatal("wrong secret accepted")
	}
	if err := modules.VerifyWebhookHeaders("s3cret", sig, []byte(`{"id":"e2"}`), now, time.Minute); err == nil {
		t.Fatal("changed body accepted")
	}
	if err := modules.VerifyWebhookHeaders("s3cret", http.Header{modules.SignatureHeader: {"t=1,v1=deadbeef"}, modules.TimestampHeader: {"1800000000"}}, body, now, time.Minute); err == nil {
		t.Fatal("malformed t=,v1= signature accepted")
	}
}

func TestSubscriptionsAndDomains(t *testing.T) {
	subs := []string{"time_entry.*", "matter.created"}
	for action, want := range map[string]bool{"time_entry.created": true, "time_entry.updated": true, "matter.created": true, "matter.updated": false, "time_entryx.created": false} {
		if modules.Subscribed(subs, action) != want {
			t.Errorf("%s: want %v", action, want)
		}
	}
	for path, want := range map[string]string{
		"/api/v1/calendar-events": "calendar", "/api/v1/calendar-events/x": "calendar", "/api/v1/deadlines:bulk": "calendar",
		"/api/v1/calendar/court-proposals": "calendar", "/calendar/court-proposals": "calendar",
		"/calendar": "calendar", "/calendar/deadlines": "calendar", "/api/v1/trust-entries": "trust", "/trust/ledger": "trust",
		"/api/v1/time-entries": "time", "/api/v1/matters": "", "/calendarx": "", "/api/v1/modules": "",
	} {
		if got := modules.DomainOf(path); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
}

func TestSupervisorClient(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer local-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.URL.Path == "/v1/modules/gone/stop" {
			http.Error(w, "no such module container", http.StatusNotFound)
			return
		}
		if r.URL.Path == "/v1/backups" {
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"b1","sha256":"abc","bytes":10,"created_at":"2026-11-11T00:00:00Z"}`)
			return
		}
		if r.Method == http.MethodPut {
			var d modules.Deployment
			if err := json.NewDecoder(r.Body).Decode(&d); err != nil || d.Digest == "" || d.Secrets["togavsu_api_token"] != "tok" {
				http.Error(w, "bad deployment", http.StatusBadRequest)
				return
			}
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	s := &modules.Supervisor{URL: srv.URL, Secret: "local-secret", ModuleURL: "http://togavsu-mod-%s:%d", Ports: func(string) int { return 8080 }}
	ctx := context.Background()
	if err := s.Deploy(ctx, modules.Deployment{Module: "matter-clock", Digest: "sha256:x", Secrets: map[string]string{"togavsu_api_token": "tok"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Stop(ctx, "matter-clock"); err != nil {
		t.Fatal(err)
	}
	// A module with no container is already stopped.
	if err := s.Stop(ctx, "gone"); err != nil {
		t.Fatalf("stop with no container: %v", err)
	}
	b, err := s.Create(ctx, modules.UninstallBackupReason)
	if err != nil || b.ID != "b1" || b.SHA256 != "abc" {
		t.Fatalf("backup: %+v %v", b, err)
	}
	want := "PUT /v1/modules/matter-clock,POST /v1/modules/matter-clock/start,POST /v1/modules/matter-clock/stop,POST /v1/modules/gone/stop,POST /v1/backups"
	if got := strings.Join(calls, ","); got != want {
		t.Fatalf("calls %s", got)
	}
	if s.BaseURL("matter-clock") != "http://togavsu-mod-matter-clock:8080" {
		t.Fatal(s.BaseURL("matter-clock"))
	}
	bad := &modules.Supervisor{URL: srv.URL, Secret: "wrong"}
	if err := bad.Stop(ctx, "matter-clock"); err == nil {
		t.Fatal("wrong supervisor secret accepted")
	}
}

func TestCoreUpdate2GOccupancyUsesCalendarRead(t *testing.T) {
	raw := strings.Replace(string(sampleManifest(t)), "permissions:\n", "permissions:\n  - scope: calendar:read\n    reason: Synthetic intake scheduling.\n", 1)
	if _, err := modules.ParseManifest([]byte(raw)); err != nil {
		t.Fatal(err)
	}
}

func TestSupervisorLeaseAcquisitionHonorsDeadline(t *testing.T) {
	stop := make(chan struct{})
	defer close(stop)
	s := &modules.Supervisor{URL: "http://supervisor.invalid", HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-stop:
			return nil, errors.New("test ended before request cancellation")
		}
	})}}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, release, err := s.Lease(ctx)
		if release != nil {
			release()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("stalled acquisition: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stalled acquisition ignored its deadline")
	}
}

// A core updated ahead of its supervisor keeps working: a supervisor without the
// lease route answers with its router's plain 404 or 405, so the steps go ahead
// without a lease, and a missing data route reads as a supervisor that needs an
// update. The supervisor's own JSON 404 is still an error.
func TestSupervisorFromBeforeLeases(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, http.StatusText(status), status)
		}))
		s := &modules.Supervisor{URL: srv.URL, Secret: "local-secret"}
		ctx := context.Background()
		leased, release, err := s.Lease(ctx)
		if err != nil || modules.LeaseID(leased) != "" {
			t.Fatalf("%d: lease from an older supervisor: %v", status, err)
		}
		release()
		if _, err := s.Health(ctx, "matter-clock"); !errors.Is(err, modules.ErrSupervisorTooOld) {
			t.Fatalf("%d: health on an older supervisor: %v", status, err)
		}
		if err := s.RemoveData(ctx, "matter-clock", "b1"); !errors.Is(err, modules.ErrSupervisorTooOld) {
			t.Fatalf("%d: data delete on an older supervisor: %v", status, err)
		}
		if err := s.CheckData(ctx, "matter-clock", "b1"); !errors.Is(err, modules.ErrSupervisorTooOld) {
			t.Fatalf("%d: data check on an older supervisor: %v", status, err)
		}
		srv.Close()
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"not_found","message":"not found"}`)
	}))
	defer srv.Close()
	s := &modules.Supervisor{URL: srv.URL, Secret: "local-secret"}
	if _, _, err := s.Lease(context.Background()); err == nil {
		t.Fatal("a supervisor's own not-found answer granted a lease")
	}
	if _, err := s.Health(context.Background(), "matter-clock"); err == nil || errors.Is(err, modules.ErrSupervisorTooOld) {
		t.Fatalf("a supervisor's own not-found answer reported legacy health: %v", err)
	}
	if err := s.RemoveData(context.Background(), "matter-clock", "b1"); err == nil || errors.Is(err, modules.ErrSupervisorTooOld) {
		t.Fatalf("a supervisor's own not-found answer read as an older supervisor: %v", err)
	}
}

// The supervisor's data check names the backup, and its refusal reads as a backup
// without the module's files.
func TestSupervisorDataCheck(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Method + " " + r.URL.RequestURI()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error":"backup_lacks_module_data","message":"the backup has no copy of the module's files"}`)
	}))
	defer srv.Close()
	s := &modules.Supervisor{URL: srv.URL, Secret: "local-secret"}
	err := s.CheckData(context.Background(), "matter-clock", "20261211T010203Z-0123456789abcdef")
	if !errors.Is(err, modules.ErrBackupLacksModuleData) {
		t.Fatalf("refusal: %v", err)
	}
	if got != "GET /v1/modules/matter-clock/data?backup=20261211T010203Z-0123456789abcdef" {
		t.Fatalf("request %q", got)
	}
}

func TestSupervisorDataCapability(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		supported  bool
	}{
		{"old", "404 page not found", http.StatusNotFound, false},
		{"absent", `{}`, http.StatusOK, false},
		{"supported", `{"data_dir":true}`, http.StatusOK, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/modules/capabilities" || r.Header.Get("Authorization") != "Bearer synthetic" {
					t.Errorf("bad capability request")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			s := &modules.Supervisor{URL: srv.URL, Secret: "synthetic"}
			err := s.CheckDataCapability(context.Background())
			if tc.supported && err != nil || !tc.supported && !errors.Is(err, modules.ErrSupervisorTooOld) {
				t.Fatalf("capability: %v", err)
			}
		})
	}
}
