package inference

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

const registryRow = "pasu.private.inference.registry"
const credentialPrefix = "pasu.private.inference.credential."
const harnessRow = "pasu.private.inference.harness"
const sealedPrefix = "enc:v1:"

var ErrStale = errors.New("inference registry changed; reload before saving")

// Store uses native sealed settings rows outside the public settings catalog.
// Only this service owns these keys; generic settings listing, editing and
// reset do not resolve them.
type Store struct {
	rows *settings.SealingStore
	now  func() time.Time
}

func NewStore(rows settings.Store, key []byte, now func() time.Time) (*Store, error) {
	if now == nil {
		return nil, ErrConfig
	}
	sealed, err := settings.NewSealingStore(rows, key, func(k string) bool {
		return k == registryRow || k == harnessRow || strings.HasPrefix(k, harnessRow+"_") || strings.HasPrefix(k, credentialPrefix) || strings.HasPrefix(k, catalogPrefix)
	})
	if err != nil {
		return nil, err
	}
	return &Store{rows: sealed, now: now}, nil
}

func credentialRef(c Connection) string {
	return c.ID + "." + fmt.Sprint(c.Revision)
}

func confidential(ctx context.Context, rows settings.Store, key string) (string, bool, error) {
	sealed, ok := rows.(*settings.SealingStore)
	if !ok {
		return "", false, ErrConfig
	}
	raw, found, err := sealed.Raw(ctx, key)
	if err != nil || !found {
		return "", found, err
	}
	// Do not use the older native setting compatibility for unsealed data.
	if !strings.HasPrefix(raw, sealedPrefix) {
		return "", false, ErrConfig
	}
	return rows.Get(ctx, key)
}

func readRegistry(ctx context.Context, tx settings.Store) (Registry, error) {
	raw, found, err := confidential(ctx, tx, registryRow)
	if err != nil {
		return Registry{}, err
	}
	if !found {
		return Registry{Revision: domain.PasuEmptyRegistryRevision}, nil
	}
	var r Registry
	if json.Unmarshal([]byte(raw), &r) != nil || r.Validate() != nil {
		return Registry{}, ErrConfig
	}
	return r, nil
}

func (s *Store) Current(ctx context.Context) (Registry, error) {
	var r Registry
	err := s.rows.Transact(ctx, func(tx settings.Store) error {
		var err error
		r, err = readRegistry(ctx, tx)
		return err
	})
	return r, err
}

func validCredential(v string) bool {
	return v != "" && len(v) <= domain.PasuInferenceCredentialMaxBytes && strings.IndexFunc(v, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) == -1
}

// Change replaces one registry revision atomically with its exact connection
// credentials, never carrying an old credential into a changed route. Supply
// a fresh credential for each new credential reference. Remove current
// access by disconnecting the connection; keep its inactive identity.
func (s *Store) Change(ctx context.Context, p domain.Principal, expected uint64, next Registry, credentials map[string]string) error {
	if p.UserID.IsZero() || !p.HasRole(domain.RoleAdmin) {
		return ErrDenied
	}
	return s.rows.Transact(ctx, func(tx settings.Store) error {
		old, err := readRegistry(ctx, tx)
		if err != nil {
			return err
		}
		if old.Revision != expected {
			return ErrStale
		}
		if err := ValidateChange(p, old, next); err != nil {
			return err
		}

		oldByID := map[string]Connection{}
		for _, c := range old.Connections {
			oldByID[c.ID] = c
		}
		keep := map[string]Connection{}
		writes := map[string]string{}
		for _, c := range next.Connections {
			keep[c.ID] = c
			if !c.Enabled && c.CredentialRef != "" {
				return ErrConfig
			}
			if c.CredentialRef == "" {
				continue
			}
			if c.CredentialRef != credentialRef(c) {
				return ErrConfig
			}
			if oldByID[c.ID].CredentialRef == c.CredentialRef {
				continue
			}
			v := credentials[c.CredentialRef]
			if !validCredential(v) {
				return ErrConfig
			}
			writes[c.CredentialRef] = v
		}
		if len(writes) != len(credentials) {
			return ErrConfig
		}
		now := s.now()
		for _, c := range old.Connections {
			current, exists := keep[c.ID]
			if !exists {
				return ErrConfig
			} // no reuse of old connection IDs
			if c.CredentialRef != "" && current.CredentialRef != c.CredentialRef {
				if err := tx.Delete(ctx, credentialPrefix+c.CredentialRef); err != nil {
					return err
				}
			}
		}
		for ref, v := range writes {
			if err := tx.Put(ctx, credentialPrefix+ref, v, now, p.UserID); err != nil {
				return err
			}
		}
		raw, err := json.Marshal(next)
		if err != nil {
			return ErrConfig
		}
		if err := tx.Put(ctx, registryRow, string(raw), now, p.UserID); err != nil {
			return err
		}
		logger, ok := tx.(settings.ChangeLogger)
		if !ok {
			return ErrConfig
		}
		return logPolicyChange(ctx, logger, settings.Change{
			Key:   registryRow,
			Actor: p.UserID, Role: string(domain.RoleAdmin), Source: p.Source, TokenID: p.TokenID, ModuleID: p.ModuleID, At: now,
		}, old, next)
	})
}

// WithCredential reads the current approved connection revision and opens its
// credential inside the same DB transaction. Only the internal transport
// may supply use, and it must not retain the credential. The callback owns
// only local request preparation, not network IO under a registry lock.
func (s *Store) WithCredential(ctx context.Context, d Dispatch, use func(string) error) error {
	if use == nil {
		return ErrConfig
	}
	return s.rows.Transact(ctx, func(tx settings.Store) error {
		r, err := readRegistry(ctx, tx)
		if err != nil {
			return err
		}
		k := Key{ConnectionID: d.Connection.ID, ConnectionRevision: d.Connection.Revision, Model: d.Model, Operation: d.Operation}
		current, rec, err := r.Evaluate(k, d.Class, s.now())
		if err != nil || current != d.Connection || rec != d.Receipt {
			return ErrDenied
		}
		secret := ""
		if current.CredentialRef != "" {
			v, ok, err := confidential(ctx, tx, credentialPrefix+current.CredentialRef)
			if err != nil {
				return err
			}
			if !ok || !validCredential(v) {
				return ErrDenied
			}
			secret = v
		}
		if err := use(secret); err != nil {
			return err
		}
		// The prepare callback can wait on live scope; reject evidence
		// that expired while waiting, before releasing the registry lock.
		current, rec, err = r.Evaluate(k, d.Class, s.now())
		if err != nil || current != d.Connection || rec != d.Receipt {
			return ErrDenied
		}
		return nil
	})
}

// CredentialReference computes a canonical secret row reference for an enabled
// connection revision; it is metadata, not an API key.
func CredentialReference(c Connection) string { return credentialRef(c) }

// CheckConnection prepares an administrator's model discovery request. It
// intentionally does not require evidence or a model approval: discovery has
// no matter content and cannot alter route policy.
func (s *Store) CheckConnection(ctx context.Context, actor domain.Principal, id string, revision uint64, prepare func(Connection, string) error) error {
	if actor.UserID.IsZero() || !actor.HasRole(domain.RoleAdmin) || prepare == nil {
		return ErrDenied
	}
	return s.rows.Transact(ctx, func(tx settings.Store) error {
		r, err := readRegistry(ctx, tx)
		if err != nil {
			return err
		}
		for _, c := range r.Connections {
			if c.ID != id || c.Revision != revision || !c.Enabled {
				continue
			}
			key := ""
			if c.CredentialRef != "" {
				var ok bool
				key, ok, err = confidential(ctx, tx, credentialPrefix+c.CredentialRef)
				if err != nil {
					return err
				}
				if !ok || !validCredential(key) {
					return ErrDenied
				}
			}
			return prepare(c, key)
		}
		return ErrDenied
	})
}

// HarnessAccounts reads the sealed sign-ins that a harness program holds. mark is empty for
// the first account of every service, and "_2" for the second.
func (s *Store) HarnessAccounts(ctx context.Context, mark string) ([]byte, error) {
	var raw string
	err := s.rows.Transact(ctx, func(tx settings.Store) error {
		var err error
		raw, _, err = confidential(ctx, tx, harnessRow+mark)
		return err
	})
	return []byte(raw), err
}

// SaveHarnessAccounts seals them again after a sign-in, a renewal or a sign-out.
func (s *Store) SaveHarnessAccounts(ctx context.Context, mark string, value []byte) error {
	return s.rows.Transact(ctx, func(tx settings.Store) error {
		if len(value) == 0 {
			return tx.Delete(ctx, harnessRow+mark)
		}
		return tx.Put(ctx, harnessRow+mark, string(value), s.now(), domain.SystemUserID)
	})
}

// Credential opens the key of an enabled connection for a check that carries no question.
func (s *Store) Credential(ctx context.Context, c Connection, use func(string)) error {
	return s.rows.Transact(ctx, func(tx settings.Store) error {
		r, err := readRegistry(ctx, tx)
		if err != nil {
			return err
		}
		for _, current := range r.Connections {
			if current != c || !c.Enabled {
				continue
			}
			if c.CredentialRef == "" {
				use("")
				return nil
			}
			key, ok, err := confidential(ctx, tx, credentialPrefix+c.CredentialRef)
			if err != nil {
				return err
			}
			if !ok || !validCredential(key) {
				return ErrDenied
			}
			use(key)
			return nil
		}
		return ErrDenied
	})
}
