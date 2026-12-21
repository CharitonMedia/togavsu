package inference

import (
	"context"
	"encoding/json"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

const catalogPrefix = "pasu.private.inference.catalog."
const maxCatalogModels = 4096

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
	if json.Unmarshal([]byte(raw), &foundCatalog) != nil || len(foundCatalog.Models) > maxCatalogModels {
		return savedCatalog{}, ErrConfig
	}
	return foundCatalog, nil
}

// RememberCatalog records successful metadata independently of route approvals.
// The caller is responsible for live authorization in the existing transaction.
func (s *Store) RememberCatalog(ctx context.Context, actor domain.ID, c Connection, ids []string, complete bool) error {
	if len(ids) > maxCatalogModels {
		return ErrProvider
	}
	return s.rows.Transact(ctx, func(rows settings.Store) error {
		past, err := readCatalog(ctx, rows, c.ID)
		if err != nil {
			return err
		}
		if past.Revision != c.Revision || complete {
			past = savedCatalog{Revision: c.Revision, Complete: complete}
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
		if len(past.Models) > maxCatalogModels {
			return ErrProvider
		}
		raw, err := json.Marshal(past)
		if err != nil {
			return err
		}
		return rows.Put(ctx, catalogPrefix+c.ID, string(raw), s.now(), actor)
	})
}

func (s *Store) CatalogAvailability(ctx context.Context, key Key) (ModelAvailability, error) {
	got := ModelUnknown
	err := s.rows.Transact(ctx, func(rows settings.Store) error {
		c, err := readCatalog(ctx, rows, key.ConnectionID)
		if err != nil || c.Revision != key.ConnectionRevision {
			return err
		}
		if c.Models[key.Model] {
			got = ModelAvailable
		} else if c.Complete {
			got = ModelUnavailable
		}
		return nil
	})
	return got, err
}
