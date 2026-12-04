package marketplace

import (
	_ "embed"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// The release copy lives at deploy/release/module-key.pub. Go cannot embed outside
// this package; TestBuiltInKeyMatchesRelease keeps this copy byte-identical.
//
//go:embed module-key.pub
var builtInKeyPEM string

const builtInKeyName = "Chariton Media (built in)"

// A stable UUIDv7 lets the existing key API address this virtual, read-only row.
const builtInKeyID domain.ID = "019b76da-a800-7000-8000-000000000002"

func releaseKey() TrustedKey {
	pub, err := ParsePublicKeyPEM(builtInKeyPEM)
	if err != nil {
		panic("marketplace: invalid built-in module public key")
	}
	return TrustedKey{KeyID: KeyID(pub), Public: pub, Source: "builtin", Author: builtInKeyName}
}

func (s *Service) builtInLocalKey() LocalKey {
	at, _ := domain.SystemUserID.Time()
	return LocalKey{
		Meta: domain.Meta{ID: builtInKeyID, CreatedAt: at, UpdatedAt: at, CreatedBy: domain.SystemUserID},
		Name: builtInKeyName, KeyID: s.builtIn.KeyID, PublicKeyPEM: PublicKeyPEM(s.builtIn.Public),
	}
}

func builtInKeyReadOnly() error {
	return domain.Forbidden("Chariton Media (built in) is a built-in signing key and cannot be changed or deleted")
}
