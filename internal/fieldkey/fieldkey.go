// Package fieldkey resolves the field key: the AES-256 key that seals a firm's
// sensitive fields (secret settings such as the SMTP password and AI provider keys,
// storage backend credentials, module secrets, two-factor secrets, sealed client
// identifiers, encrypted file bytes).
//
// The installation key in /appsecrets/field_key is that key for a firm that was set up
// on this computer. A firm restored from another computer keeps its own key: the backup
// carries it sealed with the backup passphrase, and the supervisor stores it in the
// restored database's core_field_key row, sealed with this installation's key. The row
// is useless without the installation key, so the database alone still opens nothing.
package fieldkey

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// Table is the core table that holds the restored field key; one row at most.
const Table = "core_field_key"

const prefix = "fieldkey:v1:"

// Size is the key length in bytes: AES-256.
const Size = sha256.Size

var additional = []byte("togavsu/field-key/v1")

// ErrForeign means the database carries a field key sealed for another installation
// key, so this installation cannot open the firm's sealed fields.
var ErrForeign = errors.New("fieldkey: the database's field key is sealed for another installation key")

// Wrap seals key with the installation key.
func Wrap(installed, key []byte) (string, error) {
	if len(key) != Size {
		return "", errors.New("fieldkey: the field key must be 32 bytes")
	}
	aead, err := newAEAD(installed)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return prefix + base64.StdEncoding.EncodeToString(aead.Seal(nonce, nonce, key, additional)), nil
}

// Unwrap opens a value Wrap made with the same installation key.
func Unwrap(installed []byte, wrapped string) ([]byte, error) {
	body, ok := strings.CutPrefix(strings.TrimSpace(wrapped), prefix)
	if !ok {
		return nil, ErrForeign
	}
	raw, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		return nil, ErrForeign
	}
	aead, err := newAEAD(installed)
	if err != nil {
		return nil, err
	}
	if len(raw) < aead.NonceSize()+aead.Overhead() {
		return nil, ErrForeign
	}
	key, err := aead.Open(nil, raw[:aead.NonceSize()], raw[aead.NonceSize():], additional)
	if err != nil || len(key) != Size {
		return nil, ErrForeign
	}
	return key, nil
}

func newAEAD(installed []byte) (cipher.AEAD, error) {
	if len(installed) != Size {
		return nil, errors.New("fieldkey: the installation key must be 32 bytes")
	}
	block, err := aes.NewCipher(installed)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Querier is the one method Resolve needs; *sql.DB and *sql.Tx have it.
type Querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Resolve returns the field key for the database q reaches (core schema on the search
// path): the installation key, unless the database carries a restored key, which must
// open with the installation key. A key that does not open is ErrForeign; the caller
// must not fall back to the installation key, or new values would be sealed with a key
// that is not the firm's.
func Resolve(ctx context.Context, q Querier, installed []byte) ([]byte, error) {
	if len(installed) != Size {
		return nil, errors.New("fieldkey: the installation key must be 32 bytes")
	}
	var wrapped string
	err := q.QueryRowContext(ctx, `SELECT wrapped FROM `+Table+` WHERE singleton = 1`).Scan(&wrapped)
	if errors.Is(err, sql.ErrNoRows) {
		return append([]byte(nil), installed...), nil
	}
	if err != nil {
		return nil, fmt.Errorf("fieldkey: read %s: %w", Table, err)
	}
	return Unwrap(installed, wrapped)
}
