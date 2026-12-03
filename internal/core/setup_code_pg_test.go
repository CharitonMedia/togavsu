package core

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/testkit"
)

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
