//go:build integration

package supervisor

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/settings"
)

// TestAdoptFieldKeyAsCoreRole runs the restore's field key step on a loaded copy owned
// by the core's login role, as in Compose: the archive's key is kept under the
// installation key in a row that role can read, a row sealed on another computer is
// dropped, and a key-less archive from another computer names what to re-enter.
func TestAdoptFieldKeyAsCoreRole(t *testing.T) {
	raw := os.Getenv("TOGAVSU_TEST_DATABASE_URL")
	if raw == "" {
		t.Fatal("TOGAVSU_TEST_DATABASE_URL is required")
	}
	ctx := context.Background()
	psql := os.Getenv("TOGAVSU_PSQL")
	if psql == "" {
		psql = "psql"
	}
	admin, err := withDatabase(raw, "postgres")
	if err != nil {
		t.Fatal(err)
	}
	const role, db, pass = "togavsu_ci_fieldkey_app", "togavsu_fieldkey_ci", "synthetic-app-password"
	for _, stmt := range []string{
		"DROP DATABASE IF EXISTS " + db + " WITH (FORCE)",
		"DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '" + role + "') THEN CREATE ROLE " + role + " LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE; END IF; END $$",
		"ALTER ROLE " + role + " PASSWORD '" + pass + "'",
		"CREATE DATABASE " + db,
		"GRANT CONNECT, CREATE ON DATABASE " + db + " TO " + role,
	} {
		if err := psqlExec(ctx, psql, admin, stmt); err != nil {
			t.Fatal(stmt, err)
		}
	}
	t.Cleanup(func() { _ = psqlExec(context.Background(), psql, admin, "DROP DATABASE IF EXISTS "+db+" WITH (FORCE)") })
	target, err := withDatabase(raw, db)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(role, pass)
	app := u.String()

	keyA := bytes.Repeat([]byte{0xa7}, 32) // the firm's computer
	keyB := bytes.Repeat([]byte{0xb8}, 32) // this installation
	smtp := sealSetting(t, keyA, "synthetic-smtp-password")
	seed := `
CREATE SCHEMA core;
CREATE TABLE core.settings (key text PRIMARY KEY, value text NOT NULL);
CREATE TABLE core.storage_backends (name text NOT NULL, settings_ciphertext text NOT NULL);
CREATE TABLE core.module_secrets (module_id text NOT NULL, name text NOT NULL, value text NOT NULL);
CREATE TABLE core.totp_secrets (id text PRIMARY KEY, ciphertext text NOT NULL);
CREATE TABLE core.practice_records (kind text, id text, body text);
INSERT INTO core.settings VALUES ('mail.smtp_password', '` + smtp + `'), ('firm.name', 'Synthetic Firm');
INSERT INTO core.storage_backends VALUES ('Office | NAS', 'v1:synthetic');
INSERT INTO core.module_secrets VALUES ('synthetic-module', 'token', 'v1:synthetic');
INSERT INTO core.totp_secrets VALUES ('t1', 'enc:v1:synthetic');
INSERT INTO core.practice_records VALUES ('contact', 'c1', '{"ssn":"enc:v1:synthetic"}');
`
	if err := ApplyCommand(psql, app)(ctx, strings.NewReader(seed)); err != nil {
		t.Fatal(err)
	}

	// Key-less archive from computer A restored on B: everything sealed is named.
	reenter, err := adoptFieldKey(ctx, psql, target, role, keyB, nil)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(reenter, "\n")
	for _, want := range []string{"Setting: Mail Password (mail.smtp_password)", "Storage backend connection settings: Office | NAS",
		"Module secrets: synthetic-module", "Two-factor sign-in: 1 enrollment(s)", "Sealed client identifiers: 1 record(s)"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("re-enter list %q lacks %q", joined, want)
		}
	}

	// The archive carries A's key: it is kept under B's key, readable by the core role.
	reenter, err = adoptFieldKey(ctx, psql, target, role, keyB, keyA)
	if err != nil || len(reenter) != 0 {
		t.Fatalf("adopt: %v %v", reenter, err)
	}
	got, err := DatabaseFieldKey(psql, app, keyB)(ctx)
	if err != nil || !bytes.Equal(got, keyA) {
		t.Fatalf("core role reads %x %v, want the firm's key", got, err)
	}
	owner, err := psqlLines(ctx, psql, target, "SELECT tableowner FROM pg_tables WHERE schemaname = 'core' AND tablename = 'core_field_key'")
	if err != nil || len(owner) != 1 || owner[0] != role {
		t.Fatalf("core_field_key owner %v %v", owner, err)
	}

	// A key-less archive whose row was sealed on another computer: the row would stop
	// the core from starting, so it goes, and the secrets are named.
	reenter, err = adoptFieldKey(ctx, psql, target, role, bytes.Repeat([]byte{0xc9}, 32), nil)
	if err != nil || len(reenter) == 0 {
		t.Fatalf("foreign row: %v %v", reenter, err)
	}
	if rows, err := psqlLines(ctx, psql, target, "SELECT count(*) FROM core.core_field_key"); err != nil || rows[0] != "0" {
		t.Fatalf("foreign row kept: %v %v", rows, err)
	}

	// The archive's key is this installation's own: no row, nothing to re-enter.
	reenter, err = adoptFieldKey(ctx, psql, target, role, keyA, keyA)
	if err != nil || len(reenter) != 0 {
		t.Fatalf("own key: %v %v", reenter, err)
	}
}

func sealSetting(t *testing.T, key []byte, plain string) string {
	t.Helper()
	// The settings seal: "enc:v1:" and base64 of nonce plus AES-256-GCM, no additional data.
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	stored := "enc:v1:" + base64.StdEncoding.EncodeToString(aead.Seal(nonce, nonce, []byte(plain), nil))
	if !settings.Opens(key, stored) {
		t.Fatal("synthetic seal does not open")
	}
	return stored
}
