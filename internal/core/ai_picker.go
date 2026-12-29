package core

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

type pasuChatModelOption struct {
	ConnectionID       string   `json:"connection_id"`
	Provider           string   `json:"provider"`
	Model              string   `json:"model"`
	ConnectionRevision int64    `json:"connection_revision"`
	Availability       string   `json:"availability"`
	Efforts            []string `json:"efforts"`
	// Controls names the settings that this connection takes for this model, such as
	// "temperature". An empty list means none.
	Controls []string `json:"controls"`
	// ConnectionName and ModelName are what a person reads.
	ConnectionName string `json:"connection_name"`
	ModelName      string `json:"model_name"`
	// Default marks the model that the administrator chose for this work.
	Default bool `json:"default"`
	// Assigned marks a model that does any job of the firm's.
	Assigned bool `json:"assigned"`
}

// pickerMissing is a connected provider that offers no model here, and why. The reasons are
// "no_models", "not_for_this" and "no_client_files".
type pickerMissing struct {
	Name   string `json:"connection_name"`
	Reason string `json:"reason"`
}

// pickerAsk is one opening of a model picker.
type pickerAsk struct {
	operation inference.Operation
	class     inference.DataClass
	job       string
	cursor    string
	size      int
	allow     pasuCatalogAccess
}

// aiPage is where an administrator connects providers and says what each may do.
const aiPage = "/admin?tab=ai"

// writePickerModels answers a model picker from the saved lists. The first page also asks
// every connection for its current list, all at once, and waits only briefly: a provider that
// is slow, or signed out, never keeps the others from showing. "refreshing" tells the screen
// to look once more.
func (a *App) writePickerModels(w http.ResponseWriter, r *http.Request, p domain.Principal, ask pickerAsk) {
	ctx := r.Context()
	approved, err := a.pasuApprovedModels(ctx, p, ask.operation, ask.class, ask.allow)
	if err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	refreshing := false
	if ask.cursor == "" {
		if refreshing, err = a.refreshPicker(ctx, p, approved, ask); err == nil {
			approved, err = a.pasuApprovedModels(ctx, p, ask.operation, ask.class, ask.allow)
		}
		if err != nil {
			writeErr(w, pasuInferenceErr(err))
			return
		}
	}
	registry, err := a.pickerRegistry(ctx)
	if err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	connections := make(map[string]inference.Connection, len(registry.Connections))
	for _, c := range registry.Connections {
		connections[c.ID] = c
	}
	does := func(job string, m pasuApprovedModel) bool {
		return registry.Jobs[job].ConnectionID == m.ConnectionID && registry.Jobs[job].Model == m.Model
	}
	out := make([]pasuChatModelOption, 0, len(approved))
	offers := map[string]bool{}
	for _, m := range approved {
		offers[m.ConnectionID] = true
		efforts := slices.Clone(m.Efforts)
		if efforts == nil {
			efforts = []string{}
		}
		out = append(out, pasuChatModelOption{
			ConnectionID:       m.ConnectionID,
			Provider:           string(connections[m.ConnectionID].Provider),
			Model:              m.Model,
			ConnectionRevision: int64(m.ConnectionRevision),
			Availability:       string(m.Availability),
			Efforts:            efforts,
			Controls:           pasuChatControls(connections[m.ConnectionID], m.Model),
			ConnectionName:     registry.Name(m.ConnectionID),
			ModelName:          cmp.Or(m.Name, m.Model),
			Default:            does(ask.job, m),
			Assigned:           slices.ContainsFunc(aiJobs(), func(job aiJobInfo) bool { return does(job.ID, m) }),
		})
	}
	missing := []pickerMissing{}
	for _, c := range registry.Connections {
		if c.Enabled && !offers[c.ID] {
			missing = append(missing, pickerMissing{Name: registry.Name(c.ID), Reason: aiMissing(registry, c, ask)})
		}
	}
	slices.SortFunc(missing, func(a, b pickerMissing) int { return strings.Compare(a.Name, b.Name) })
	manage := ""
	if p.HasRole(domain.RoleAdmin) {
		manage = aiPage
	}
	cursorFor := func(m pasuChatModelOption) string {
		raw, _ := json.Marshal([]any{m.ConnectionID, m.ConnectionRevision, m.Model})
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	slices.SortFunc(out, func(a, b pasuChatModelOption) int {
		return strings.Compare(cursorFor(a), cursorFor(b))
	})
	if ask.cursor != "" {
		out = slices.DeleteFunc(out, func(m pasuChatModelOption) bool { return cursorFor(m) <= ask.cursor })
	}
	var next any
	if len(out) > ask.size {
		out = out[:ask.size]
		next = cursorFor(out[len(out)-1])
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": out, "missing": missing, "refreshing": refreshing, "manage": manage,
		"page": map[string]any{"limit": ask.size, "next_cursor": next}})
}

// pickerLimit is the page size of a picker's list. A picker always reads the whole list, so
// it gets the longest pages allowed unless the caller asks for shorter ones.
func (a *App) pickerLimit(r *http.Request) (int, error) {
	if r.URL.Query().Get("limit") == "" {
		return a.intSetting(r.Context(), "api.max_page_size")
	}
	return a.pasuLimit(r)
}

// aiMissing says why a connected provider offers nothing in this picker.
func aiMissing(r inference.Registry, c inference.Connection, ask pickerAsk) string {
	reason := "not_for_this"
	for _, v := range r.Approvals {
		if v.Route.ConnectionID != c.ID || v.Route.ConnectionRevision != c.Revision || v.Route.Operation != ask.operation || !v.Approved {
			continue
		}
		if ask.class != inference.Protected || v.AllowProtected {
			return "no_models"
		}
		reason = "no_client_files"
	}
	return reason
}

// refreshPicker asks each connection that has models here for its current list. It reports
// whether any is still at it when the wait is over; those carry on and save what they find.
func (a *App) refreshPicker(ctx context.Context, p domain.Principal, approved []pasuApprovedModel, ask pickerAsk) (bool, error) {
	keys := map[string]inference.Key{}
	for _, m := range approved {
		if _, seen := keys[m.ConnectionID]; !seen {
			keys[m.ConnectionID] = m.Key
		}
	}
	saved := map[string]bool{} // the connections whose own list is known
	for _, m := range approved {
		saved[m.ConnectionID] = saved[m.ConnectionID] || m.Availability != inference.ModelUnknown
	}
	registry, err := a.pickerRegistry(ctx)
	if err != nil {
		return false, err
	}
	for _, v := range registry.Approvals {
		k := v.Route
		if _, seen := keys[k.ConnectionID]; seen || k.Operation != ask.operation || k.Model != inference.AnyModel {
			continue
		}
		// Nothing is saved for this connection yet. Its approval covers every model, so any
		// name stands for it.
		k.Model = "any"
		if _, _, err := registry.Evaluate(k, ask.class, a.now()); err == nil {
			keys[k.ConnectionID] = k
		}
	}
	asks := make([]func(context.Context), 0, len(keys))
	for _, k := range keys {
		if check, ok := a.pasuModelCatalog.LastCheck(k.ConnectionID, k.ConnectionRevision); ok && saved[k.ConnectionID] && a.now().Sub(check.CheckedAt) < domain.PickerListAge {
			continue
		}
		asks = append(asks, func(ctx context.Context) {
			if err := a.refreshPasuApprovedModelsForRoute(ctx, p, k, ask.class, ask.allow); err != nil {
				a.noteConnection(k.ConnectionID, err)
			}
		})
	}
	wait := domain.PickerRefreshWait
	if !slices.ContainsFunc(slices.Collect(maps.Keys(keys)), func(id string) bool { return !saved[id] }) {
		wait = time.Duration(none) // every connection has a list to show; a newer one follows
	}
	return a.meanwhile(ctx, wait, asks), nil
}

// meanwhile runs every ask at once and waits for them no longer than wait. It reports
// whether any is still running; those carry on after the request, until Close.
func (a *App) meanwhile(ctx context.Context, wait time.Duration, asks []func(context.Context)) bool {
	a.bgMu.Lock()
	if a.bgClosed || len(asks) == 0 {
		a.bgMu.Unlock()
		return false
	}
	late, cancel := context.WithTimeout(audit.Detach(context.WithoutCancel(ctx)), domain.PickerRefreshLimit)
	stop := context.AfterFunc(a.recoveryCtx, cancel)
	done := make(chan struct{})
	var each sync.WaitGroup
	for _, ask := range asks {
		spawn(&each, func() { ask(late) })
	}
	spawn(&a.recoveryWG, func() {
		each.Wait()
		stop()
		cancel()
		close(done)
	})
	a.bgMu.Unlock() // started; others may start their own work while this waits
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-done:
		return false
	case <-timer.C:
	case <-ctx.Done():
	}
	return true
}

func (a *App) pickerRegistry(ctx context.Context) (inference.Registry, error) {
	store, err := a.inferenceStore()
	if err != nil {
		return inference.Registry{}, err
	}
	return store.Current(ctx)
}
