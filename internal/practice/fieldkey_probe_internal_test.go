package practice

import (
	"bytes"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/fieldkey"
)

// The supervisor counts client records a restore cannot open with fieldkey's
// probe, so the probe must follow this package's seal.
func TestSealedIdentifierPassesTheFieldKeyProbe(t *testing.T) {
	key := bytes.Repeat([]byte{0x51}, 32)
	stored, err := sealIdentifier(key, "000-00-0000")
	if err != nil {
		t.Fatal(err)
	}
	if !fieldkey.OpensSealed(key, stored) || fieldkey.OpensSealed(bytes.Repeat([]byte{0x52}, 32), stored) {
		t.Fatal("fieldkey.OpensSealed does not follow the practice seal")
	}
}
