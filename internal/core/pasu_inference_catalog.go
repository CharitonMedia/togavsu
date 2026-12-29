package core

import (
	"context"
	"slices"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
	"github.com/CharitonMedia/togavsu/internal/pasutasks"
)

// textModel leaves out the models that a provider lists beside its chat models. A server of
// one's own gives its models any name, so there only the plain cases are left out.
func textModel(p inference.Provider, id string) bool {
	id = strings.ToLower(id)
	others := []string{"embed", "whisper", "tts", "transcribe", "rerank"}
	if p != inference.Local {
		others = append(others, "dall-e", "image", "imagen", "veo", "sora", "moderation", "realtime", "guard", "nano-banana", "gemini-omni", "lyria")
	}
	for _, other := range others {
		if strings.Contains(id, other) {
			return false
		}
	}
	return true
}

type pasuCatalogAccess func(context.Context, inference.Key, inference.DataClass) error

type pasuApprovedModel struct {
	inference.Key
	Availability inference.ModelAvailability `json:"availability"`
	Name         string                      `json:"name"`
	Efforts      []string                    `json:"efforts"`
}

func (a *App) reservePasuCatalogCheck(ctx context.Context, key string) (func(), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		token := make(chan struct{})
		prior, taken := a.pasuCatalogChecks.LoadOrStore(key, token)
		if !taken {
			return func() {
				a.pasuCatalogChecks.Delete(key)
				close(token)
			}, nil
		}
		select {
		case <-prior.(chan struct{}):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

type pasuCatalogPersist func([]string, func(context.Context, *inference.Store) error) error

// refreshPasuInventory gives admin checks and workspace pickers the same
// metadata path. Authorize before joining an in-flight request and again after
// it returns. Do not publish or return results for a revoked connection.
func (a *App) refreshPasuInventory(ctx context.Context, transport doctender.PasuTransport, c inference.Connection, actor domain.Principal,
	persist pasuCatalogPersist, read func(context.Context, *inference.Store, func(string) error) error,
) ([]string, error) {
	credential := func(ctx context.Context) (string, error) {
		var secret string
		err := a.withPasuConnectionRecord(ctx, func(ctx context.Context, locked *inference.Store) error {
			return read(ctx, locked, func(k string) error { secret = k; return nil })
		})
		return secret, err
	}
	check := func() error { _, err := credential(ctx); return err }
	if err := check(); err != nil {
		return nil, err
	}
	ids, err := a.pasuModelCatalog.Refresh(ctx, c.ID, c.Revision, a.now, func() ([]string, bool, error) {
		list, discoveryErr := transport.DiscoverCatalogMetadata(ctx, c, credential)
		apply := func(ctx context.Context, locked *inference.Store) error {
			if err := read(ctx, locked, func(string) error { return nil }); err != nil {
				return err
			}
			if discoveryErr != nil {
				return discoveryErr
			}
			changed, err := locked.RememberCatalogMetadata(ctx, actor, c, list)
			if err != nil || !changed {
				return err
			}
			return a.publish(ctx, actor, "setting.updated", "setting", domain.ID("pasu.ai_model_availability"), "Updated Pasu model availability from provider metadata")
		}
		var err error
		if persist != nil && discoveryErr == nil {
			err = persist(list.IDs, apply)
		} else {
			err = a.withPasuConnectionRecord(ctx, apply)
		}
		if err != nil {
			return nil, false, err
		}
		return list.IDs, list.Complete, nil
	})
	if checkErr := check(); checkErr != nil {
		return nil, checkErr
	}
	return ids, err
}

func (a *App) pasuCatalogCaller(ctx context.Context, actor domain.Principal, operation inference.Operation, authorize pasuCatalogAccess) error {
	if authorize == nil || pasutasks.RequireStaff(actor) != nil || audit.Tx(ctx, a.Pool) != nil {
		return inference.ErrDenied
	}
	surface, err := pasuInferenceSurface(operation)
	if err != nil || pasu.Require(ctx, a.Settings, surface) != nil {
		return inference.ErrDenied
	}
	return nil
}

// pasuApprovedModels is the read-only projection for the owning Chat or Bot
// service. That service supplies trusted data classification and permission
// checks. The client never receives the admin registry or provider model list.
func (a *App) pasuApprovedModels(ctx context.Context, actor domain.Principal, operation inference.Operation,
	class inference.DataClass, authorize pasuCatalogAccess,
) ([]pasuApprovedModel, error) {
	if err := a.pasuCatalogCaller(ctx, actor, operation, authorize); err != nil {
		return nil, err
	}
	store, err := a.inferenceStore()
	if err != nil {
		return nil, err
	}
	registry, err := store.Current(ctx)
	if err != nil {
		return nil, err
	}
	keys := []inference.Key{}
	for _, approval := range registry.Approvals {
		k := approval.Route
		if k.Operation != operation {
			continue
		}
		models := []string{k.Model}
		if k.Model == inference.AnyModel {
			// One approval covers the connection; its models are the ones it last reported.
			models = nil
			for _, c := range registry.Connections {
				if c.ID != k.ConnectionID || c.Revision != k.ConnectionRevision || !c.Enabled {
					continue
				}
				catalog, err := store.Catalog(ctx, c)
				if err != nil {
					return nil, err
				}
				for model := range catalog {
					// What the administrator chose for a job is offered whatever its name.
					chosen := slices.ContainsFunc([]string{aiJobChat, aiJobAssistant}, func(job string) bool {
						return registry.Jobs[job].ConnectionID == c.ID && registry.Jobs[job].Model == model
					})
					if chosen || !catalog[model].Speech && !catalog[model].Picture && !catalog[model].Video && (!catalog[model].Decision || doctender.DecidesAndWrites(model)) && textModel(c.Provider, model) {
						models = append(models, model)
					}
				}
			}
			slices.Sort(models)
		}
		for i, model := range models {
			k.Model = model
			if _, _, err := registry.Evaluate(k, class, a.now()); err != nil || i == none && authorize(ctx, k, class) != nil {
				break
			}
			if !slices.Contains(keys, k) {
				keys = append(keys, k)
			}
		}
	}
	meta, err := store.CatalogMetadata(ctx, keys)
	if err != nil {
		return nil, err
	}
	allowed := make([]inference.Key, 0, len(keys))
	for _, key := range keys {
		if authorize(ctx, key, class) == nil {
			allowed = append(allowed, key)
		}
	}
	// After all potentially waiting scope checks, read the current
	// registry and surface immediately before returning the projection.
	current, err := store.Current(ctx)
	if err != nil {
		return nil, err
	}
	if err := a.pasuCatalogCaller(ctx, actor, operation, authorize); err != nil {
		return nil, err
	}
	if current.Revision != registry.Revision {
		return nil, inference.ErrStale
	}
	valid := make([]pasuApprovedModel, 0, len(allowed))
	for _, key := range allowed {
		if _, _, err := current.Evaluate(key, class, a.now()); err == nil {
			item := meta[key]
			valid = append(valid, pasuApprovedModel{Key: key, Availability: item.Availability, Name: item.Name, Efforts: item.Efforts})
		}
	}
	return valid, nil
}

// refreshPasuApprovedModelsForRoute lets the owning workspace refresh one
// already approved connection on picker-open. It sends no prompt, never
// grants permission, and exposes only the subsequent approved projection.
func (a *App) refreshPasuApprovedModelsForRoute(ctx context.Context, actor domain.Principal, k inference.Key,
	class inference.DataClass, authorize pasuCatalogAccess,
) error {
	if err := a.pasuCatalogCaller(ctx, actor, k.Operation, authorize); err != nil {
		return err
	}
	store, err := a.inferenceStore()
	if err != nil {
		return err
	}
	registry, err := store.Current(ctx)
	if err != nil {
		return err
	}
	connection, receipt, err := registry.Evaluate(k, class, a.now())
	if err != nil {
		return err
	}
	if check, ok := a.pasuModelCatalog.LastCheck(connection.ID, connection.Revision); ok && connection.Provider == inference.Harness &&
		a.now().Sub(check.CheckedAt) < domain.HarnessCatalogAge {
		return nil
	}
	transport, err := a.pasuTransport(ctx)
	if err != nil {
		return err
	}
	d := inference.Dispatch{Connection: connection, Model: k.Model, Operation: k.Operation, Class: class, Receipt: receipt}
	_, err = a.refreshPasuInventory(ctx, transport, connection, actor, nil, func(ctx context.Context, locked *inference.Store, use func(string) error) error {
		if err := authorize(ctx, k, class); err != nil {
			return inference.ErrDenied
		}
		surface, err := pasuInferenceSurface(k.Operation)
		if err != nil {
			return err
		}
		if err := db.LockSettingRead(ctx, audit.Tx(ctx, a.Pool), string(surface)); err != nil {
			return err
		}
		if err := pasu.Require(ctx, a.Settings, surface); err != nil {
			return inference.ErrDenied
		}
		return locked.WithCredential(ctx, d, func(secret string) error {
			if err := authorize(ctx, k, class); err != nil {
				return inference.ErrDenied
			}
			return use(secret)
		})
	})
	return err
}
