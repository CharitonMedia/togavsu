package inference

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

const catalogPrefix = "pasu.private.inference.catalog."

type savedCatalog struct {
	Revision uint64
	Models   map[string]bool
	Complete bool
}

func readCatalog(ctx context.Context, rows settings.Store, id string) (savedCatalog, error) {
	raw, found, err := confidential(ctx, rows, catalogPrefix+id)
	if err != nil || !found {
		return savedCatalog{}, err
	}
	var foundCatalog savedCatalog
	if json.Unmarshal([]byte(raw), &foundCatalog) != nil || len(foundCatalog.Models) > domain.PasuInferenceCatalogMaxModels {
		return savedCatalog{}, ErrConfig
	}
	return foundCatalog, nil
}

// RememberCatalog records successful metadata independently of route approvals.
// The caller is responsible for live authorization in the existing transaction.
func (s *Store) RememberCatalog(ctx context.Context, actor domain.Principal, c Connection, ids []string, complete bool) (bool, error) {
	if len(ids) > domain.PasuInferenceCatalogMaxModels {
		return false, ErrProvider
	}
	changed := false
	err := s.rows.Transact(ctx, func(rows settings.Store) error {
		past, err := readCatalog(ctx, rows, c.ID)
		if err != nil {
			return err
		}
		original := past
		if past.Revision != c.Revision || complete {
			past = savedCatalog{Revision: c.Revision, Complete: complete}
		} else {
			past.Models = maps.Clone(past.Models)
		}
		if past.Models == nil {
			past.Models = make(map[string]bool, len(ids))
		}
		for _, model := range ids {
			if !ValidModelID(model) {
				return ErrProvider
			}
			past.Models[model] = true
		}
		if len(past.Models) > domain.PasuInferenceCatalogMaxModels {
			return ErrProvider
		}
		if original.Revision == past.Revision && original.Complete == past.Complete && maps.Equal(original.Models, past.Models) {
			return nil
		}
		raw, err := json.Marshal(past)
		if err != nil {
			return err
		}
		at := s.now()
		if err := rows.Put(ctx, catalogPrefix+c.ID, string(raw), at, actor.UserID); err != nil {
			return err
		}
		logger, ok := rows.(settings.ChangeLogger)
		if !ok {
			return ErrConfig
		}
		summary := func(v savedCatalog) string {
			metadata, _ := json.Marshal(map[string]any{"connection_revision": v.Revision, "models": len(v.Models), "complete": v.Complete})
			return string(metadata)
		}
		role := domain.RoleStaff
		if actor.HasRole(domain.RoleAdmin) {
			role = domain.RoleAdmin
		} else if actor.HasRole(domain.RoleAttorney) {
			role = domain.RoleAttorney
		}
		if err := logger.LogChange(ctx, settings.Change{Key: catalogPrefix + c.ID, Actor: actor.UserID, Role: string(role),
			Source: actor.Source, TokenID: actor.TokenID, At: at, Old: summary(original), New: summary(past)}); err != nil {
			return err
		}
		changed = true
		return nil
	})
	return changed, err
}

func (s *Store) CatalogAvailability(ctx context.Context, key Key) (ModelAvailability, error) {
	items, err := s.CatalogAvailabilities(ctx, []Key{key})
	if err != nil {
		return ModelUnknown, err
	}
	return items[key], nil
}

// CatalogAvailabilities reads one coherent inventory per connection per view.
func (s *Store) CatalogAvailabilities(ctx context.Context, keys []Key) (map[Key]ModelAvailability, error) {
	out := make(map[Key]ModelAvailability, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	if len(keys) > 1 {
		keys = slices.Clone(keys)
		slices.SortFunc(keys, func(a, b Key) int { return strings.Compare(a.ConnectionID, b.ConnectionID) })
	}
	cache := make(map[string]savedCatalog)
	err := s.rows.Transact(ctx, func(rows settings.Store) error {
		for _, key := range keys {
			c, found := cache[key.ConnectionID]
			if !found {
				var err error
				c, err = readCatalog(ctx, rows, key.ConnectionID)
				if err != nil {
					return err
				}
				cache[key.ConnectionID] = c
			}
			status := ModelUnknown
			if c.Revision == key.ConnectionRevision {
				if c.Models[key.Model] {
					status = ModelAvailable
				} else if c.Complete {
					status = ModelUnavailable
				}
			}
			out[key] = status
		}
		return nil
	})
	return out, err
}
