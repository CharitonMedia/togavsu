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

// CatalogModelMeta holds the stored availability and provider-advertised
// effort options for one exact approved (connection, revision, model) key.
type CatalogModelMeta struct {
	Availability ModelAvailability
	Name         string
	Efforts      []string
	// Speech marks a model that turns recordings into text, and does nothing else.
	Speech bool
	// Decision marks a model that picks one of the choices it is given, and does nothing else.
	Decision bool
	// Picture and Video mark a model that makes those, and Togavsu knows how to ask it.
	Picture bool
	Video   bool
}

// Listing is what a provider said about its models. Complete means that a model it left out
// is not available.
type Listing struct {
	IDs      []string
	Efforts  map[string][]string
	Names    map[string]string
	Speech   map[string]bool
	Decision map[string]bool
	Picture  map[string]bool
	Video    map[string]bool
	Complete bool
}

// ValidEffort reports whether v is a safe provider-advertised reasoning effort
// token. "auto" is valid only when the provider itself advertises it.
func ValidEffort(v string) bool {
	switch v {
	case "auto", "none", "minimal", "low", "medium", "high", "xhigh", "max":
		return true
	default:
		return false
	}
}

func cleanEfforts(raw []string) ([]string, bool) {
	if len(raw) == 0 {
		return nil, true
	}
	if len(raw) > domain.PasuInferenceMaxEfforts {
		return nil, false
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		e := strings.ToLower(strings.TrimSpace(item))
		if !ValidEffort(e) {
			return nil, false
		}
		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	return out, true
}

func equalEfforts(a, b map[string][]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		if !slices.Equal(va, b[k]) {
			return false
		}
	}
	return true
}

func cloneEfforts(src map[string][]string) map[string][]string {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string][]string, len(src))
	for k, v := range src {
		if len(v) > 0 {
			out[k] = slices.Clone(v)
		}
	}
	return out
}

type savedCatalog struct {
	Revision uint64
	Models   map[string]bool
	Efforts  map[string][]string `json:"Efforts,omitempty"`
	Names    map[string]string   `json:"Names,omitempty"`
	Speech   map[string]bool     `json:"Speech,omitempty"`
	Decision map[string]bool     `json:"Decision,omitempty"`
	Picture  map[string]bool     `json:"Picture,omitempty"`
	Video    map[string]bool     `json:"Video,omitempty"`
	Complete bool
}

// marked keeps only the models that have a mark.
func marked(all map[string]bool, model string, on bool) map[string]bool {
	if !on {
		delete(all, model)
		return all
	}
	if all == nil {
		all = make(map[string]bool)
	}
	all[model] = true
	return all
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
	return s.RememberCatalogMetadata(ctx, actor, c, Listing{IDs: ids, Complete: complete})
}

// RememberCatalogMetadata records successful model IDs and provider-advertised
// effort options for c's exact revision independently of route approvals.
func (s *Store) RememberCatalogMetadata(ctx context.Context, actor domain.Principal, c Connection, list Listing) (bool, error) {
	ids, efforts, names, complete := list.IDs, list.Efforts, list.Names, list.Complete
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
			past.Efforts = cloneEfforts(past.Efforts)
			past.Names = maps.Clone(past.Names)
			past.Speech = maps.Clone(past.Speech)
			past.Decision = maps.Clone(past.Decision)
			past.Picture, past.Video = maps.Clone(past.Picture), maps.Clone(past.Video)
		}
		if past.Models == nil {
			past.Models = make(map[string]bool, len(ids))
		}
		for _, model := range ids {
			if !ValidModelID(model) {
				return ErrProvider
			}
			past.Models[model] = true
			past.Speech = marked(past.Speech, model, list.Speech[model])
			past.Decision = marked(past.Decision, model, list.Decision[model])
			past.Picture = marked(past.Picture, model, list.Picture[model])
			past.Video = marked(past.Video, model, list.Video[model])
			// A provider that sends no name keeps the one an OpenCode settings file gave.
			name := names[model]
			if (name == "" || name == model) && original.Revision == c.Revision {
				name = original.Names[model]
			}
			if name != model && ValidName(name) {
				if past.Names == nil {
					past.Names = make(map[string]string)
				}
				past.Names[model] = name
			}
			if rawEfforts, has := efforts[model]; has {
				cleaned, ok := cleanEfforts(rawEfforts)
				if !ok {
					return ErrProvider
				}
				if len(cleaned) > 0 {
					if past.Efforts == nil {
						past.Efforts = make(map[string][]string)
					}
					past.Efforts[model] = cleaned
				} else if past.Efforts != nil {
					delete(past.Efforts, model)
				}
			}
		}
		if len(past.Models) > domain.PasuInferenceCatalogMaxModels {
			return ErrProvider
		}
		if original.Revision == past.Revision && original.Complete == past.Complete &&
			maps.Equal(original.Models, past.Models) && equalEfforts(original.Efforts, past.Efforts) && maps.Equal(original.Names, past.Names) && maps.Equal(original.Speech, past.Speech) &&
			maps.Equal(original.Decision, past.Decision) && maps.Equal(original.Picture, past.Picture) && maps.Equal(original.Video, past.Video) {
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
	meta, err := s.CatalogMetadata(ctx, keys)
	if err != nil {
		return nil, err
	}
	out := make(map[Key]ModelAvailability, len(meta))
	for k, v := range meta {
		out[k] = v.Availability
	}
	return out, nil
}

// CatalogMetadata reads coherent availability and advertised efforts per
// exact (connection, revision, model) key.
func (s *Store) CatalogMetadata(ctx context.Context, keys []Key) (map[Key]CatalogModelMeta, error) {
	out := make(map[Key]CatalogModelMeta, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	keys = slices.Clone(keys)
	slices.SortFunc(keys, func(a, b Key) int { return strings.Compare(a.ConnectionID, b.ConnectionID) })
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
			var efforts []string
			name := ""
			if c.Revision == key.ConnectionRevision {
				if c.Models[key.Model] {
					status = ModelAvailable
					efforts, name = slices.Clone(c.Efforts[key.Model]), c.Names[key.Model]
				} else if c.Complete {
					status = ModelUnavailable
				}
			}
			out[key] = CatalogModelMeta{Availability: status, Name: name, Efforts: efforts}
		}
		return nil
	})
	return out, err
}

// Catalog lists the models last reported for a connection's current revision, by ID.
func (s *Store) Catalog(ctx context.Context, c Connection) (map[string]CatalogModelMeta, error) {
	var saved savedCatalog
	err := s.rows.Transact(ctx, func(rows settings.Store) error {
		var err error
		saved, err = readCatalog(ctx, rows, c.ID)
		return err
	})
	if err != nil || saved.Revision != c.Revision {
		return nil, err
	}
	out := make(map[string]CatalogModelMeta, len(saved.Models))
	for id := range saved.Models {
		out[id] = CatalogModelMeta{Availability: ModelAvailable, Name: saved.Names[id], Efforts: saved.Efforts[id], Speech: saved.Speech[id], Decision: saved.Decision[id],
			Picture: saved.Picture[id], Video: saved.Video[id]}
	}
	return out, nil
}
