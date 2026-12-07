package settings

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/fieldkey"
)

// The supervisor names secret settings a restore cannot open with fieldkey's probe,
// so the probe must follow this package's seal.
func TestSealedSettingPassesTheFieldKeyProbe(t *testing.T) {
	key := bytes.Repeat([]byte{0x31}, 32)
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := (&SealingStore{aead: aead}).seal("synthetic-smtp-password")
	if err != nil {
		t.Fatal(err)
	}
	if !fieldkey.OpensSealed(key, stored) || fieldkey.OpensSealed(bytes.Repeat([]byte{0x32}, 32), stored) {
		t.Fatal("fieldkey.OpensSealed does not follow the settings seal")
	}
}
