package bootstrap

import (
	"crypto/rand"
	"encoding/hex"
)

// RandomSecret generates the same 24 random bytes encoded as hex as rand 24 in
// deploy/bootstrap/bootstrap-secrets.sh (database passwords and supervisor token).
func RandomSecret() (string, error) {
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}
