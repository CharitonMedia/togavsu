package marketplace

import (
	"context"
	_ "embed"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// The release copy lives at deploy/release/module-key.pub. Go cannot embed outside
// this package; TestBuiltInKeyMatchesRelease keeps this copy byte-identical.
//
//go:embed module-key.pub
var builtInKeyPEM string

const builtInKeyName = "Chariton Media (built in)"

// A stable UUIDv7 lets the existing key API address this virtual row with persisted trust state.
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
		Meta:    domain.Meta{ID: builtInKeyID, CreatedAt: at, UpdatedAt: at, CreatedBy: domain.SystemUserID},
		BuiltIn: true, Name: builtInKeyName, KeyID: s.builtIn.KeyID, PublicKeyPEM: PublicKeyPEM(s.builtIn.Public),
	}
}

func builtInKeyReadOnly() error {
	return domain.Forbidden("Chariton Media (built in) is a built-in signing key and cannot be edited")
}

// The migration adds the choice to the marketplace singleton once. Checks and
// upgrades leave the choice alone.
func (s *Service) builtInRemoved(ctx context.Context) (bool, error) {
	var removed bool
	err := audit.Conn(ctx, s.d.DB).QueryRowContext(ctx, `SELECT builtin_key_removed FROM marketplace_checks WHERE id = 1`).Scan(&removed)
	return removed, err
}

// setBuiltInRemoved changes trust and appends its audit record in the same transaction.
// The conditional update serializes concurrent changes and makes repeats harmless.
func (s *Service) setBuiltInRemoved(ctx context.Context, p domain.Principal, removed bool) (LocalKey, error) {
	k := s.builtInLocalKey()
	k.Removed = removed
	err := s.d.Audit.Atomic(ctx, func(ctx context.Context) error {
		res, err := audit.Conn(ctx, s.d.DB).ExecContext(ctx, `UPDATE marketplace_checks SET builtin_key_removed = $1 WHERE id = 1 AND builtin_key_removed <> $1`, removed)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == int64(0) {
			return nil
		}
		old, next := "", k.KeyID
		action, summary := "signing_key.restored", "Built-in signing key restored: "+k.Name
		if removed {
			old, next = next, old
			action, summary = "signing_key.removed", "Built-in signing key removed: "+k.Name
		}
		if err := s.record(ctx, p, keyEntity, k.ID, "key_id", old, next); err != nil {
			return err
		}
		return s.keyEvent(ctx, p, action, k.ID, summary)
	})
	return k, err
}

// RestoreKey restores the fixed built-in key; local keys are added with CreateKey.
func (s *Service) RestoreKey(ctx context.Context, p domain.Principal, id domain.ID) (LocalKey, error) {
	if err := admin(p); err != nil {
		return LocalKey{}, err
	}
	if id != builtInKeyID {
		return LocalKey{}, domain.NotFound("built-in signing key")
	}
	return s.setBuiltInRemoved(ctx, p, false)
}
