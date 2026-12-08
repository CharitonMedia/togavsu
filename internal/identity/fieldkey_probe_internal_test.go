package identity

import (
	"bytes"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/fieldkey"
)

// The supervisor counts two-factor enrollments a restore cannot open with
// fieldkey's probe, so the probe must follow this package's seal.
func TestSealedTOTPPassesTheFieldKeyProbe(t *testing.T) {
	key := bytes.Repeat([]byte{0x41}, 32)
	stored, err := sealTOTP(key, bytes.Repeat([]byte{7}, 20), 1, false)
	if err != nil {
		t.Fatal(err)
	}
	if !fieldkey.OpensSealed(key, stored) || fieldkey.OpensSealed(bytes.Repeat([]byte{0x42}, 32), stored) {
		t.Fatal("fieldkey.OpensSealed does not follow the identity seal")
	}
}
