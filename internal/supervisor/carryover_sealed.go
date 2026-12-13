package supervisor

import (
	"regexp"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/fieldkey"
)

// carrySealedPattern finds the values sealed with the firm's field key inside a
// practice record's JSON body, as unopenedSecrets does after a restore.
var carrySealedPattern = regexp.MustCompile(`enc:v1:[A-Za-z0-9+/=]+`)

// carrySealedColumns are the columns that hold values sealed with the field key, the
// same stores unopenedSecrets checks after a restore, with the test for each value.
var carrySealedColumns = map[string]struct {
	column string
	opens  func(key []byte, value string) (sealed, opens bool)
}{
	"core.settings": {"value", func(key []byte, v string) (bool, bool) {
		return strings.HasPrefix(v, "enc:v1:"), fieldkey.OpensSealed(key, v)
	}},
	"core.storage_backends": {"settings_ciphertext", func(key []byte, v string) (bool, bool) {
		return v != "", fieldkey.OpensStorageSettings(key, v)
	}},
	"core.module_secrets": {"value", func(key []byte, v string) (bool, bool) {
		return v != "", fieldkey.OpensModuleSecret(key, v)
	}},
	"core.module_settings": {"value", func(key []byte, v string) (bool, bool) {
		return strings.HasPrefix(v, "v1:"), fieldkey.OpensModuleSecret(key, v)
	}},
	"core.totp_secrets": {"ciphertext", func(key []byte, v string) (bool, bool) {
		return strings.HasPrefix(v, "enc:v1:"), fieldkey.OpensSealed(key, v)
	}},
	"core.practice_records": {"body", func(key []byte, v string) (bool, bool) {
		found := carrySealedPattern.FindAllString(v, -1)
		for _, s := range found {
			if !fieldkey.OpensSealed(key, s) {
				return true, false
			}
		}
		return len(found) > 0, true
	}},
}

// carrySealed reports whether it's table can hold sealed values and it writes a row.
func carrySealed(it CarryItem) bool {
	_, ok := carrySealedColumns[it.Table]
	return ok && it.Op != CarryDeleted
}

// carrySealedClosed reports whether it's saved row holds a sealed value that doesn't
// open with key, the field key the running core uses. A restore can bring back an
// archive's field key in place of the one staff sealed with; written back as it is,
// such a value is ciphertext the core can't open.
func carrySealedClosed(it CarryItem, key []byte) bool {
	s, ok := carrySealedColumns[it.Table]
	if !ok || it.Op == CarryDeleted {
		return false
	}
	for i, c := range it.SavedColumns {
		if c != s.column || i >= len(it.Saved) || it.Saved[i] == CarryNull {
			continue
		}
		if sealed, opens := s.opens(key, it.Saved[i]); sealed && !opens {
			return true
		}
	}
	return false
}
