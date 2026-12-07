package files

import (
	"bytes"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/fieldkey"
	"github.com/CharitonMedia/togavsu/internal/storage"
)

// The supervisor names storage backends a restore cannot open with fieldkey's
// probe, so the probe must follow this package's seal.
func TestSealedBackendSettingsPassTheFieldKeyProbe(t *testing.T) {
	key := bytes.Repeat([]byte{0x61}, 32)
	stored, err := (&Service{configKey: derive(key, "togavsu/storage/settings")}).sealSettings(storage.Settings{SecretKey: "synthetic-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if !fieldkey.OpensStorageSettings(key, stored) || fieldkey.OpensStorageSettings(bytes.Repeat([]byte{0x62}, 32), stored) {
		t.Fatal("fieldkey.OpensStorageSettings does not follow the storage settings seal")
	}
}
