package core

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

func (a *App) pasuInferenceRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/ai/connections", a.listPasuConnections)
	m.HandleFunc("PUT /api/v1/ai/connections", a.changePasuConnections)
	m.HandleFunc("POST /api/v1/ai/connections/check", a.checkPasuConnection)
}

func (a *App) inferenceStore() (*inference.Store, error) {
	return inference.NewStore(db.SettingsStore{DB: a.Pool, Dialect: "postgres"}, a.setupKey, a.now)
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

type pasuRegistryView struct {
	Revision    uint64               `json:"revision"`
	Connections []pasuConnectionView `json:"connections"`
	Approvals   []inference.Approval `json:"approvals"`
	Markers     []inference.Receipt  `json:"markers"`
}

func viewPasuRegistry(r inference.Registry, now time.Time) pasuRegistryView {
	v := pasuRegistryView{Revision: r.Revision, Connections: []pasuConnectionView{}, Approvals: r.Approvals, Markers: []inference.Receipt{}}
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
	if _, err := a.admin(r); err != nil {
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
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, viewPasuRegistry(view, a.now()))
}

func strictPasuJSON(r *http.Request, dst any) error {
	d := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return domain.Invalid("body", "Use the inference connection request fields.")
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return domain.Invalid("body", "Send exactly one JSON object.")
	}
	return nil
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
	oldEvidence := map[inference.Key]*inference.Evidence{}
	for _, approval := range old.Approvals {
		oldEvidence[approval.Route] = approval.Evidence
	}
	for i := range desired.Approvals {
		e := desired.Approvals[i].Evidence
		if e == nil {
			continue
		}
		k := desired.Approvals[i].Route
		prev := oldEvidence[k]
		if prev != nil && *e == *prev {
			continue
		}
		if prev != nil && e.Revision <= prev.Revision {
			return inference.Registry{}, nil, inference.ErrConfig
		}
		e.Source, e.Verifier, e.CheckedAt = "admin", actor.UserID, now.UTC()
		if e.Route != k || e.ExpiresAt.IsZero() || !e.ExpiresAt.After(now) || e.EffectiveAt.IsZero() ||
			!e.ExpiresAt.After(e.EffectiveAt) {
			return inference.Registry{}, nil, inference.ErrConfig
		}
	}
	return desired, keys, desired.Validate()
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
	if err := strictPasuJSON(r, &input); err != nil {
		writeErr(w, err)
		return
	}
	store, err := a.inferenceStore()
	if err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	old, err := store.Current(r.Context())
	if err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	if old.Revision != input.ExpectedRevision {
		writeErr(w, pasuInferenceErr(inference.ErrStale))
		return
	}
	new, keys, err := preparePasuRegistry(old, pasuRegistryView{Revision: input.Revision, Connections: input.Connections, Approvals: input.Approvals}, input.Credentials, actor, a.now())
	if err == nil {
		err = store.Change(r.Context(), actor, input.ExpectedRevision, new, keys)
	}
	if err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, viewPasuRegistry(new, a.now()))
}

func (a *App) checkPasuConnection(w http.ResponseWriter, r *http.Request) {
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
	if err := strictPasuJSON(r, &input); err != nil {
		writeErr(w, err)
		return
	}
	store, err := a.inferenceStore()
	if err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	var c inference.Connection
	var credential string
	err = store.CheckConnection(r.Context(), actor, input.ConnectionID, input.Revision, func(v inference.Connection, k string) error {
		c, credential = v, k
		return nil
	})
	if err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	transport, err := a.pasuTransport(r.Context())
	if err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	ids, err := transport.Discover(r.Context(), c, credential)
	if err != nil && !errors.Is(err, inference.ErrProvider) {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	if ids == nil {
		ids = []string{}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"connection_id": c.ID, "revision": input.Revision, "models": ids, "checked_at": a.now().UTC(), "ok": err == nil})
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
	return doctender.PasuTransport{Timeout: duration}, nil
}

// callPasuInference is the single internal entry point for Pasu chat and bot
// runs. The owning service supplies authorize, bound to the current verified
// actor and exact context scope, not to a request-body classification or grant.
func (a *App) callPasuInference(ctx context.Context, req inference.Request, prompt doctender.Request, authorize func(context.Context, inference.Key, inference.DataClass) error) (doctender.Response, []inference.Attempt, error) {
	store, err := a.inferenceStore()
	if err != nil {
		return doctender.Response{}, nil, inference.ErrConfig
	}
	transport, err := a.pasuTransport(ctx)
	if err != nil {
		return doctender.Response{}, nil, err
	}
	var answer doctender.Response
	gateway := inference.Gateway{
		Current: store.Current, CheckGrant: authorize, Now: a.now,
		Send: func(ctx context.Context, d inference.Dispatch) ([]byte, error) {
			var key string
			if err := store.WithCredential(ctx, d, func(s string) error {
				key = s
				return nil
			}); err != nil {
				if errors.Is(err, inference.ErrDenied) {
					return nil, inference.ErrDenied
				}
				return nil, inference.ErrConfig
			}
			selected := inference.Key{ConnectionID: d.Connection.ID, ConnectionRevision: d.Connection.Revision, Model: d.Model, Operation: d.Operation}
			if err := authorize(ctx, selected, d.Class); err != nil {
				return nil, inference.ErrDenied
			}
			got, err := transport.Call(ctx, d, key, prompt)
			if err == nil {
				answer = got
			}
			return nil, err
		},
	}
	res, err := gateway.Call(ctx, req)
	if err != nil {
		return doctender.Response{}, res.Attempts, err
	}
	return answer, res.Attempts, nil
}
