package inference

import (
	"context"
	"errors"
	"sync"
	"time"
)

type ModelAvailability string

const (
	ModelUnknown     ModelAvailability = "unknown"
	ModelAvailable   ModelAvailability = "available"
	ModelUnavailable ModelAvailability = "unavailable"
)

type catalogIdentity struct {
	id       string
	revision uint64
}

type catalogFlight struct {
	done chan struct{}
	ids  []string
	err  error
}

type CatalogCheck struct {
	ConnectionID string    `json:"connection_id"`
	Revision     uint64    `json:"revision"`
	CheckedAt    time.Time `json:"checked_at"`
	Ready        bool      `json:"ready"`
}

type catalogSnapshot struct {
	check    CatalogCheck
	revision uint64
	models   map[string]bool
	complete bool
}

// Catalog is the Pasu host's last successful provider inventory. It contains
// model IDs only, not grants, credentials, configuration or contract records.
type Catalog struct {
	mu       sync.Mutex
	byID     map[string]catalogSnapshot
	inFlight map[catalogIdentity]*catalogFlight
}

func (c *Catalog) LastCheck(id string, revision uint64) (CatalogCheck, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	item := c.byID[id]
	return item.check, item.revision == revision && !item.check.CheckedAt.IsZero()
}

func (c *Catalog) Availability(key Key) ModelAvailability {
	c.mu.Lock()
	defer c.mu.Unlock()
	item, ok := c.byID[key.ConnectionID]
	if !ok || item.revision != key.ConnectionRevision {
		return ModelUnknown
	}
	if item.models[key.Model] {
		return ModelAvailable
	}
	if item.complete {
		return ModelUnavailable
	}
	return ModelUnknown
}

// Refresh only publishes successful metadata. Duplicate refreshes for the same
// revision share the one provider request; no mutex is held across I/O.
func (c *Catalog) Refresh(ctx context.Context, id string, revision uint64, now func() time.Time, fetch func() ([]string, bool, error)) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := catalogIdentity{id, revision}
	c.mu.Lock()
	if prior := c.inFlight[key]; prior != nil {
		c.mu.Unlock()
		select {
		case <-prior.done:
			return prior.ids, prior.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if c.inFlight == nil {
		c.inFlight = make(map[catalogIdentity]*catalogFlight)
	}
	flight := &catalogFlight{done: make(chan struct{})}
	c.inFlight[key] = flight
	c.mu.Unlock()

	ids, complete, err := fetch()

	c.mu.Lock()
	defer c.mu.Unlock()
	flight.ids, flight.err = ids, err
	delete(c.inFlight, key)
	old := c.byID[id]
	if old.revision <= revision && (err == nil || errors.Is(err, ErrProvider)) {
		if c.byID == nil {
			c.byID = make(map[string]catalogSnapshot)
		}
		if old.revision != revision {
			old = catalogSnapshot{revision: revision}
		}
		old.check = CatalogCheck{ConnectionID: id, Revision: revision, CheckedAt: now().UTC(), Ready: err == nil}
		c.byID[id] = old
	}
	if err == nil && old.revision == revision {
		models := make(map[string]bool, len(ids))
		if !complete {
			for model := range old.models {
				models[model] = true
			}
		}
		for _, model := range ids {
			models[model] = true
		}
		old.models = models
		// A partial list confirms presence only. Preserve the previous
		// full inventory conclusions until the provider supplies contrary evidence.
		old.complete = complete || old.complete
		c.byID[id] = old
	}
	close(flight.done)
	return ids, err
}
