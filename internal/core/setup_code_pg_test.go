package core

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/settings"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

func TestSetupCodeLegacyInstallUpgradeFromBatch2(t *testing.T) {
	for _, finished := range []bool{true, false} {
		t.Run(fmt.Sprintf("finished=%t", finished), func(t *testing.T) {
			ctx := context.Background()
			dsn := testDSN(t)
			ms, err := migrations()
			if err != nil {
				t.Fatal(err)
			}
			// This checked-in name/checksum inventory comes from the real batch2
			// merge base, not a numeric cutoff on the candidate's migration list.
			raw, err := os.ReadFile("testdata/batch2-migrations.json")
			if err != nil {
				t.Fatal(err)
			}
			var inventory struct {
				Revision   string
				Migrations []db.Migration
			}
			if err := json.Unmarshal(raw, &inventory); err != nil {
				t.Fatal(err)
			}
			want := map[string]string{}
			for _, m := range inventory.Migrations {
				if !strings.HasSuffix(m.Name, "_setup_code") {
					want[m.Name] = m.Checksum
				}
			}
			var batch2 []db.Migration
			var setup db.Migration
			later, head, batchHead := 0, 1750, 0
			for _, m := range ms {
				if checksum, ok := want[m.Name]; ok {
					if checksum != m.Checksum {
						t.Fatalf("batch2 migration %s changed since %s", m.Name, inventory.Revision)
					}
					batch2 = append(batch2, m)
					delete(want, m.Name)
					if m.Version > batchHead {
						batchHead = m.Version
					}
				} else if strings.HasSuffix(m.Name, "_setup_code") {
					setup = m
				} else {
					later++
					if m.Version > head {
						head = m.Version
					}
				}
			}
			if len(want) != 0 || len(batch2) == 0 {
				t.Fatalf("missing batch2 migrations: %v", want)
			}
			if setup.Version != 1750 {
				t.Fatalf("setup-code migration must follow batch2 at 1750, got %d", setup.Version)
			}
			pool, err := db.OpenPostgres(dsn, "core")
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			// Apply the complete batch2 migration set before the setup-code table exists.
			if err := db.Apply(ctx, pool, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: batch2}); err != nil {
				t.Fatal(err)
			}
			assertVersion := func(want int) {
				t.Helper()
				var version int
				if err := pool.QueryRow(`SELECT max(version) FROM schema_migrations WHERE owner = 'core'`).Scan(&version); err != nil {
					t.Fatal(err)
				}
				if version != want {
					t.Fatalf("migration head = %d, want %d", version, want)
				}
			}
			assertNoSetupTable := func() {
				t.Helper()
				var absent bool
				if err := pool.QueryRow(`SELECT to_regclass('core.core_setup_code') IS NULL`).Scan(&absent); err != nil {
					t.Fatal(err)
				}
				if !absent {
					t.Fatal("batch2 must not have a setup-code table")
				}
			}
			assertVersion(batchHead)
			assertNoSetupTable()
			if err := audit.InstallPrivileges(ctx, pool); err != nil {
				t.Fatal(err)
			}
			aud, err := audit.New(audit.NewPostgres(pool), time.Now)
			if err != nil {
				t.Fatal(err)
			}
			sealed, err := settings.NewSealingStore(db.SettingsStore{DB: pool, Dialect: "postgres"}, testKey,
				func(key string) bool { return key == "backups.passphrase" })
			if err != nil {
				t.Fatal(err)
			}
			reg, err := settings.New(sealed, aud)
			if err != nil {
				t.Fatal(err)
			}
			if finished {
				// The previous release called identity.Setup without a setup-code gate.
				pg := identity.NewPG(pool)
				ids, err := identity.New(identity.Deps{
					Users: pg.Users(), Sessions: pg.Sessions(), Passwords: pg.Passwords(),
					TOTP: pg.TOTP(), Recovery: pg.Recovery(), Tokens: pg.Tokens(),
					Audit: aud, Settings: reg, Key: testKey,
				})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := ids.Setup(ctx, (setupBody{FirmName: "Legacy Firm", TimeZone: "UTC", AdminName: "Legacy Admin",
					AdminEmail: "legacy@example.test", Password: adminPassword, BackupPassphrase: "legacy-backup-passphrase"}).input()); err != nil {
					t.Fatal(err)
				}
			} else {
				who := domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
				if _, err := reg.Set(ctx, "firm.name", "Unfinished Firm", who); err != nil {
					t.Fatal(err)
				}
			}
			// Reproduce the old number through the real provider: it must reject the
			// missing lower version rather than applying it on an upgraded install.
			old := setup
			old.Version, old.Name = 1257, "1257_setup_code"
			oldSet := append(append([]db.Migration(nil), batch2...), old)
			n, err := db.ApplyCount(ctx, pool, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: oldSet})
			if err == nil || !strings.Contains(err.Error(), "missing (out-of-order)") || !strings.Contains(err.Error(), "version 1257") || n != 0 {
				t.Fatalf("old migration number: applied=%d, error=%v", n, err)
			}
			t.Logf("old migration rejected: %v", err)
			assertVersion(batchHead)
			assertNoSetupTable()
			// Upgrade using the production path. Only the setup-code migration and
			// the migrations merged after it should run.
			if n, err := MigrateCount(ctx, dsn); err != nil || n != 1+later {
				t.Fatalf("upgrade: applied=%d, want %d, error=%v", n, 1+later, err)
			}
			assertVersion(head)
			if n, err := MigrateCount(ctx, dsn); err != nil || n != 0 {
				t.Fatalf("repeat upgrade: applied=%d, error=%v", n, err)
			}
			// Do not open the core or fabricate a completion marker to seed this fixture.
			// Migration 1750 must leave the legacy installation unmarked and hashless.
			fixture := &App{Pool: pool}
			hash, guesses, complete := codeState(t, fixture)
			if hash != nil || guesses != 0 || complete != 0 {
				t.Fatal("legacy fixture does not match migration 1750's initial state")
			}
			app, srv := start(t, dsn)
			hash, guesses, complete = codeState(t, app)
			c := newClient(t, srv.URL)
			if !finished {
				if !matchesSetupCode(hash, testkit.SetupCode(t)) || guesses != 0 || complete != 0 {
					t.Fatal("firm name without an admin closed setup instead of generating a code")
				}
				status := c.must(http.StatusOK, "GET", "/api/v1/setup", nil)
				if status.json["ready"] != false || status.json["setup_code_required"] != true {
					t.Fatal(status.body)
				}
				return
			}
			if testkit.SetupLogText(t) != "" || hash != nil || guesses != 0 || complete != 1 {
				t.Fatal("legacy completed install printed a code or failed to persist completion without a hash")
			}
			// Compare contents, not just counts: refusals must not overwrite the firm,
			// credentials or any existing account/audit row.
			snapshot := func() string {
				t.Helper()
				var rows []string
				for _, table := range []string{"users", "password_credentials", "sessions", "totp_secrets", "settings", "audit_log", "core_setup_code"} {
					var data string
					if err := pool.QueryRow(`SELECT coalesce(string_agg(row_to_json(r)::text, '' ORDER BY row_to_json(r)::text), '') FROM ` + table + ` r`).Scan(&data); err != nil {
						t.Fatal(err)
					}
					rows = append(rows, table+":"+data)
				}
				return strings.Join(rows, "\n")
			}
			before := snapshot()
			for _, path := range []string{"/setup", "/api/v1/setup"} {
				input := setupRequest("")
				var body any = input
				if path == "/setup" {
					form := url.Values{}
					for key, value := range input {
						form.Set(key, value)
					}
					body = form
				}
				r := c.must(http.StatusConflict, "POST", path, body)
				if path == "/api/v1/setup" {
					if str(t, r.json, "code") != "already_set_up" {
						t.Fatal(r.body)
					}
				} else if !strings.Contains(r.body, errSetupComplete.Message) {
					t.Fatal("HTML setup did not show the already_set_up error")
				}
				if snapshot() != before {
					t.Fatalf("%s refusal changed stored setup data", path)
				}
			}
			var out bytes.Buffer
			if err := RegenerateSetupCode(ctx, dsn, &out); !errors.Is(err, errSetupComplete) || out.Len() != 0 {
				t.Fatal("legacy install allowed setup-code", err)
			}
			if snapshot() != before || testkit.SetupLogText(t) != "" {
				t.Fatal("legacy setup refusal changed stored data or printed a code")
			}
		})
	}
}

func setupRequest(code string) map[string]string {
	return map[string]string{"setup_code": code, "firm_name": "Synthetic Firm", "time_zone": "UTC", "admin_name": "Synthetic Admin",
		"admin_email": "setup@example.test", "password": adminPassword, "backup_passphrase": "synthetic-backup-passphrase"}
}

func setupCounts(t *testing.T, app *App) string {
	t.Helper()
	var counts []string
	for _, table := range []string{"users", "password_credentials", "sessions", "totp_secrets", "settings", "audit_log"} {
		var n int
		if err := app.Pool.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		counts = append(counts, fmt.Sprintf("%s=%d", table, n))
	}
	return strings.Join(counts, ",")
}

func codeState(t *testing.T, app *App) ([]byte, int, int) {
	t.Helper()
	var hash []byte
	var guesses, complete int
	if err := app.Pool.QueryRow(`SELECT code_hash, failures, complete FROM core_setup_code WHERE singleton = 1`).Scan(&hash, &guesses, &complete); err != nil {
		t.Fatal(err)
	}
	return hash, guesses, complete
}

func noCredential(t *testing.T, response string, codes ...string) {
	t.Helper()
	for _, code := range codes {
		hash := hashSetupCode(code)
		for _, secret := range []string{code, normalizeSetupCode(code), hex.EncodeToString(hash[:])} {
			if strings.Contains(response, secret) {
				t.Fatal("setup credential or hash escaped into an HTTP response or audit record")
			}
		}
	}
}

func TestSetupCodeRefusalAndCompletion(t *testing.T) {
	dsn := testDSN(t)
	app, srv := start(t, dsn)
	c := newClient(t, srv.URL)
	code := testkit.SetupCode(t)
	hash, _, _ := codeState(t, app)
	if !matchesSetupCode(hash, code) || bytes.Contains(hash, []byte(code)) {
		t.Fatal("database must store only the code digest")
	}
	before := setupCounts(t, app)
	for _, guess := range []string{"", "ZZZZ-ZZZZ-ZZZZ"} {
		input := setupRequest(guess)
		if guess == "" {
			delete(input, "setup_code")
		}
		r := c.must(http.StatusForbidden, "POST", "/api/v1/setup", input)
		if str(t, r.json, "code") != "setup_code_invalid" {
			t.Fatal(r.body)
		}
		if after := setupCounts(t, app); after != before {
			t.Fatalf("refusal wrote account, firm or audit data: %s -> %s", before, after)
		}
		noCredential(t, r.body, code)
	}
	form := url.Values{}
	for key, value := range setupRequest("ZZZZ-ZZZZ-ZZZZ") {
		form.Set(key, value)
	}
	r := c.must(http.StatusForbidden, "POST", "/setup", form)
	if !strings.Contains(r.body, "Setup code is missing or incorrect") || !strings.Contains(r.body, `name="setup_code"`) {
		t.Fatal("HTML refusal did not show setup with a plain error")
	}
	noCredential(t, r.body, code, "ZZZZ-ZZZZ-ZZZZ")
	if after := setupCounts(t, app); after != before {
		t.Fatal("HTML refusal wrote setup data")
	}
	for _, path := range []string{"/setup", "/api/v1/setup"} {
		r := c.must(http.StatusOK, "GET", path, nil)
		if path == "/setup" {
			field := strings.Index(r.body, `name="setup_code"`)
			firm := strings.Index(r.body, `name="firm_name"`)
			if field < 0 || field >= firm || !strings.Contains(r.body, "docker compose logs core") || !strings.Contains(r.body, "setup-code</code>") {
				t.Fatal("setup must lead with the code field and explain both ways to get it")
			}
		}
		noCredential(t, r.body, code)
	}
	status := c.must(http.StatusOK, "GET", "/api/v1/setup", nil)
	if status.json["setup_code_required"] != true {
		t.Fatal(status.body)
	}
	log := testkit.SetupLogText(t)
	if strings.Count(log, "Setup code refused for client \"127.0.0.1:") != 3 || strings.Contains(log, "ZZZZ") {
		t.Fatal("refusal log must contain each client address and no guess")
	}
	// Neither a forged enrollment token nor a direct confirm can create an admin.
	c.must(http.StatusUnauthorized, "POST", "/setup/confirm", url.Values{"enrollment_token": {"forged"}, "code": {"123456"}})
	if setupCounts(t, app) != before {
		t.Fatal("confirm without enrollment wrote setup data")
	}
	correct := strings.ToLower(strings.ReplaceAll(code, "-", " "))
	r = c.must(http.StatusCreated, "POST", "/api/v1/setup", setupRequest(correct))
	noCredential(t, r.body, code)
	hash, guesses, complete := codeState(t, app)
	if hash != nil || guesses != 0 || complete != 1 {
		t.Fatal("setup did not delete its hash and close the code gate")
	}
	status = c.must(http.StatusOK, "GET", "/api/v1/setup", nil)
	if status.json["ready"] != true || status.json["setup_code_required"] == true {
		t.Fatal(status.body)
	}
	noCredential(t, status.body, code)
	var audit string
	if err := app.Pool.QueryRow(`SELECT coalesce(string_agg(row_to_json(a)::text, ''), '') FROM audit_log a`).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	noCredential(t, audit, code, "ZZZZ-ZZZZ-ZZZZ")
	c.must(http.StatusConflict, "POST", "/api/v1/setup", setupRequest(code))
	var out bytes.Buffer
	if err := RegenerateSetupCode(context.Background(), dsn, &out); err == nil || out.Len() != 0 {
		t.Fatal("finished setup allowed a new code", err)
	}
}

func TestSetupCodeRestartAndCommand(t *testing.T) {
	dsn := testDSN(t)
	app, srv := start(t, dsn)
	old := testkit.SetupCode(t)
	srv.Close()
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	app, srv = start(t, dsn)
	current := testkit.SetupCode(t)
	if current == old {
		t.Fatal("restart reused the old setup code")
	}
	c := newClient(t, srv.URL)
	c.must(http.StatusForbidden, "POST", "/api/v1/setup", setupRequest(old))
	var out bytes.Buffer
	if err := RegenerateSetupCode(context.Background(), dsn, &out); err != nil {
		t.Fatal(err)
	}
	replacement := strings.TrimSuffix(strings.TrimPrefix(out.String(), setupCodePrefix), "\n")
	if out.String() != setupCodePrefix+replacement+"\n" || replacement == current {
		t.Fatal("setup-code did not print exactly one new code line")
	}
	hash, guesses, _ := codeState(t, app)
	if !matchesSetupCode(hash, replacement) || guesses != 0 {
		t.Fatal("command did not replace the persistent hash and reset guesses")
	}
	c.must(http.StatusForbidden, "POST", "/api/v1/setup", setupRequest(current))
	c.must(http.StatusCreated, "POST", "/api/v1/setup", setupRequest(replacement))
	// Completion survives a restart and never prints another credential.
	srv.Close()
	_ = app.Close()
	priorLog := testkit.SetupLogText(t)
	app, _ = start(t, dsn)
	if testkit.SetupLogText(t) != priorLog {
		t.Fatal("completed install printed a setup code on restart")
	}
	hash, _, complete := codeState(t, app)
	if hash != nil || complete != 1 {
		t.Fatal("completed install reopened its setup credential")
	}
}

func TestSetupCodeFifthGuessAcrossClients(t *testing.T) {
	dsn := testDSN(t)
	app, srv := start(t, dsn)
	_, other := start(t, dsn)
	original := testkit.SetupCode(t)
	for i := 1; i <= 5; i++ {
		base := srv.URL
		if i%2 == 0 {
			base = other.URL
		}
		c := newClient(t, base)
		if i%2 == 0 {
			c.must(http.StatusForbidden, "POST", "/setup", url.Values{"setup_code": {"WRONG"}})
		} else {
			c.must(http.StatusForbidden, "POST", "/api/v1/setup", setupRequest("WRONG"))
		}
		hash, guesses, _ := codeState(t, app)
		if i < 5 && (!matchesSetupCode(hash, original) || guesses != i) {
			t.Fatalf("code retired before fifth guess or lost a guess: %d", i)
		}
		if i == 5 && (matchesSetupCode(hash, original) || guesses != 0) {
			t.Fatal("fifth wrong guess did not retire the active code")
		}
	}
	if strings.Count(testkit.SetupLogText(t), setupCodePrefix) != 3 {
		t.Fatal("replacement code was not printed once")
	}
	current := testkit.SetupCode(t)
	c := newClient(t, srv.URL)
	c.must(http.StatusForbidden, "POST", "/api/v1/setup", setupRequest(original))
	c.must(http.StatusCreated, "POST", "/api/v1/setup", setupRequest(current))
}

func TestSetupCodeConcurrentGuesses(t *testing.T) {
	app, srv := start(t, testDSN(t))
	old := testkit.SetupCode(t)
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			newClient(t, srv.URL).must(http.StatusForbidden, "POST", "/api/v1/setup", setupRequest("WRONG"))
		}()
	}
	wg.Wait()
	hash, guesses, _ := codeState(t, app)
	if matchesSetupCode(hash, old) || guesses != 0 || strings.Count(testkit.SetupLogText(t), setupCodePrefix) != 2 {
		t.Fatal("concurrent guesses lost updates or rotated more than once")
	}
}

type failedSetupLog struct{}

func (failedSetupLog) Write([]byte) (int, error) { return 0, errors.New("synthetic log failure") }

func TestSetupCodeLogFailureStillRetiresCode(t *testing.T) {
	app, srv := start(t, testDSN(t))
	old := testkit.SetupCode(t)
	app.setupLog = failedSetupLog{}
	c := newClient(t, srv.URL)
	for i := 0; i < 5; i++ {
		r := c.must(http.StatusInternalServerError, "POST", "/api/v1/setup", setupRequest("WRONG"))
		noCredential(t, r.body, old)
	}
	hash, guesses, _ := codeState(t, app)
	if matchesSetupCode(hash, old) || guesses != 0 {
		t.Fatal("a failed log sink kept the retired code active")
	}
}

// The real merge-base migration set includes setup-code at 1750. Exercise that
// installed head as well as the legacy pre-setup fixture above.
func TestLawPayUpgradeFromBatch2SetupCodeHead(t *testing.T) {
	ctx := context.Background()
	raw, err := os.ReadFile("testdata/batch2-migrations.json")
	if err != nil {
		t.Fatal(err)
	}
	var inventory struct{ Migrations []db.Migration }
	if err := json.Unmarshal(raw, &inventory); err != nil {
		t.Fatal(err)
	}
	all, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, m := range inventory.Migrations {
		want[m.Name] = m.Checksum
	}
	var installed []db.Migration
	for _, m := range all {
		if checksum, ok := want[m.Name]; ok {
			if checksum != m.Checksum {
				t.Fatalf("batch2 migration changed: %s", m.Name)
			}
			installed = append(installed, m)
			delete(want, m.Name)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing batch2 migrations: %v", want)
	}
	dsn := testDSN(t)
	pool, err := db.OpenPostgres(dsn, "core")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.Apply(ctx, pool, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: installed}); err != nil {
		t.Fatal(err)
	}
	var head int
	if err := pool.QueryRow(`SELECT max(version) FROM schema_migrations WHERE owner='core'`).Scan(&head); err != nil || head != 1750 {
		t.Fatalf("head=%d %v", head, err)
	}
	if n, err := MigrateCount(ctx, dsn); err != nil || n != len(all)-len(installed) {
		t.Fatalf("upgrade applied=%d: %v", n, err)
	}
	if n, err := MigrateCount(ctx, dsn); err != nil || n != 0 {
		t.Fatalf("repeat applied=%d: %v", n, err)
	}
	if _, err := pool.Exec(`SELECT intake_dob, opposing_party, situation_brief, intake_flags, intake_conflicts_result FROM core.matters`); err != nil {
		t.Fatal(err)
	}
}
