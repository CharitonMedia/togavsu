package modules

import (
	"bytes"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/fieldkey"
)

// The supervisor names modules whose secrets a restore cannot open with
// fieldkey's probe, so the probe must follow this package's seal.
func TestSealedModuleSecretPassesTheFieldKeyProbe(t *testing.T) {
	key := bytes.Repeat([]byte{0x71}, 32)
	stored, err := (&Service{d: Deps{Key: key}}).seal("synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	if !fieldkey.OpensModuleSecret(key, stored) || fieldkey.OpensModuleSecret(bytes.Repeat([]byte{0x72}, 32), stored) {
		t.Fatal("fieldkey.OpensModuleSecret does not follow the module secret seal")
	}
}
