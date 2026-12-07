package marketplace

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEmailVerificationStartupRequiresSMTP(t *testing.T) {
	cfg := Defaults()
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
		if err == nil || !strings.Contains(err.Error(), "author email verification needs SMTP") || !strings.Contains(err.Error(), "smtp_host") {
			t.Fatalf("unclear startup error: %v", err)
		}
	}
	cfg.SMTPHost = "smtp.example.test"
	cfg.MailFrom = "market@example.test"
	cfg.OperatorEmail = "operator@example.test"
	if err := m.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	cfg.SMTPHost = " \t"
	if err := m.ApplyConfig(cfg); err == nil || !strings.Contains(err.Error(), "smtp_host") {
		t.Fatalf("accepted blank SMTP host: %v", err)
	}
}

func TestEmailVerificationRetiredConfigCannotDisableVerification(t *testing.T) {
	e := newEnv(t)
	a := e.author("Verification", "verification@example.test")
	current, err := e.m.Author(a.token)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.m.commit(func(s *State) error { findAuthor(s, current.ID).EmailVerified = false; return nil }); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"false", "true", "null"} {
		t.Run(value, func(t *testing.T) {
			cfg := e.m.config()
			raw, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(raw, []byte("require_email_verification")) {
				t.Fatal("retired setting remains in Config")
			}
			raw = append(raw[:len(raw)-1], []byte(`,"require_email_verification":`+value+`}`)...)
			path := filepath.Join(e.dir, "config.json")
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			old := log.Writer()
			log.SetOutput(&output)
			defer log.SetOutput(old)
			cfg, err = LoadConfig(path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(output.String(), "require_email_verification is ignored") || !strings.Contains(output.String(), "always required") {
				t.Fatal("missing startup notice", output.String())
			}
			if err := e.m.ApplyConfig(cfg); err != nil {
				t.Fatal(err)
			}
			for _, version := range []string{"1.0.0", "2.0.0"} {
				expectCode(t, e.publish(a, pkg(t, "verification", version), nil), 403, "email_unverified")
			}
			st := snapshot(e)
			if len(st.Listings) != 0 || len(st.ScanQueue) != 0 || st.Authors[0].EmailVerified {
				t.Fatal("unverified upload changed publishing state")
			}
			// A retired opt-out must not allow startup without SMTP either.
			raw = bytes.Replace(raw, []byte(`"smtp_host":"smtp.example.test"`), []byte(`"smtp_host":""`), 1)
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), "author email verification needs SMTP") {
				t.Fatalf("retired setting bypassed SMTP validation: %v", err)
			}
		})
	}
	if err := e.m.ResendVerification(current); err != nil {
		t.Fatal(err)
	}
	expectCode(t, e.do("GET", "/verify-email?token="+emailToken(t, e, current.Email), "", nil), 200, "")
	expectCode(t, e.publish(a, pkg(t, "verification", "1.0.0"), nil), 202, "")
	if err := e.m.commit(func(s *State) error { findAuthor(s, current.ID).EmailVerified = false; return nil }); err != nil {
		t.Fatal(err)
	}
	expectCode(t, e.publish(a, pkg(t, "verification", "2.0.0"), nil), 403, "email_unverified")
	if got := len(snapshot(e).Listings[0].Versions); got != 1 {
		t.Fatalf("unverified author published an update: %d versions", got)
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
		for _, id := range []string{"explicit", "pending", "expired"} {
			if err := publishAllowed(&st, id, cfg); !errors.Is(err, ErrEmailUnverified) {
				t.Fatalf("pass %d: %s: want email_unverified, got %v", pass, id, err)
			}
		}
		if err := store.save(st); err != nil {
			t.Fatal(err)
		}
	}
}
