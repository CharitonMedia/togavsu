package fieldkey

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
)

// The probes below report whether a stored value opens with a field key, without
// returning what it holds. The supervisor uses them after a restore to name what an
// archive without its field key left unreadable; it cannot import the packages that
// own each seal, so each probe follows that package's format, and each package's own
// test checks that its sealed output passes the probe.

// OpensSealed reports whether stored, an "enc:v1:" value, opens with key: secret
// settings (internal/settings), two-factor secrets (internal/identity) and client
// identifiers (internal/practice) share this seal.
func OpensSealed(key []byte, stored string) bool {
	body, ok := strings.CutPrefix(stored, "enc:v1:")
	return ok && opens(key, body, nil)
}

// OpensModuleSecret reports whether stored, a module secret ("v1:"), opens with the
// key internal/modules derives from key.
func OpensModuleSecret(key []byte, stored string) bool {
	body, ok := strings.CutPrefix(stored, "v1:")
	return ok && opens(derive(key, "togavsu-modules:seal"), body, nil)
}

// OpensStorageSettings reports whether stored, a storage backend's sealed connection
// settings ("v1:"), opens with the key internal/files derives from key.
func OpensStorageSettings(key []byte, stored string) bool {
	body, ok := strings.CutPrefix(stored, "v1:")
	return ok && opens(derive(key, "togavsu/storage/settings"), body, []byte("storage_backends.settings"))
}

// OpenModuleSecret returns what stored, a module secret ("v1:"), holds, opened with the
// key internal/modules derives from key. The supervisor needs a module's database
// password to sign in as the module while it brings back that module's records; it
// keeps the value only for that sign-in. An error says only that the value didn't open.
func OpenModuleSecret(key []byte, stored string) (string, error) {
	body, ok := strings.CutPrefix(stored, "v1:")
	if !ok {
		return "", errors.New("fieldkey: module secret has no version prefix")
	}
	sub := derive(key, "togavsu-modules:seal")
	if sub == nil {
		return "", errors.New("fieldkey: field key has the wrong length")
	}
	raw, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		return "", errors.New("fieldkey: module secret is not base64")
	}
	block, err := aes.NewCipher(sub)
	if err != nil {
		return "", err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(raw) < aead.NonceSize() {
		return "", errors.New("fieldkey: module secret is short")
	}
	out, err := aead.Open(nil, raw[:aead.NonceSize()], raw[aead.NonceSize():], nil)
	if err != nil {
		return "", errors.New("fieldkey: module secret doesn't open with this field key")
	}
	return string(out), nil
}

func derive(key []byte, label string) []byte {
	if len(key) != Size {
		return nil
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte(label))
	return m.Sum(nil)
}

func opens(key []byte, body string, ad []byte) bool {
	if len(key) != Size {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		return false
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return false
	}
	aead, err := cipher.NewGCM(block)
	if err != nil || len(raw) < aead.NonceSize() {
		return false
	}
	_, err = aead.Open(nil, raw[:aead.NonceSize()], raw[aead.NonceSize():], ad)
	return err == nil
}
