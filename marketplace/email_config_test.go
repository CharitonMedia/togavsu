package marketplace

import (
	"bytes"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEmailVerificationStartupRequiresSMTPOrExplicitOptOut(t *testing.T) {
	cfg := Defaults()
	if !cfg.RequireEmailVerification {
		t.Fatal("verification must default on")
	}
	dir := t.TempDir()
	cfg.DataDir = dir
	raw, _ := json.Marshal(cfg)
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	m, err := Open(dir, cfg.AuthorSession(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{func() error { _, err := LoadConfig(path); return err }(), m.ApplyConfig(cfg), func() error { _, err := NewServer(m, cfg, opToken, nil); return err }()} {
		if err == nil || !strings.Contains(err.Error(), "require_email_verification") || !strings.Contains(err.Error(), "smtp_host") {
			t.Fatalf("unclear startup error: %v", err)
		}
	}
	cfg.SMTPHost = "smtp.example.test"
	cfg.MailFrom = "market@example.test"
	cfg.OperatorEmail = "operator@example.test"
	if err := m.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	cfg.RequireEmailVerification = false
	cfg.SMTPHost = ""
	var output bytes.Buffer
	old := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(old)
	if err := m.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "warning") || !strings.Contains(output.String(), "require_email_verification is false") {
		t.Fatal("missing startup warning", output.String())
	}
}

func TestEmailVerificationOptOutAllowsPublishingUnverifiedAuthor(t *testing.T) {
	e := newEnv(t)
	a := e.author("Opt out", "optout@example.test")
	if err := e.m.commit(func(s *State) error { s.Authors[0].EmailVerified = false; return nil }); err != nil {
		t.Fatal(err)
	}
	e.autoScan = false
	expectCode(t, e.publish(a, pkg(t, "optout", "1.0.0"), nil), 202, "")
	if snapshot(e).Authors[0].EmailVerified {
		t.Fatal("opt out invented verification")
	}
}

func TestEmailVerificationLegacyMigrationPreservesNewAccounts(t *testing.T) {
	dir := t.TempDir()
	raw := `{"authors":[{"id":"legacy"},{"id":"explicit","email_verified":false},{"id":"pending","email_token_hash":"pending"},{"id":"expired","email_token_expires":"2020-01-01T00:00:00Z"},{"id":"verified","email_verified":true}]}`
	if err := os.WriteFile(filepath.Join(dir, stateName), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	store := fileStore{dir: dir}
	for pass := 0; pass < 2; pass++ {
		st, err := store.load()
		if err != nil {
			t.Fatal(err)
		}
		for i, a := range st.Authors {
			want := i == 0 || i == 4
			if a.EmailVerified != want {
				t.Fatalf("pass %d: %+v", pass, a)
			}
		}
		cfg := Defaults()
		if err := publishAllowed(&st, "legacy", cfg); err != nil {
			t.Fatal("legacy author cannot publish", err)
		}
		if err := store.save(st); err != nil {
			t.Fatal(err)
		}
	}
}
