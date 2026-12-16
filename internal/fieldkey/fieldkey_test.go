package fieldkey

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func TestWrapOpensOnlyWithTheInstallationKey(t *testing.T) {
	installed := bytes.Repeat([]byte{1}, Size)
	firm := bytes.Repeat([]byte{2}, Size)
	wrapped, err := Wrap(installed, firm)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(wrapped, base64.StdEncoding.EncodeToString(firm)) {
		t.Fatal("wrapped value holds the key in plain form")
	}
	got, err := Unwrap(installed, wrapped)
	if err != nil || !bytes.Equal(got, firm) {
		t.Fatalf("unwrap %x %v", got, err)
	}
	if _, err := Unwrap(bytes.Repeat([]byte{3}, Size), wrapped); !errors.Is(err, ErrForeign) {
		t.Fatalf("another installation key: %v", err)
	}
	if _, err := Unwrap(installed, "enc:v1:"+strings.TrimPrefix(wrapped, prefix)); !errors.Is(err, ErrForeign) {
		t.Fatalf("wrong prefix: %v", err)
	}
	if _, err := Wrap(installed, firm[:16]); err == nil {
		t.Fatal("a short field key was wrapped")
	}
}

// A module secret sealed as internal/modules seals it opens with the same field key,
// and with no other; the error names no part of the value.
func TestOpenModuleSecret(t *testing.T) {
	key := bytes.Repeat([]byte{4}, Size)
	block, err := aes.NewCipher(derive(key, "togavsu-modules:seal"))
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := bytes.Repeat([]byte{5}, aead.NonceSize())
	stored := "v1:" + base64.StdEncoding.EncodeToString(aead.Seal(nonce, nonce, []byte("module-password"), nil))
	if got, err := OpenModuleSecret(key, stored); err != nil || got != "module-password" {
		t.Fatalf("open %q %v", got, err)
	}
	if !OpensModuleSecret(key, stored) {
		t.Fatal("the probe doesn't open it")
	}
	for _, tc := range []struct {
		name   string
		key    []byte
		stored string
	}{
		{"another key", bytes.Repeat([]byte{6}, Size), stored},
		{"a short key", key[:16], stored},
		{"no prefix", key, strings.TrimPrefix(stored, "v1:")},
		{"not base64", key, "v1:%%%"},
		{"short", key, "v1:" + base64.StdEncoding.EncodeToString([]byte("x"))},
	} {
		got, err := OpenModuleSecret(tc.key, tc.stored)
		if err == nil || got != "" || strings.Contains(err.Error(), "module-password") {
			t.Fatalf("%s: %q %v", tc.name, got, err)
		}
	}
}
