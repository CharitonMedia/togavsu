package core

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"unicode"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/fieldkey"
	"github.com/CharitonMedia/togavsu/internal/identity"
)

// These are the setup credential's fixed format and retirement rule, not firm settings.
const setupAlphabet = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"
const setupCodePrefix = "TOGAVSU SETUP CODE: "

var errSetupComplete = &domain.APIError{Code: "already_set_up", Message: "Setup is already complete."}
var errSetupCodeInvalid = &domain.APIError{Code: "setup_code_invalid", Message: "Setup code is missing or incorrect. On the install computer, run docker compose exec core /usr/local/bin/core setup-link and open the link it prints."}

// A process can rotate codes while serving requests. Keep each log entry whole.
var setupLogMu sync.Mutex

func newSetupCode() (string, error) {
	const setupCodeLength = 12
	var code strings.Builder
	for i := 0; i < setupCodeLength; i++ {
		if i > 0 && i%4 == 0 {
			code.WriteByte('-')
		}
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(setupAlphabet))))
		if err != nil {
			return "", err
		}
		code.WriteByte(setupAlphabet[n.Int64()])
	}
	return code.String(), nil
}

func normalizeSetupCode(code string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || unicode.IsSpace(r) {
			return -1
		}
		return unicode.ToUpper(r)
	}, code)
}

func hashSetupCode(code string) [sha256.Size]byte {
	return sha256.Sum256([]byte(normalizeSetupCode(code)))
}

func matchesSetupCode(hash []byte, code string) bool {
	guess := hashSetupCode(code)
	return subtle.ConstantTimeCompare(hash, guess[:]) == 1
}

func printSetupCode(out io.Writer, code string, help bool) error {
	setupLogMu.Lock()
	defer setupLogMu.Unlock()
	line := setupCodePrefix + code + "\n"
	if help {
		line += "Enter the setup code on the setup page.\n"
	}
	_, err := io.WriteString(out, line)
	return err
}

// lockSetupCode serializes checks, setup writes and rotations across processes.
// The singleton row stays after completion, with no hash, to keep setup closed even
// if every admin is later deactivated. Legacy installs are recognized as well.
func lockSetupCode(ctx context.Context, pool *sql.DB) (*sql.Tx, []byte, int, bool, error) {
	tx, err := pool.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, 0, false, err
	}
	var hash []byte
	var failures, complete int
	err = tx.QueryRowContext(ctx, `SELECT code_hash, failures, complete FROM core_setup_code WHERE singleton = 1 FOR UPDATE`).Scan(&hash, &failures, &complete)
	if err == nil && complete == 0 {
		// Backup passphrase is the last setting identity.Setup writes. Its value may
		// be encrypted; this check reads only existence, never the secret itself.
		var finished bool
		err = tx.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM settings WHERE key IN ('firm.name', 'backups.passphrase') AND value <> '') = 2
			AND EXISTS (SELECT 1 FROM users WHERE roles LIKE '%"admin"%')`).Scan(&finished)
		if finished {
			complete = 1
		}
	}
	if err != nil {
		_ = tx.Rollback()
		return nil, nil, 0, false, err
	}
	return tx, hash, failures, complete != 0, nil
}

func finishSetupCode(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `UPDATE core_setup_code SET code_hash = NULL, code_sealed = NULL, failures = 0, complete = 1 WHERE singleton = 1`); err != nil {
		return err
	}
	return tx.Commit()
}

func replaceSetupCode(ctx context.Context, tx *sql.Tx, out io.Writer, help bool, key []byte) error {
	code, err := newSetupCode()
	if err != nil {
		return err
	}
	sealed, err := sealSetupCode(key, code)
	if err != nil {
		return err
	}
	hash := hashSetupCode(code)
	if _, err := tx.ExecContext(ctx, `UPDATE core_setup_code SET code_hash = $1, code_sealed = $2, failures = 0 WHERE singleton = 1`, hash[:], sealed); err != nil {
		return err
	}
	// Print under the row lock so concurrent rotations keep log order. Commit
	// even if the log sink fails: a retired code must never become active again.
	logErr := printSetupCode(out, code, help)
	if err := tx.Commit(); err != nil {
		return err
	}
	return logErr
}

func rotateSetupCode(ctx context.Context, pool *sql.DB, out io.Writer, help bool, key []byte) error {
	tx, _, _, complete, err := lockSetupCode(ctx, pool)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if complete {
		if err := finishSetupCode(ctx, tx); err != nil {
			return err
		}
		return errSetupComplete
	}
	return replaceSetupCode(ctx, tx, out, help, key)
}

// RegenerateSetupCode is core setup-code. It uses the running core's database,
// starts no workers and prints only the code line. Migrations run at core startup.
func RegenerateSetupCode(ctx context.Context, dsn string, key []byte, out io.Writer) error {
	pool, err := db.OpenPostgres(dsn, "core")
	if err != nil {
		return err
	}
	defer pool.Close()
	key, err = fieldkey.Resolve(ctx, pool, key)
	if err != nil {
		return fmt.Errorf("core: field key: %w", err)
	}
	return rotateSetupCode(ctx, pool, out, false, key)
}

// setupWithCode is shared by the HTML and JSON routes. No identity, settings or
// audit write is reached before the constant-time check succeeds.
func (a *App) setupWithCode(r *http.Request, body setupBody) (identity.Enrollment, error) {
	const setupGuessLimit = 5
	ctx := r.Context()
	tx, hash, failures, complete, err := lockSetupCode(ctx, a.Pool)
	if err != nil {
		return identity.Enrollment{}, err
	}
	defer tx.Rollback()
	if complete {
		if err := finishSetupCode(ctx, tx); err != nil {
			return identity.Enrollment{}, err
		}
		return identity.Enrollment{}, errSetupComplete
	}
	if !matchesSetupCode(hash, body.SetupCode) {
		setupLogMu.Lock()
		_, logErr := fmt.Fprintf(a.setupLog, "Setup code refused for client %q.\n", r.RemoteAddr)
		setupLogMu.Unlock()
		failures++
		if failures >= setupGuessLimit {
			err = replaceSetupCode(ctx, tx, a.setupLog, true, a.setupKey)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE core_setup_code SET failures = $1 WHERE singleton = 1`, failures)
			if err == nil {
				err = tx.Commit()
			}
		}
		if err != nil {
			return identity.Enrollment{}, err
		}
		if logErr != nil {
			return identity.Enrollment{}, logErr
		}
		return identity.Enrollment{}, errSetupCodeInvalid
	}
	enroll, err := a.Identity.Setup(ctx, body.input())
	if err != nil {
		return identity.Enrollment{}, err
	}
	if err := finishSetupCode(ctx, tx); err != nil {
		return identity.Enrollment{}, err
	}
	return enroll, nil
}

func (a *App) startSetupCode(ctx context.Context, out io.Writer) error {
	if out == nil {
		out = log.Writer()
	}
	a.setupLog = out
	err := rotateSetupCode(ctx, a.Pool, out, true, a.setupKey)
	if errors.Is(err, errSetupComplete) {
		return nil
	}
	return err
}

// The retrievable copy is sealed with the installed field key. Only host commands
// read it; guesses continue to use the constant-time digest comparison above.
func setupCipher(key []byte) (cipher.AEAD, error) {
	if len(key) != sha256.Size {
		return nil, errors.New("setup-link: encryption key must be 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func sealSetupCode(key []byte, code string) ([]byte, error) {
	aead, err := setupCipher(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return aead.Seal(nonce, nonce, []byte(code), []byte("core_setup_code")), nil
}

// PrintSetupLink retrieves the current code under the same lock as rotation and
// setup. Hash-only rows from an older release get one new, retrievable code.
// It opens no core workers and writes no request or audit log.
func PrintSetupLink(ctx context.Context, dsn string, key []byte, domain string, out io.Writer) error {
	pool, err := db.OpenPostgres(dsn, "core")
	if err != nil {
		return err
	}
	defer pool.Close()
	key, err = fieldkey.Resolve(ctx, pool, key)
	if err != nil {
		return fmt.Errorf("core: field key: %w", err)
	}
	tx, hash, _, complete, err := lockSetupCode(ctx, pool)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if complete {
		if err := finishSetupCode(ctx, tx); err != nil {
			return err
		}
		return errSetupComplete
	}
	var sealed []byte
	if err := tx.QueryRowContext(ctx, `SELECT code_sealed FROM core_setup_code WHERE singleton = 1`).Scan(&sealed); err != nil {
		return err
	}
	var code string
	if len(sealed) == 0 {
		var line strings.Builder
		if err := replaceSetupCode(ctx, tx, &line, false, key); err != nil {
			return err
		}
		code = strings.TrimSpace(strings.TrimPrefix(line.String(), setupCodePrefix))
	} else {
		aead, err := setupCipher(key)
		if err != nil {
			return err
		}
		if len(sealed) < aead.NonceSize() {
			return errors.New("setup-link: sealed code is truncated")
		}
		plain, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], []byte("core_setup_code"))
		if err != nil {
			return errors.New("setup-link: cannot open the current code")
		}
		code = string(plain)
		if !matchesSetupCode(hash, code) {
			return errors.New("setup-link: stored code does not match")
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	if host, port, err := net.SplitHostPort(domain); err == nil {
		if ip := net.ParseIP(host); ip != nil && strings.Contains(host, ":") {
			domain = net.JoinHostPort(host, port)
		}
	} else if net.ParseIP(domain) != nil && strings.Contains(domain, ":") {
		domain = "[" + domain + "]"
	}
	address := url.URL{Scheme: "https", Host: domain, Path: "/setup", RawQuery: url.Values{"code": {code}}.Encode()}
	_, err = fmt.Fprintln(out, address.String())
	return err
}
