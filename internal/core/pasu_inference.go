package core

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

func (a *App) pasuInferenceRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/ai/connections", a.listPasuConnections)
	m.HandleFunc("PUT /api/v1/ai/connections", a.changePasuConnections)
	m.HandleFunc("POST /api/v1/ai/connections/check", a.checkPasuConnection)
}

func (a *App) inferenceStore() (*inference.Store, error) {
	return inference.NewStore(db.SettingsStore{DB: a.Pool, Dialect: "postgres"}, a.setupKey, a.now)
}

// withPasuConnectionRecord gives the final local check one transaction for the
// model record, credential and current authority. Return before provider I/O.
func (a *App) withPasuConnectionRecord(ctx context.Context, fn func(context.Context, *inference.Store) error) error {
	if audit.Tx(ctx, a.Pool) != nil {
		return inference.ErrConfig
	}
	return audit.WithTx(ctx, a.Pool, func(ctx context.Context) error {
		return a.inPasuConnectionRecord(ctx, fn)
	})
}

func (a *App) inPasuConnectionRecord(ctx context.Context, fn func(context.Context, *inference.Store) error) error {
	tx := audit.Tx(ctx, a.Pool)
	if tx == nil {
		return inference.ErrConfig
	}
	store, err := inference.NewStore(db.SettingsInTx(tx, "postgres"), a.setupKey, a.now)
	if err != nil {
		return err
	}
	return fn(db.SettingsReadInTx(ctx, a.Pool, tx), store)
}

type pasuConnectionView struct {
	ID            string             `json:"id"`
	Revision      uint64             `json:"revision"`
	Provider      inference.Provider `json:"provider"`
	EndpointID    string             `json:"endpoint_id"`
	BaseURL       string             `json:"base_url"`
	AccountID     string             `json:"account_id"`
	Mode          string             `json:"mode"`
	Enabled       bool               `json:"enabled"`
	HasCredential bool               `json:"has_credential"`
}

func (c *pasuConnectionView) UnmarshalJSON(raw []byte) error {
	type view pasuConnectionView
	var x struct {
		view
		Enabled       *bool `json:"enabled"`
		HasCredential *bool `json:"has_credential"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&x); err != nil || x.Enabled == nil || x.HasCredential == nil {
		return inference.ErrConfig
	}
	*c = pasuConnectionView(x.view)
	c.Enabled, c.HasCredential = *x.Enabled, *x.HasCredential
	return nil
}

type pasuRegistryView struct {
	Revision    uint64                   `json:"revision"`
	Connections []pasuConnectionView     `json:"connections"`
	Approvals   []inference.Approval     `json:"approvals"`
	Markers     []inference.Receipt      `json:"markers"`
	Checks      []inference.CatalogCheck `json:"availability_checks"`
}

func viewPasuRegistry(r inference.Registry, now time.Time) pasuRegistryView {
	v := pasuRegistryView{Revision: r.Revision, Connections: []pasuConnectionView{}, Approvals: r.Approvals, Markers: []inference.Receipt{}, Checks: []inference.CatalogCheck{}}
	if v.Approvals == nil {
		v.Approvals = []inference.Approval{}
	}
	for _, c := range r.Connections {
		v.Connections = append(v.Connections, pasuConnectionView{ID: c.ID, Revision: c.Revision, Provider: c.Provider, EndpointID: c.EndpointID,
			BaseURL: c.BaseURL, AccountID: c.AccountID, Mode: c.Mode, Enabled: c.Enabled, HasCredential: c.CredentialRef != ""})
	}
	for _, route := range r.Approvals {
		if !route.Approved {
			continue
		}
		class := inference.General
		if !route.AllowGeneral {
			class = inference.Protected
		}
		_, receipt, err := r.Evaluate(route.Route, class, now)
		if err == nil {
			v.Markers = append(v.Markers, receipt)
		}
	}
	return v
}

func (a *App) viewPasuRegistry(registry inference.Registry) pasuRegistryView {
	view := viewPasuRegistry(registry, a.now())
	for _, connection := range registry.Connections {
		if check, ok := a.pasuModelCatalog.LastCheck(connection.ID, connection.Revision); ok && connection.Enabled {
			view.Checks = append(view.Checks, check)
		}
	}
	return view
}

func pasuInferenceErr(err error) error {
	switch {
	case errors.Is(err, inference.ErrDenied):
		return domain.Forbidden("this inference connection or route is not available")
	case errors.Is(err, inference.ErrStale):
		return domain.Conflict("Inference settings changed. Reload before saving.")
	case errors.Is(err, inference.ErrConfig):
		return domain.Invalid("connections", "Invalid inference settings; check endpoint, connection revisions and approvals.")
	default:
		return errors.New("inference provider or registry unavailable")
	}
}

func (a *App) listPasuConnections(w http.ResponseWriter, r *http.Request) {
	actor, err := a.admin(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	store, err := a.inferenceStore()
	if err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	view, err := store.Current(r.Context())
	if err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	if err := a.pasuStillAdmin(r.Context(), actor); err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, a.viewPasuRegistry(view))
}

func strictPasuJSON(r *http.Request, dst any) ([]byte, error) {
	raw, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, domain.PasuInferenceReplyMaxBytes))
	if err != nil {
		return nil, domain.Invalid("body", "Inference settings request is unreadable.")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return nil, domain.Invalid("body", "Use the inference connection request fields.")
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return nil, domain.Invalid("body", "Send exactly one JSON object.")
	}
	return raw, nil
}

func preparePasuRegistry(old inference.Registry, next pasuRegistryView, credentials map[string]string, actor domain.Principal, now time.Time) (inference.Registry, map[string]string, error) {
	desired := inference.Registry{Revision: next.Revision, Approvals: next.Approvals}
	keys := map[string]string{}
	for _, v := range next.Connections {
		c := inference.Connection{ID: v.ID, Revision: v.Revision, Provider: v.Provider, EndpointID: v.EndpointID,
			BaseURL: v.BaseURL, AccountID: v.AccountID, Mode: v.Mode, Enabled: v.Enabled}
		if v.HasCredential {
			c.CredentialRef = inference.CredentialReference(c)
		}
		if raw, ok := credentials[v.ID]; ok {
			if c.CredentialRef == "" {
				return inference.Registry{}, nil, inference.ErrConfig
			}
			keys[c.CredentialRef] = raw
		}
		desired.Connections = append(desired.Connections, c)
	}
	if len(keys) != len(credentials) {
		return inference.Registry{}, nil, inference.ErrConfig
	}
	byID := make(map[string]inference.Connection, len(desired.Connections))
	for _, c := range desired.Connections {
		byID[c.ID] = c
	}
	oldEvidence := map[inference.Key]*inference.Evidence{}
	for _, approval := range old.Approvals {
		oldEvidence[approval.Route] = approval.Evidence
	}
	// Only the server carries records forward from retired revisions.
	// Round-tripped copies from the client cannot alter those records.
	currentApprovals := make([]inference.Approval, 0, len(desired.Approvals))
	for _, approval := range desired.Approvals {
		if byID[approval.Route.ConnectionID].Revision == approval.Route.ConnectionRevision {
			currentApprovals = append(currentApprovals, approval)
		} else if _, exists := oldEvidence[approval.Route]; !exists {
			return inference.Registry{}, nil, inference.ErrConfig
		}
	}
	for _, previous := range old.Approvals {
		if previous.Evidence == nil || byID[previous.Route.ConnectionID].Revision == previous.Route.ConnectionRevision {
			continue
		}
		if previous.Approved || previous.AllowGeneral || previous.AllowProtected {
			previous.Revision += domain.PasuEmptyRegistryRevision
			previous.Approved, previous.AllowGeneral, previous.AllowProtected = false, false, false
		}
		currentApprovals = append(currentApprovals, previous)
	}
	desired.Approvals = currentApprovals
	for i := range desired.Approvals {
		e := desired.Approvals[i].Evidence
		if e == nil {
			continue
		}
		k := desired.Approvals[i].Route
		prev := oldEvidence[k]
		if e.Equal(prev) {
			continue
		}
		if prev != nil && e.Revision <= prev.Revision {
			return inference.Registry{}, nil, inference.ErrConfig
		}
		e.Source, e.Verifier, e.CheckedAt = "admin", actor.UserID, now.UTC()
		selected := byID[k.ConnectionID]
		if e.Route != k || e.EndpointID != selected.EndpointID || e.AccountID != selected.AccountID ||
			e.ExpiresAt.IsZero() || !e.ExpiresAt.After(now) || e.EffectiveAt.IsZero() ||
			!e.ExpiresAt.After(e.EffectiveAt) {
			return inference.Registry{}, nil, inference.ErrConfig
		}
	}
	return desired, keys, desired.Validate()
}

func (a *App) pasuStillAdmin(ctx context.Context, actor domain.Principal) error {
	if err := a.Identity.StillHolds(ctx, actor, domain.RoleAdmin, "ai:admin"); err != nil {
		return inference.ErrDenied
	}
	return nil
}

func (a *App) changePasuConnections(w http.ResponseWriter, r *http.Request) {
	actor, err := a.admin(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if demo.Enabled {
		writeErr(w, domain.Forbidden(demo.Unavailable))
		return
	}
	var input struct {
		ExpectedRevision uint64               `json:"expected_revision"`
		Revision         uint64               `json:"revision"`
		Connections      []pasuConnectionView `json:"connections"`
		Approvals        []inference.Approval `json:"approvals"`
		Credentials      map[string]string    `json:"credentials"`
	}
	raw, err := strictPasuJSON(r, &input)
	if err != nil {
		writeErr(w, err)
		return
	}
	if input.Connections == nil || input.Approvals == nil {
		writeErr(w, domain.Invalid("connections", "Send connections and approvals arrays, even when empty."))
		return
	}
	digest := hmac.New(sha256.New, a.setupKey)
	_, _ = digest.Write([]byte("pasu.connection.idempotency:"))
	_, _ = digest.Write(raw)
	var committed inference.Registry
	res, replay, err := a.idempotentTx(r.Context(), actor, "putPasuAiConnections", r.Header.Get("Idempotency-Key"), digest.Sum(nil), func(ctx context.Context) (idemResult, error) {
		var rows settings.Store = db.SettingsStore{DB: a.Pool, Dialect: "postgres"}
		if tx := audit.Tx(ctx, a.Pool); tx != nil {
			rows = db.SettingsInTx(tx, "postgres")
		}
		store, err := inference.NewStore(rows, a.setupKey, a.now)
		if err != nil {
			return idemResult{}, pasuInferenceErr(err)
		}
		old, err := store.Current(ctx)
		if err != nil {
			return idemResult{}, pasuInferenceErr(err)
		}
		// The idempotency and registry transaction locks have already been
		// acquired. Do not use the roles captured before waiting on them.
		if err := a.pasuStillAdmin(ctx, actor); err != nil {
			return idemResult{}, pasuInferenceErr(err)
		}
		if old.Revision != input.ExpectedRevision {
			return idemResult{}, pasuInferenceErr(inference.ErrStale)
		}
		next, keys, err := preparePasuRegistry(old, pasuRegistryView{Revision: input.Revision, Connections: input.Connections, Approvals: input.Approvals}, input.Credentials, actor, a.now())
		if err == nil {
			err = store.Change(ctx, actor, input.ExpectedRevision, next, keys)
		}
		if err != nil {
			return idemResult{}, pasuInferenceErr(err)
		}
		if err := a.publish(ctx, actor, "setting.updated", "setting", domain.ID("pasu.ai_connections"), "Updated Pasu inference configuration"); err != nil {
			return idemResult{}, err
		}
		if err := a.pasuStillAdmin(ctx, actor); err != nil {
			return idemResult{}, pasuInferenceErr(err)
		}
		committed = next
		return idemResult{Status: http.StatusOK, Body: next.Revision}, nil
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuStillAdmin(r.Context(), actor); err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	if replay {
		var revision uint64
		raw, ok := res.Body.(json.RawMessage)
		if !ok || json.Unmarshal(raw, &revision) != nil || revision != input.Revision {
			writeErr(w, pasuInferenceErr(inference.ErrStale))
			return
		}
		store, err := a.inferenceStore()
		if err != nil {
			writeErr(w, pasuInferenceErr(err))
			return
		}
		committed, err = store.Current(r.Context())
		if err != nil {
			writeErr(w, pasuInferenceErr(err))
			return
		}
		if err := a.pasuStillAdmin(r.Context(), actor); err != nil {
			writeErr(w, pasuInferenceErr(err))
			return
		}
		if committed.Revision != revision {
			writeErr(w, pasuInferenceErr(inference.ErrStale))
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, res.Status, a.viewPasuRegistry(committed))
}

func (a *App) checkPasuConnection(w http.ResponseWriter, r *http.Request) {
	if audit.Tx(r.Context(), a.Pool) != nil {
		writeErr(w, pasuInferenceErr(inference.ErrConfig))
		return
	}
	actor, err := a.admin(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if demo.Enabled {
		writeErr(w, domain.Forbidden(demo.Unavailable))
		return
	}
	var input struct {
		ConnectionID string `json:"connection_id"`
		Revision     uint64 `json:"revision"`
	}
	raw, err := strictPasuJSON(r, &input)
	if err != nil {
		writeErr(w, err)
		return
	}
	store, err := a.inferenceStore()
	if err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	transport, err := a.pasuTransport(r.Context())
	if err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	if err := a.pasuStillAdmin(r.Context(), actor); err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	var c inference.Connection
	if err := store.CheckConnection(r.Context(), actor, input.ConnectionID, input.Revision, func(v inference.Connection, _ string) error { c = v; return nil }); err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	const op = "checkPasuAiConnection"
	ctx, key := r.Context(), r.Header.Get("Idempotency-Key")
	if key != "" {
		// The firm runs one core. Reserve this request key before any provider
		// call, without claiming a pooled connection during network I/O.
		release, err := a.reservePasuCatalogCheck(ctx, idemLockName(actor, op, key))
		if err != nil {
			writeErr(w, err)
			return
		}
		defer release()
	}
	recheck := func() error {
		return a.withPasuConnectionRecord(ctx, func(ctx context.Context, locked *inference.Store) error {
			return locked.CheckConnection(ctx, actor, c.ID, c.Revision, func(current inference.Connection, _ string) error {
				if current != c {
					return inference.ErrDenied
				}
				return a.pasuStillAdmin(ctx, actor)
			})
		})
	}
	if replay, found, err := a.idemStored(ctx, actor, op, key, raw); err != nil || found {
		if err != nil {
			writeErr(w, err)
			return
		}
		if err := recheck(); err != nil {
			writeErr(w, pasuInferenceErr(err))
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, replay.Status, replay.Body)
		return
	}
	// Credential preparation checks current admin status and the same named
	// revision on the established connection, before any credential is sent.
	// No database transaction is held over the actual provider request.
	checkResult := func(ids []string, ok bool) idemResult {
		if ids == nil {
			ids = []string{}
		}
		return idemResult{Status: http.StatusOK, Body: map[string]any{
			"connection_id": c.ID, "revision": input.Revision, "models": ids, "checked_at": a.now().UTC(), "ok": ok,
		}}
	}
	var persist pasuCatalogPersist
	var saved idemResult
	if key != "" {
		persist = func(ids []string, apply func(context.Context, *inference.Store) error) error {
			var err error
			saved, _, err = a.idempotentTx(ctx, actor, op, key, raw, func(ctx context.Context) (idemResult, error) {
				if err := a.inPasuConnectionRecord(ctx, apply); err != nil {
					return idemResult{}, err
				}
				return checkResult(ids, true), nil
			})
			return err
		}
	}
	ids, err := a.refreshPasuInventory(ctx, transport, c, actor, persist, func(ctx context.Context, locked *inference.Store, use func(string) error) error {
		return locked.CheckConnection(ctx, actor, c.ID, c.Revision, func(v inference.Connection, k string) error {
			if v != c {
				return inference.ErrDenied
			}
			if err := a.pasuStillAdmin(ctx, actor); err != nil {
				return err
			}
			return use(k)
		})
	})
	if err != nil && !errors.Is(err, inference.ErrProvider) {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	if err := a.pasuStillAdmin(ctx, actor); err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	res := saved
	if res.Status == none {
		res = checkResult(ids, err == nil)
		// A coalesced waiter did not perform the write, and a failed
		// provider check performed no inventory mutation to commit.
		if key != "" {
			res, _, err = a.idempotentTx(ctx, actor, op, key, raw, func(context.Context) (idemResult, error) { return res, nil })
			if err != nil {
				writeErr(w, err)
				return
			}
		}
	}
	if err := recheck(); err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, res.Status, res.Body)
}

func (a *App) pasuTransport(ctx context.Context) (doctender.PasuTransport, error) {
	v, err := a.Settings.Get(ctx, "ai.timeout")
	if err != nil {
		return doctender.PasuTransport{}, inference.ErrConfig
	}
	duration, err := time.ParseDuration(v)
	if err != nil {
		return doctender.PasuTransport{}, inference.ErrConfig
	}
	return doctender.PasuTransport{Timeout: duration, RootCAs: a.pasuTLSRoots}, nil
}

func pasuInferenceSurface(operation inference.Operation) (pasu.Surface, error) {
	switch operation {
	case inference.Chat:
		return pasu.Chat, nil
	case inference.BotStage:
		return pasu.Bots, nil
	default:
		return "", inference.ErrDenied
	}
}

// callPasuInference is the single internal entry point for Pasu chat and bot
// runs. The owning service supplies authorize, bound to the current verified
// actor and exact context scope, not to a request-body classification or grant.
func (a *App) callPasuInference(ctx context.Context, actor domain.Principal, req inference.Request, prompt doctender.Request, authorize func(context.Context, inference.Key, inference.DataClass) error) (doctender.Response, []inference.Attempt, error) {
	// Commit the caller's operation before starting a turn. Even with one
	// pooled connection, a provider call cannot wait on its caller's locks.
	if authorize == nil || actor.UserID.IsZero() || a.DocTender == nil || audit.Tx(ctx, a.Pool) != nil {
		return doctender.Response{}, nil, inference.ErrConfig
	}
	store, err := a.inferenceStore()
	if err != nil {
		return doctender.Response{}, nil, inference.ErrConfig
	}
	checkModel := func(ctx context.Context, s *inference.Store, k inference.Key) error {
		status, err := s.CatalogAvailability(ctx, k)
		if err != nil {
			return err
		}
		if status == inference.ModelUnavailable {
			return inference.ErrDenied
		}
		return nil
	}
	grant := func(ctx context.Context, k inference.Key, class inference.DataClass) error {
		if err := checkModel(ctx, store, k); err != nil {
			return err
		}
		surface, err := pasuInferenceSurface(k.Operation)
		if err != nil {
			return err
		}
		if err := pasu.Require(ctx, a.Settings, surface); err != nil {
			return err
		}
		return authorize(ctx, k, class)
	}
	transport, err := a.pasuTransport(ctx)
	if err != nil {
		return doctender.Response{}, nil, err
	}
	var answer doctender.Response
	var ledger []doctender.PasuLoggedAttempt
	gateway := inference.Gateway{
		Current: store.Current, CheckGrant: grant, Now: a.now,
		Send: func(ctx context.Context, d inference.Dispatch) ([]byte, error) {
			var intent domain.ID
			got, facts, err := transport.Call(ctx, d, func(ctx context.Context) (string, error) {
				selected := inference.Key{ConnectionID: d.Connection.ID, ConnectionRevision: d.Connection.Revision, Model: d.Model, Operation: d.Operation}
				if err := grant(ctx, selected, d.Class); err != nil {
					return "", inference.ErrDenied
				}
				var key string
				err := a.withPasuConnectionRecord(ctx, func(ctx context.Context, locked *inference.Store) error {
					if err := authorize(ctx, selected, d.Class); err != nil {
						return inference.ErrDenied
					}
					// Check the switch after scope authorization has finished
					// waiting. A previously committed disable wins.
					surface, err := pasuInferenceSurface(selected.Operation)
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
						if err := checkModel(ctx, locked, selected); err != nil {
							return err
						}
						if err := authorize(ctx, selected, d.Class); err != nil {
							return inference.ErrDenied
						}
						key = secret
						return nil
					})
				})
				if errors.Is(err, inference.ErrDenied) {
					return "", err
				}
				if err != nil {
					return "", inference.ErrConfig
				}
				return key, nil
			}, func(ctx context.Context) error {
				id, err := a.startPasuAttempt(audit.Detach(ctx), actor, d.Receipt)
				if err == nil {
					intent = id
				}
				return err
			}, prompt)
			outcomeID := intent
			if outcomeID.IsZero() {
				if err == nil || facts.Sent {
					return nil, inference.ErrProvider
				}
				// DNS, TCP, TLS and admission failures can end before an
				// intent is required. Keep their failed outcome, not an
				// intent that might imply an actual wire write.
				outcomeID, _ = domain.NewID()
				if outcomeID.IsZero() {
					return nil, inference.ErrConfig
				}
			}
			auditCtx, finishAudit := context.WithTimeout(context.WithoutCancel(audit.Detach(ctx)), domain.PasuInferenceAuditGrace)
			defer finishAudit()
			p := string(d.Connection.Provider)
			if d.Connection.Provider == inference.Compatible {
				p = doctender.ProviderCompatible
			}
			if !errors.Is(err, inference.ErrDenied) && !errors.Is(err, inference.ErrConfig) {
				ledger = append(ledger, doctender.PasuLoggedAttempt{
					Route: doctender.Route{Provider: p, Model: d.Model}, Outcome: outcomeID, Facts: facts, Succeeded: err == nil,
				})
			}
			// Preserve the outcome regardless of what later accounting or
			// a separately authorized fallback does.
			if logErr := a.recordPasuAttempt(auditCtx, actor, outcomeID, d.Receipt, facts, err == nil); logErr != nil {
				return nil, logErr
			}
			if err != nil {
				return nil, err
			}
			got.FellBack = d.Receipt.FellBack
			answer = got
			return nil, nil
		},
	}
	res, err := gateway.Call(ctx, req)
	if len(ledger) != 0 {
		auditCtx, finish := context.WithTimeout(context.WithoutCancel(audit.Detach(ctx)), domain.PasuInferenceAuditGrace)
		defer finish()
		last := ledger[len(ledger)-1]
		var earlier *doctender.PasuLoggedAttempt
		if prior := ledger[:len(ledger)-1]; len(prior) != 0 {
			earlier = &prior[0]
		}
		if logErr := a.DocTender.RecordPasuAICall(auditCtx, actor, "pasu."+string(req.Primary.Operation), last, earlier, prompt.FileID, prompt.MatterID); logErr != nil && err == nil {
			err = inference.ErrProvider
		}
	}
	if err != nil {
		return doctender.Response{}, res.Attempts, err
	}
	return answer, res.Attempts, nil
}

// Attempt history identifies the selected route and governing revisions
// without exposing the firm's account, endpoint or evidence reference.
type pasuAuditRoute struct {
	inference.Key
	Provider         inference.Provider `json:"provider"`
	PolicyRevision   uint64             `json:"policy_revision"`
	ApprovalRevision uint64             `json:"approval_revision"`
	EvidenceRevision uint64             `json:"evidence_revision,omitzero"`
	Marker           inference.Marker   `json:"marker"`
	FellBack         bool               `json:"fell_back"`
}

func pasuAuditRouteFor(r inference.Receipt) pasuAuditRoute {
	return pasuAuditRoute{
		Key:      inference.Key{ConnectionID: r.ConnectionID, ConnectionRevision: r.ConnectionRevision, Model: r.Model, Operation: r.Operation},
		Provider: r.Provider, PolicyRevision: r.PolicyRevision, ApprovalRevision: r.ApprovalRevision, EvidenceRevision: r.EvidenceRevision,
		Marker: r.Marker, FellBack: r.FellBack,
	}
}

// startPasuAttempt writes the intended named route before any HTTP request
// bytes may leave. An incomplete intent never claims delivery. Attempt IDs
// also identify the append-only AI call row on a successful response.
func (a *App) startPasuAttempt(ctx context.Context, actor domain.Principal, receipt inference.Receipt) (domain.ID, error) {
	payload, err := json.Marshal(pasuAuditRouteFor(receipt))
	if err != nil {
		return "", inference.ErrConfig
	}
	id, err := domain.NewID()
	if err != nil {
		return "", inference.ErrConfig
	}
	if _, err := a.Audit.Record(ctx, actor, audit.Change{Entity: "pasu_ai_attempt", EntityID: id, Field: "intent", New: string(payload)}); err != nil {
		return "", inference.ErrConfig
	}
	return id, nil
}

// recordPasuAttempt stores only secret-free route/attestation metadata. The
// native AI call history is the sole source of estimated cost figures.
func (a *App) recordPasuAttempt(ctx context.Context, actor domain.Principal, id domain.ID, receipt inference.Receipt, facts doctender.PasuAttemptFacts, ok bool) error {
	value, err := json.Marshal(struct {
		Route   pasuAuditRoute             `json:"route"`
		Facts   doctender.PasuAttemptFacts `json:"facts"`
		Success bool                       `json:"success"`
	}{pasuAuditRouteFor(receipt), facts, ok})
	if err != nil {
		return inference.ErrProvider
	}
	if _, err := a.Audit.Record(ctx, actor, audit.Change{Entity: "pasu_ai_attempt", EntityID: id, Field: "outcome", New: string(value)}); err != nil {
		return inference.ErrProvider
	}
	return nil
}

// resumePasuInference takes the worker service's persisted, versioned stage
// state. Checkpoint verification and the gateway's live route policy both run
// before a resumed request can use a different model.
func (a *App) resumePasuInference(ctx context.Context, actor domain.Principal, cp inference.Checkpoint, model inference.Key, class inference.DataClass, prompt doctender.Request, verify func(context.Context, inference.Checkpoint, inference.Key, inference.DataClass) error) (doctender.Response, []inference.Attempt, error) {
	req, grant, err := inference.ResumeGrant(cp, model, class, verify)
	if err != nil {
		return doctender.Response{}, nil, err
	}
	return a.callPasuInference(ctx, actor, req, prompt, grant)
}
