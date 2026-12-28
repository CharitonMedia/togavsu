package core

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/access"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
	"github.com/CharitonMedia/togavsu/internal/pasutasks"
)

// Pasu assistant and worker runtime (PASU-07):
// - Default personal assistant auto-provisioned per user; users may create,
//   configure, and archive additional personal assistants within admin grants
//   and resource budgets (5-10 definitions is a sizing target with memory
//   warnings, not a hard-coded cap).
// - Admins create, configure, publish, and archive firm workers and shared
//   office assistants; users invoke published profiles without elevating
//   grants or altering admin defaults.
// - Per-user Model·Effort picker selection reuses PASU-06's exact catalog
//   semantics (inference.BotStage) and binds only the next newly submitted
//   turn, leaving admin defaults, grants, budgets, and queued/running work
//   untouched.

func (a *App) pasuBotRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/pasu/bots", a.pasuBotsList)
	m.HandleFunc("POST /api/v1/pasu/bots", a.pasuBotCreate)
	m.HandleFunc("GET /api/v1/pasu/bots/models", a.pasuBotModels)
	m.HandleFunc("GET /api/v1/pasu/bots/runtime", a.pasuBotRuntimeGet)
	m.HandleFunc("PUT /api/v1/pasu/bots/policy", a.pasuBotPolicyUpdate)
	m.HandleFunc("GET /api/v1/pasu/bots/runs", a.pasuBotRunsList)
	m.HandleFunc("GET /api/v1/pasu/bots/runs/{run_id}", a.pasuBotRunGet)
	m.HandleFunc("POST /api/v1/pasu/bots/runs/{run_id}/cancel", a.pasuBotRunCancel)
	m.HandleFunc("POST /api/v1/pasu/bots/runs/{run_id}/approve", a.pasuBotRunApprove)
	m.HandleFunc("POST /api/v1/pasu/bots/runs/{run_id}/resume", a.pasuBotRunResume)
	m.HandleFunc("POST /api/v1/pasu/bots/runs/{run_id}/retry", a.pasuBotRunRetry)
	m.HandleFunc("GET /api/v1/pasu/bots/icm", a.pasuBotICMList)
	m.HandleFunc("PUT /api/v1/pasu/bots/icm", a.pasuBotICMPut)
	m.HandleFunc("GET /api/v1/pasu/bots/{bot_id}", a.pasuBotGet)
	m.HandleFunc("PATCH /api/v1/pasu/bots/{bot_id}", a.pasuBotUpdate)
	m.HandleFunc("PUT /api/v1/pasu/bots/{bot_id}/selection", a.pasuBotSelectionPut)
	m.HandleFunc("POST /api/v1/pasu/bots/{bot_id}/runs", a.pasuBotRunStart)
}

func (a *App) pasuBotGuard(ctx context.Context, p domain.Principal, write bool) error {
	if err := pasutasks.RequireStaff(p); err != nil {
		return err
	}
	if p.Source == domain.SourceAPIToken {
		scope := "pasu_bots:read"
		if write {
			scope = "pasu_bots:write"
		}
		if !slices.Contains(p.Scopes, scope) {
			return domain.Forbidden("missing Pasu operation scope: " + scope)
		}
	}
	return pasu.Require(ctx, a.Settings, pasu.Bots)
}

func pasuBotCatalogAllow(_ context.Context, k inference.Key, class inference.DataClass) error {
	if k.Operation != inference.BotStage || (class != inference.General && class != inference.Protected) {
		return inference.ErrDenied
	}
	return nil
}

func pasuInt64String(v int64) string { return strconv.FormatInt(v, len("0123456789")) }

type pasuBotSelectionView struct {
	ConnectionID       string `json:"connection_id,omitempty"`
	ConnectionRevision int64  `json:"connection_revision,omitempty"`
	Model              string `json:"model,omitempty"`
	Effort             string `json:"effort,omitempty"`
	ConnectionName     string `json:"connection_name,omitempty"`
	ModelName          string `json:"model_name,omitempty"`
	Blocked            bool   `json:"blocked"`
}

type pasuBotView struct {
	ID                        domain.ID             `json:"id"`
	Version                   int64                 `json:"version"`
	Kind                      string                `json:"kind"`
	IsDefault                 bool                  `json:"is_default"`
	OwnerID                   domain.ID             `json:"owner_id"`
	Name                      string                `json:"name"`
	Role                      string                `json:"role,omitempty"`
	Description               string                `json:"description,omitempty"`
	Instructions              string                `json:"instructions,omitempty"`
	Published                 bool                  `json:"published"`
	Enabled                   bool                  `json:"enabled"`
	Archived                  bool                  `json:"archived"`
	ArchivedAt                string                `json:"archived_at,omitempty"`
	DefaultConnectionID       string                `json:"default_connection_id,omitempty"`
	DefaultConnectionRevision int64                 `json:"default_connection_revision,omitempty"`
	DefaultModel              string                `json:"default_model,omitempty"`
	DefaultEffort             string                `json:"default_effort,omitempty"`
	AllowedTools              []string              `json:"allowed_tools"`
	AllowedScopes             []string              `json:"allowed_scopes"`
	EffectiveTools            []string              `json:"effective_tools"`
	EffectiveScopes           []string              `json:"effective_scopes"`
	EffectiveReadNamespaces   []string              `json:"effective_read_namespaces"`
	EffectiveWriteNamespaces  []string              `json:"effective_write_namespaces"`
	BackgroundGrant           bool                  `json:"background_grant"`
	MaxTokens                 int                   `json:"max_tokens"`
	MaxRunSeconds             int                   `json:"max_run_seconds"`
	Selection                 *pasuBotSelectionView `json:"selection,omitempty"`
	CreatedAt                 string                `json:"created_at"`
	UpdatedAt                 string                `json:"updated_at"`
}

func (a *App) pasuBotViewOf(ctx context.Context, p domain.Principal, rows *pasuBotStore, rec pasuBotRecord, includeSelection bool) pasuBotView {
	tools := slices.Clone(rec.AllowedTools)
	if tools == nil {
		tools = []string{}
	}
	scopes := slices.Clone(rec.AllowedScopes)
	if scopes == nil {
		scopes = []string{}
	}
	v := pasuBotView{
		ID:                        rec.ID,
		Version:                   rec.Version,
		Kind:                      rec.Kind,
		IsDefault:                 rec.IsDefault,
		OwnerID:                   rec.OwnerID,
		Name:                      rec.Name,
		Role:                      rec.Role,
		Description:               rec.Description,
		Instructions:              rec.Instructions,
		Published:                 rec.Published,
		Enabled:                   rec.Enabled,
		Archived:                  rec.Archived,
		DefaultConnectionID:       rec.DefaultConnectionID,
		DefaultConnectionRevision: rec.DefaultConnectionRevision,
		DefaultModel:              rec.DefaultModel,
		DefaultEffort:             rec.DefaultEffort,
		AllowedTools:              tools,
		AllowedScopes:             scopes,
		EffectiveTools:            []string{},
		EffectiveScopes:           []string{},
		EffectiveReadNamespaces:   []string{},
		EffectiveWriteNamespaces:  []string{},
		BackgroundGrant:           rec.BackgroundGrant,
		MaxTokens:                 rec.MaxTokens,
		MaxRunSeconds:             rec.MaxRunSeconds,
		CreatedAt:                 domain.FormatUTC(time.UnixMicro(rec.CreatedAt)),
		UpdatedAt:                 domain.FormatUTC(time.UnixMicro(rec.UpdatedAt)),
	}
	if rec.ArchivedAt > int64(none) {
		v.ArchivedAt = domain.FormatUTC(time.UnixMicro(rec.ArchivedAt))
	}
	if pol, pErr := rows.getPolicy(ctx); pErr == nil {
		v.EffectiveReadNamespaces, v.EffectiveWriteNamespaces = a.pasuBotEffectiveNamespaces(ctx, p, rec, pol)
		v.EffectiveTools = pasuBotCallerEffectiveTools(rec, pol, v.EffectiveReadNamespaces, v.EffectiveWriteNamespaces)
		v.EffectiveScopes = pasuBotEffectiveScopes(rec, pol)
	}
	if includeSelection {
		sel := pasuBotPickerSelection{
			ConnectionID:       rec.DefaultConnectionID,
			ConnectionRevision: rec.DefaultConnectionRevision,
			Model:              rec.DefaultModel,
			Effort:             rec.DefaultEffort,
		}
		selectionErr := false
		if saved, found, err := rows.getUserSelection(ctx, p.UserID, rec.ID); err != nil {
			selectionErr = true
		} else if found {
			sel = saved
		}
		sel = a.aiSelection(ctx, aiJobAssistant, sel)
		class := inference.General
		if pol, pErr := rows.getPolicy(ctx); pErr != nil {
			selectionErr = true
		} else if effClass, cErr := a.pasuBotEffectiveClass(ctx, p, rec, pol, ""); cErr != nil {
			selectionErr = true
		} else {
			class = effClass
		}
		sv := pasuBotSelectionView{
			ConnectionID:       sel.ConnectionID,
			ConnectionRevision: sel.ConnectionRevision,
			Model:              sel.Model,
			Effort:             sel.Effort,
			Blocked:            selectionErr || a.pasuBotSelectionBlocked(ctx, p, class, sel),
		}
		sv.ConnectionName, sv.ModelName = a.aiNames(ctx, sel.ConnectionID, sel.Model)
		v.Selection = &sv
	}
	return v
}

// pasuBotEffectiveClass computes the effective inference classification for a
// bot turn using the same matter and inherited ICM provenance rules as run
// admission.
func (a *App) pasuBotEffectiveClass(ctx context.Context, p domain.Principal, bot pasuBotRecord, pol pasuBotPolicy, matterID string) (inference.DataClass, error) {
	class := inference.General
	if matterID != "" {
		class = inference.Protected
	}
	effTools := pasuBotIntersect(bot.AllowedTools, pol.AllowedTools)
	effScopes := pasuBotIntersect(bot.AllowedScopes, pol.AllowedScopes)
	probe := pasuBotRunRecord{
		ActorID:       p.UserID,
		MatterID:      matterID,
		AllowedTools:  effTools,
		AllowedScopes: effScopes,
	}
	_, icmClass, err := a.pasuBotICMContext(ctx, p, bot, pol, probe)
	if err != nil {
		return "", err
	}
	if icmClass == inference.Protected {
		class = inference.Protected
	}
	return class, nil
}

func (a *App) pasuBotSelectionBlocked(ctx context.Context, p domain.Principal, class inference.DataClass, sel pasuBotPickerSelection) bool {
	if sel.ConnectionID == "" || sel.Model == "" {
		return false
	}
	if sel.ConnectionRevision <= int64(none) {
		return true
	}
	approved, err := a.pasuApprovedModels(ctx, p, inference.BotStage, class, pasuBotCatalogAllow)
	if err != nil {
		return true
	}
	for _, m := range approved {
		if m.ConnectionID == sel.ConnectionID && m.Model == sel.Model && m.ConnectionRevision == uint64(sel.ConnectionRevision) {
			if m.Availability == inference.ModelUnavailable {
				return true
			}
			if sel.Effort != "" && !slices.Contains(m.Efforts, sel.Effort) {
				return true
			}
			return false
		}
	}
	return true
}

func (a *App) pasuBotVisible(p domain.Principal, rec pasuBotRecord) bool {
	return pasuBotIndexVisible(p, pasuBotIndexEntry{Kind: rec.Kind, OwnerID: rec.OwnerID, Published: rec.Published})
}

func pasuBotIndexVisible(p domain.Principal, rec pasuBotIndexEntry) bool {
	if rec.Kind == "personal" {
		return rec.OwnerID == p.UserID
	}
	if rec.Kind == "firm" {
		if pasuChatIsAdmin(p) {
			return true
		}
		return rec.Published
	}
	return false
}

func pasuBotEffectiveTools(bot pasuBotRecord, pol pasuBotPolicy) []string {
	out := pasuBotIntersect(bot.AllowedTools, pol.AllowedTools)
	if out == nil {
		return []string{}
	}
	return out
}

// pasuBotCallerEffectiveTools keeps grant/policy tools that this caller can
// actually use. icm.write is omitted when the caller has no write namespace,
// and icm.read is omitted when the caller has no read namespace.
func pasuBotCallerEffectiveTools(bot pasuBotRecord, pol pasuBotPolicy, read, write []string) []string {
	tools := pasuBotEffectiveTools(bot, pol)
	out := make([]string, 0, len(tools))
	for _, tool := range tools {
		if tool == "icm.write" && len(write) == 0 {
			continue
		}
		if tool == "icm.read" && len(read) == 0 {
			continue
		}
		out = append(out, tool)
	}
	return out
}

func pasuBotEffectiveScopes(bot pasuBotRecord, pol pasuBotPolicy) []string {
	out := pasuBotIntersect(bot.AllowedScopes, pol.AllowedScopes)
	if out == nil {
		return []string{}
	}
	return out
}

// pasuBotEffectiveNamespaces reports the ICM namespaces this caller can read or
// write through the bot after intersecting bot grants, firm policy, and live
// caller permission. Write still requires a later human approval.
func (a *App) pasuBotEffectiveNamespaces(ctx context.Context, p domain.Principal, bot pasuBotRecord, pol pasuBotPolicy) (read, write []string) {
	read = []string{}
	write = []string{}
	effTools := pasuBotEffectiveTools(bot, pol)
	effScopes := pasuBotEffectiveScopes(bot, pol)
	if slices.Contains(effTools, "icm.read") {
		firmRead := slices.Contains(effScopes, "firm") || (bot.Kind == "personal" && slices.Contains(pol.AllowedScopes, "firm"))
		if firmRead {
			read = append(read, "firm")
		}
		if slices.Contains(effScopes, "user") {
			read = append(read, "user")
		}
		if slices.Contains(effScopes, "matter") {
			read = append(read, "matter")
		}
		read = append(read, "run")
	}
	if slices.Contains(effTools, "icm.write") {
		for _, ns := range []string{"user", "matter", "firm"} {
			if !slices.Contains(effScopes, ns) {
				continue
			}
			if ns == "matter" {
				write = append(write, ns)
				continue
			}
			if _, err := a.pasuBotICMScope(ctx, p, ns, "", true); err == nil {
				write = append(write, ns)
			}
		}
	}
	return read, write
}

func (a *App) pasuBotCanEdit(p domain.Principal, rec pasuBotRecord) bool {
	if rec.Kind == "personal" {
		return rec.OwnerID == p.UserID
	}
	return rec.Kind == "firm" && pasuChatIsAdmin(p)
}

func (a *App) pasuBotMemoryMetrics() (heapBytes, sysBytes uint64, goroutines int) {
	if a.pasuBots != nil && a.pasuBots.memBytes != nil {
		b := a.pasuBots.memBytes()
		return b, b, runtime.NumGoroutine()
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapAlloc, ms.Sys, runtime.NumGoroutine()
}

func (a *App) pasuBotWarnings(pol pasuBotPolicy, activeDefs int) []string {
	warnings := []string{}
	heapBytes, sysBytes, _ := a.pasuBotMemoryMetrics()
	heapMB := int(heapBytes / uint64(domain.PasuBotBytesPerMiB))
	sysMB := int(sysBytes / uint64(domain.PasuBotBytesPerMiB))
	if pol.MemoryWarnMB > none && (heapMB >= pol.MemoryWarnMB || sysMB >= pol.MemoryBudgetMB) {
		warnings = append(warnings, "runtime memory pressure is above the configured warning threshold; excess bot runs will queue behind active slots")
	}
	if pol.MaxPersonalBotsWarning > none && activeDefs > pol.MaxPersonalBotsWarning {
		warnings = append(warnings, "logical bot definition count exceeds the recommended sizing target; idle definitions stay lightweight without dedicated processes")
	}
	return warnings
}

// pasuBotIsLocalConnection reports whether connID names a local inference
// connection in the current registry.
func (a *App) pasuBotIsLocalConnection(ctx context.Context, connID string) (bool, error) {
	if connID == "" {
		return false, nil
	}
	store, err := a.inferenceStoreForContext(ctx)
	if err != nil {
		return false, err
	}
	reg, err := store.Current(ctx)
	if err != nil {
		return false, err
	}
	for _, c := range reg.Connections {
		if c.ID == connID {
			return c.Provider == inference.Local, nil
		}
	}
	return false, nil
}

// pasuBotLocalConnections returns the set of configured local inference
// connection IDs from the current registry.
func (a *App) pasuBotLocalConnections(ctx context.Context) (map[string]bool, error) {
	store, err := a.inferenceStoreForContext(ctx)
	if err != nil {
		return nil, err
	}
	reg, err := store.Current(ctx)
	if err != nil {
		return nil, err
	}
	local := make(map[string]bool, len(reg.Connections))
	for _, c := range reg.Connections {
		if c.Provider == inference.Local {
			local[c.ID] = true
		}
	}
	return local, nil
}

// pasuBotEffectiveMaxJobs computes the active concurrency ceiling from
// MaxConcurrentJobs, MaxCPUPercent, and (for local routes) VRAMBudgetMB.
func (a *App) pasuBotEffectiveMaxJobs(pol pasuBotPolicy, isLocal bool) int {
	maxJobs := pol.MaxConcurrentJobs
	if maxJobs < domain.PasuBotMinConcurrentJobs {
		maxJobs = domain.PasuBotDefaultConcurrentJobs
	}
	if pol.MaxCPUPercent >= domain.PasuBotMinCPUPercent && pol.MaxCPUPercent < domain.PasuBotMaxCPUPercent {
		cpuSlots := (runtime.NumCPU() * pol.MaxCPUPercent) / domain.PasuBotMaxCPUPercent
		if cpuSlots < domain.PasuBotMinConcurrentJobs {
			cpuSlots = domain.PasuBotMinConcurrentJobs
		}
		scaled := (maxJobs * pol.MaxCPUPercent) / domain.PasuBotMaxCPUPercent
		if scaled < domain.PasuBotMinConcurrentJobs {
			scaled = domain.PasuBotMinConcurrentJobs
		}
		if cpuSlots < maxJobs {
			maxJobs = cpuSlots
		}
		if scaled < maxJobs {
			maxJobs = scaled
		}
	}
	if isLocal && pol.VRAMBudgetMB > none && pol.VRAMBudgetMB < domain.PasuBotDefaultVRAMMB && maxJobs > domain.PasuBotMinConcurrentJobs {
		maxJobs = domain.PasuBotMinConcurrentJobs
	}
	return maxJobs
}

// pasuBotCheckResourceBudgets enforces the firm's configured memory and VRAM
// budgets before admitting or dispatching bot/specialist work.
func (a *App) pasuBotCheckResourceBudgets(ctx context.Context, pol pasuBotPolicy, connID string) (int, error) {
	heapBytes, _, _ := a.pasuBotMemoryMetrics()
	heapMB := int(heapBytes / uint64(domain.PasuBotBytesPerMiB))
	if pol.MemoryBudgetMB > none && heapMB >= pol.MemoryBudgetMB {
		return none, domain.Conflict("bot runtime memory usage exceeds configured memory_budget_mb")
	}
	isLocal, err := a.pasuBotIsLocalConnection(ctx, connID)
	if err != nil {
		return none, err
	}
	if isLocal && pol.VRAMBudgetMB <= none {
		return none, domain.Conflict("local model dispatch is blocked while vram_budget_mb is 0")
	}
	return a.pasuBotEffectiveMaxJobs(pol, isLocal), nil
}

func (a *App) pasuBotsList(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuBotGuard(r.Context(), p, false); err != nil {
		writeErr(w, err)
		return
	}
	q := r.URL.Query()
	includeArchived := q.Get("include_archived") == "true"
	cursorID := domain.ID(q.Get("cursor"))
	size, err := a.pasuLimit(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	rows, err := a.pasuBotRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	pol, err := rows.getPolicy(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	// Auto-provision one default personal assistant for every staff user.
	if _, err := rows.ensureDefaultPersonal(r.Context(), p.UserID, pol); err != nil {
		writeErr(w, err)
		return
	}
	entries, err := rows.getIndex(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	pastCursor := cursorID == ""
	out := make([]pasuBotView, 0, len(entries))
	for _, e := range entries {
		if !pastCursor {
			if e.ID == cursorID {
				pastCursor = true
			}
			continue
		}
		if e.Archived && !includeArchived {
			continue
		}
		rec, found, err := rows.getBot(r.Context(), e.ID)
		if err != nil {
			writeErr(w, err)
			return
		}
		if !found || !a.pasuBotVisible(p, rec) {
			continue
		}
		out = append(out, a.pasuBotViewOf(r.Context(), p, rows, rec, true))
		if len(out) == size {
			break
		}
	}
	pasuResult(w, map[string]any{"bots": out}, nil)
}

func (a *App) pasuBotCreate(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuBotGuard(r.Context(), p, true); err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Kind                      string   `json:"kind"`
		Name                      string   `json:"name"`
		Role                      string   `json:"role"`
		Description               string   `json:"description"`
		Instructions              string   `json:"instructions"`
		Published                 bool     `json:"published"`
		DefaultConnectionID       string   `json:"default_connection_id"`
		DefaultConnectionRevision int64    `json:"default_connection_revision"`
		DefaultModel              string   `json:"default_model"`
		DefaultEffort             string   `json:"default_effort"`
		AllowedTools              []string `json:"allowed_tools"`
		AllowedScopes             []string `json:"allowed_scopes"`
		BackgroundGrant           bool     `json:"background_grant"`
		MaxTokens                 int      `json:"max_tokens"`
		MaxRunSeconds             int      `json:"max_run_seconds"`
	}
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	kind := in.Kind
	if kind == "" {
		kind = "personal"
	}
	if kind != "personal" && kind != "firm" {
		writeErr(w, domain.Invalid("kind", "choose personal or firm"))
		return
	}
	isAdmin := pasuChatIsAdmin(p)
	if kind == "firm" && !isAdmin {
		writeErr(w, domain.Forbidden("only firm administrators can create or publish firm workers"))
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || len([]rune(name)) > domain.PasuBotNameMaxChars {
		writeErr(w, domain.Invalid("name", "supply a bot name up to 120 characters"))
		return
	}
	if len([]rune(in.Role)) > domain.PasuBotRoleMaxChars ||
		len([]rune(in.Description)) > domain.PasuBotDescMaxChars ||
		len([]rune(in.Instructions)) > domain.PasuBotInstructionsMaxChars {
		writeErr(w, domain.Invalid("instructions", "bot description or instructions exceed length limits"))
		return
	}
	rows, err := a.pasuBotRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	pol, err := rows.getPolicy(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	tools := in.AllowedTools
	if tools == nil {
		tools = slices.Clone(pol.AllowedTools)
	}
	validTools, err := pasuBotValidateTools(tools, pol.AllowedTools, isAdmin)
	if err != nil {
		writeErr(w, err)
		return
	}
	scopes := in.AllowedScopes
	if scopes == nil {
		if kind == "firm" {
			scopes = []string{"firm", "matter"}
		} else {
			scopes = pasuBotIntersect([]string{"user", "matter"}, pol.AllowedScopes)
		}
	}
	validScopes, err := pasuBotValidateScopes(scopes, pol.AllowedScopes, isAdmin, kind)
	if err != nil {
		writeErr(w, err)
		return
	}
	if in.BackgroundGrant && !pol.AllowBackground {
		writeErr(w, domain.Forbidden("background runs are disabled by firm bot policy"))
		return
	}
	maxTokens := in.MaxTokens
	if maxTokens <= none {
		maxTokens = pol.MaxTokensPerRun
	}
	if maxTokens > pol.MaxTokensPerRun {
		if !isAdmin {
			writeErr(w, domain.Forbidden("requested token budget exceeds firm policy"))
			return
		}
		maxTokens = pol.MaxTokensPerRun
	}
	maxSeconds := in.MaxRunSeconds
	if maxSeconds <= none {
		maxSeconds = pol.MaxRunSeconds
	}
	if maxSeconds > pol.MaxRunSeconds {
		if !isAdmin {
			writeErr(w, domain.Forbidden("requested run time budget exceeds firm policy"))
			return
		}
		maxSeconds = pol.MaxRunSeconds
	}
	if (in.DefaultConnectionID != "") != (in.DefaultModel != "") {
		writeErr(w, domain.Invalid("default_model", "supply both default_connection_id and default_model together"))
		return
	}
	if in.DefaultConnectionID != "" && in.DefaultConnectionRevision <= int64(none) {
		writeErr(w, domain.Invalid("default_connection_revision", "supply the exact approved connection revision"))
		return
	}
	id, err := domain.NewID()
	if err != nil {
		writeErr(w, err)
		return
	}
	at := domain.UnixMicroUTC(a.now())
	rec := pasuBotRecord{
		ID:                        id,
		Version:                   int64(domain.PasuBotVersionInitial),
		Kind:                      kind,
		OwnerID:                   p.UserID,
		Name:                      name,
		Role:                      strings.TrimSpace(in.Role),
		Description:               strings.TrimSpace(in.Description),
		Instructions:              in.Instructions,
		Published:                 kind == "firm" && in.Published,
		Enabled:                   true,
		DefaultConnectionID:       in.DefaultConnectionID,
		DefaultConnectionRevision: in.DefaultConnectionRevision,
		DefaultModel:              in.DefaultModel,
		DefaultEffort:             in.DefaultEffort,
		AllowedTools:              validTools,
		AllowedScopes:             validScopes,
		BackgroundGrant:           in.BackgroundGrant,
		MaxTokens:                 maxTokens,
		MaxRunSeconds:             maxSeconds,
		CreatedBy:                 p.UserID,
		CreatedAt:                 at,
		UpdatedAt:                 at,
	}
	activeCount, err := rows.createBot(r.Context(), p.UserID, rec)
	if err != nil {
		writeErr(w, err)
		return
	}
	warnings := a.pasuBotWarnings(pol, activeCount)
	writeJSON(w, http.StatusCreated, map[string]any{
		"bot":      a.pasuBotViewOf(r.Context(), p, rows, rec, true),
		"warnings": warnings,
	})
}

func (a *App) pasuBotGet(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuBotGuard(r.Context(), p, false); err != nil {
		writeErr(w, err)
		return
	}
	id := pasuID(r, "bot_id")
	rows, err := a.pasuBotRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	rec, found, err := rows.getBot(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !found || !a.pasuBotVisible(p, rec) {
		writeErr(w, domain.NotFound("bot"))
		return
	}
	pasuResult(w, a.pasuBotViewOf(r.Context(), p, rows, rec, true), nil)
}

func (a *App) pasuBotUpdate(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuBotGuard(r.Context(), p, true); err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Version                   int64           `json:"version"`
		Name                      json.RawMessage `json:"name"`
		Role                      json.RawMessage `json:"role"`
		Description               json.RawMessage `json:"description"`
		Instructions              json.RawMessage `json:"instructions"`
		Published                 json.RawMessage `json:"published"`
		Enabled                   json.RawMessage `json:"enabled"`
		Archived                  json.RawMessage `json:"archived"`
		DefaultConnectionID       json.RawMessage `json:"default_connection_id"`
		DefaultConnectionRevision json.RawMessage `json:"default_connection_revision"`
		DefaultModel              json.RawMessage `json:"default_model"`
		DefaultEffort             json.RawMessage `json:"default_effort"`
		AllowedTools              json.RawMessage `json:"allowed_tools"`
		AllowedScopes             json.RawMessage `json:"allowed_scopes"`
		BackgroundGrant           json.RawMessage `json:"background_grant"`
		MaxTokens                 json.RawMessage `json:"max_tokens"`
		MaxRunSeconds             json.RawMessage `json:"max_run_seconds"`
	}
	if _, err := decodePasu(r, &in, "name", "role", "description", "instructions", "published", "enabled", "archived",
		"default_connection_id", "default_connection_revision", "default_model", "default_effort",
		"allowed_tools", "allowed_scopes", "background_grant", "max_tokens", "max_run_seconds"); err != nil {
		writeErr(w, err)
		return
	}
	id := pasuID(r, "bot_id")
	rows, err := a.pasuBotRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	pol, err := rows.getPolicy(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	isAdmin := pasuChatIsAdmin(p)
	updated, err := rows.mutateBot(r.Context(), p.UserID, id, func(rec *pasuBotRecord) error {
		if !a.pasuBotVisible(p, *rec) {
			return domain.NotFound("bot")
		}
		if !a.pasuBotCanEdit(p, *rec) {
			return domain.Forbidden("only the owner or a firm administrator can modify this bot")
		}
		if in.Version != rec.Version {
			return domain.Conflict("bot definition changed; reload the current version and retry")
		}
		if len(in.Name) > 0 && !bytesEqual(in.Name, []byte("null")) {
			var v string
			if json.Unmarshal(in.Name, &v) != nil || strings.TrimSpace(v) == "" || len([]rune(v)) > domain.PasuBotNameMaxChars {
				return domain.Invalid("name", "supply a valid bot name")
			}
			rec.Name = strings.TrimSpace(v)
		}
		if len(in.Role) > 0 && !bytesEqual(in.Role, []byte("null")) {
			var v string
			if json.Unmarshal(in.Role, &v) != nil || len([]rune(v)) > domain.PasuBotRoleMaxChars {
				return domain.Invalid("role", "role is too long")
			}
			rec.Role = strings.TrimSpace(v)
		}
		if len(in.Description) > 0 && !bytesEqual(in.Description, []byte("null")) {
			var v string
			if json.Unmarshal(in.Description, &v) != nil || len([]rune(v)) > domain.PasuBotDescMaxChars {
				return domain.Invalid("description", "description is too long")
			}
			rec.Description = strings.TrimSpace(v)
		}
		if len(in.Instructions) > 0 && !bytesEqual(in.Instructions, []byte("null")) {
			var v string
			if json.Unmarshal(in.Instructions, &v) != nil || len([]rune(v)) > domain.PasuBotInstructionsMaxChars {
				return domain.Invalid("instructions", "instructions are too long")
			}
			rec.Instructions = v
		}
		if len(in.Published) > 0 && !bytesEqual(in.Published, []byte("null")) {
			var v bool
			if json.Unmarshal(in.Published, &v) != nil {
				return domain.Invalid("published", "supply true or false")
			}
			if rec.Kind != "firm" || !isAdmin {
				return domain.Forbidden("only firm administrators can publish firm workers")
			}
			rec.Published = v
		}
		if len(in.Enabled) > 0 && !bytesEqual(in.Enabled, []byte("null")) {
			var v bool
			if json.Unmarshal(in.Enabled, &v) != nil {
				return domain.Invalid("enabled", "supply true or false")
			}
			rec.Enabled = v
		}
		if len(in.Archived) > 0 && !bytesEqual(in.Archived, []byte("null")) {
			var v bool
			if json.Unmarshal(in.Archived, &v) != nil {
				return domain.Invalid("archived", "supply true or false")
			}
			if v && !rec.Archived {
				rec.Archived = true
				rec.Enabled = false
				rec.ArchivedAt = domain.UnixMicroUTC(a.now())
			} else if !v && rec.Archived {
				rec.Archived = false
				rec.ArchivedAt = int64(none)
			}
		}
		if len(in.DefaultConnectionID) > 0 && !bytesEqual(in.DefaultConnectionID, []byte("null")) {
			var v string
			if json.Unmarshal(in.DefaultConnectionID, &v) != nil {
				return domain.Invalid("default_connection_id", "supply a string")
			}
			rec.DefaultConnectionID = v
		}
		if len(in.DefaultConnectionRevision) > 0 && !bytesEqual(in.DefaultConnectionRevision, []byte("null")) {
			var v int64
			if json.Unmarshal(in.DefaultConnectionRevision, &v) != nil || v < int64(none) {
				return domain.Invalid("default_connection_revision", "supply a valid revision")
			}
			rec.DefaultConnectionRevision = v
		}
		if len(in.DefaultModel) > 0 && !bytesEqual(in.DefaultModel, []byte("null")) {
			var v string
			if json.Unmarshal(in.DefaultModel, &v) != nil {
				return domain.Invalid("default_model", "supply a string")
			}
			rec.DefaultModel = v
		}
		if len(in.DefaultEffort) > 0 && !bytesEqual(in.DefaultEffort, []byte("null")) {
			var v string
			if json.Unmarshal(in.DefaultEffort, &v) != nil {
				return domain.Invalid("default_effort", "supply a string")
			}
			rec.DefaultEffort = v
		}
		if len(in.AllowedTools) > 0 && !bytesEqual(in.AllowedTools, []byte("null")) {
			var req []string
			if json.Unmarshal(in.AllowedTools, &req) != nil {
				return domain.Invalid("allowed_tools", "supply an array of tool names")
			}
			valid, err := pasuBotValidateTools(req, pol.AllowedTools, isAdmin)
			if err != nil {
				return err
			}
			rec.AllowedTools = valid
		}
		if len(in.AllowedScopes) > 0 && !bytesEqual(in.AllowedScopes, []byte("null")) {
			var req []string
			if json.Unmarshal(in.AllowedScopes, &req) != nil {
				return domain.Invalid("allowed_scopes", "supply an array of scope names")
			}
			valid, err := pasuBotValidateScopes(req, pol.AllowedScopes, isAdmin, rec.Kind)
			if err != nil {
				return err
			}
			rec.AllowedScopes = valid
		}
		if len(in.BackgroundGrant) > 0 && !bytesEqual(in.BackgroundGrant, []byte("null")) {
			var v bool
			if json.Unmarshal(in.BackgroundGrant, &v) != nil {
				return domain.Invalid("background_grant", "supply true or false")
			}
			if v && !pol.AllowBackground {
				return domain.Forbidden("background runs are disabled by firm bot policy")
			}
			rec.BackgroundGrant = v
		}
		if len(in.MaxTokens) > 0 && !bytesEqual(in.MaxTokens, []byte("null")) {
			var v int
			if json.Unmarshal(in.MaxTokens, &v) != nil || v < domain.PasuBotMinMaxTokens || v > pol.MaxTokensPerRun {
				return domain.Forbidden("max_tokens exceeds firm policy bounds")
			}
			rec.MaxTokens = v
		}
		if len(in.MaxRunSeconds) > 0 && !bytesEqual(in.MaxRunSeconds, []byte("null")) {
			var v int
			if json.Unmarshal(in.MaxRunSeconds, &v) != nil || v < domain.PasuBotMinRunSeconds || v > pol.MaxRunSeconds {
				return domain.Forbidden("max_run_seconds exceeds firm policy bounds")
			}
			rec.MaxRunSeconds = v
		}
		rec.Version++
		rec.UpdatedAt = domain.UnixMicroUTC(a.now())
		return nil
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	pasuResult(w, a.pasuBotViewOf(r.Context(), p, rows, *updated, true), nil)
}

// pasuBotSelectionPut persists the caller's next-turn Model·Effort choice for
// one visible bot without altering admin worker defaults, published profiles,
// grants, resource budgets, or any queued/running work.
func (a *App) pasuBotSelectionPut(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuBotGuard(r.Context(), p, true); err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		ConnectionID       string `json:"connection_id"`
		ConnectionRevision int64  `json:"connection_revision"`
		Model              string `json:"model"`
		Effort             string `json:"effort"`
	}
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if (in.ConnectionID != "") != (in.Model != "") {
		writeErr(w, domain.Invalid("model", "supply both connection_id and model, or leave both empty"))
		return
	}
	if in.ConnectionID != "" && in.ConnectionRevision <= int64(none) {
		writeErr(w, domain.Invalid("connection_revision", "supply the connection revision the picker showed"))
		return
	}
	id := pasuID(r, "bot_id")
	rows, err := a.pasuBotRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	rec, found, err := rows.getBot(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !found || !a.pasuBotVisible(p, rec) {
		writeErr(w, domain.NotFound("bot"))
		return
	}
	sel := pasuBotPickerSelection{
		ConnectionID:       in.ConnectionID,
		ConnectionRevision: in.ConnectionRevision,
		Model:              in.Model,
		Effort:             in.Effort,
	}
	if err := rows.putUserSelection(r.Context(), p.UserID, rec.ID, sel); err != nil {
		writeErr(w, err)
		return
	}
	blocked := false
	if pol, pErr := rows.getPolicy(r.Context()); pErr != nil {
		blocked = true
	} else if class, cErr := a.pasuBotEffectiveClass(r.Context(), p, rec, pol, ""); cErr != nil {
		blocked = true
	} else {
		blocked = a.pasuBotSelectionBlocked(r.Context(), p, class, sel)
	}
	connection, model := a.aiNames(r.Context(), sel.ConnectionID, sel.Model)
	pasuResult(w, pasuBotSelectionView{
		ConnectionName:     connection,
		ModelName:          model,
		ConnectionID:       sel.ConnectionID,
		ConnectionRevision: sel.ConnectionRevision,
		Model:              sel.Model,
		Effort:             sel.Effort,
		Blocked:            blocked,
	}, nil)
}

// pasuBotModels serves the shared Model·Effort picker options for bot turns
// (inference.BotStage), refreshing approved provider metadata on picker open.
func (a *App) pasuBotModels(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuBotGuard(r.Context(), p, false); err != nil {
		writeErr(w, err)
		return
	}
	size, err := a.pasuLimit(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	cursor := r.URL.Query().Get("cursor")
	if cursor != "" {
		if len(cursor) > domain.PasuChatCursorMaxBytes {
			writeErr(w, domain.Invalid("cursor", "invalid model cursor"))
			return
		}
		if _, err := base64.RawURLEncoding.DecodeString(cursor); err != nil {
			writeErr(w, domain.Invalid("cursor", "invalid model cursor"))
			return
		}
	}
	class := inference.General
	matterID := ""
	if raw := r.URL.Query().Get("matter_id"); raw != "" {
		parsed := domain.ID(raw)
		gate := access.Gate{Policy: a.Practice.Policy}
		if err := gate.VisibleMatter(r.Context(), p, parsed); err != nil {
			writeErr(w, domain.NotFound("matter"))
			return
		}
		matterID = string(parsed)
		class = inference.Protected
	}
	if raw := r.URL.Query().Get("bot_id"); raw != "" {
		botID, err := domain.ParseID(raw)
		if err != nil {
			writeErr(w, domain.NotFound("bot"))
			return
		}
		rows, err := a.pasuBotRows()
		if err != nil {
			writeErr(w, err)
			return
		}
		pol, err := rows.getPolicy(r.Context())
		if err != nil {
			writeErr(w, err)
			return
		}
		bot, found, err := rows.getBot(r.Context(), botID)
		if err != nil {
			writeErr(w, err)
			return
		}
		if !found || !a.pasuBotVisible(p, bot) {
			writeErr(w, domain.NotFound("bot"))
			return
		}
		effClass, err := a.pasuBotEffectiveClass(r.Context(), p, bot, pol, matterID)
		if err != nil {
			writeErr(w, err)
			return
		}
		class = effClass
	}
	approved, err := a.pasuApprovedModels(r.Context(), p, inference.BotStage, class, pasuBotCatalogAllow)
	if err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	if cursor == "" {
		refreshed := make(map[string]bool, len(approved))
		for _, m := range approved {
			if refreshed[m.ConnectionID] {
				continue
			}
			refreshed[m.ConnectionID] = true
			if err := a.refreshPasuApprovedModelsForRoute(r.Context(), p, m.Key, class, pasuBotCatalogAllow); err != nil && !errors.Is(err, inference.ErrProvider) {
				writeErr(w, pasuInferenceErr(err))
				return
			}
		}
		approved, err = a.pasuApprovedModels(r.Context(), p, inference.BotStage, class, pasuBotCatalogAllow)
		if err != nil {
			writeErr(w, pasuInferenceErr(err))
			return
		}
	}
	store, err := a.inferenceStore()
	if err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	registry, err := store.Current(r.Context())
	if err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	providers := make(map[string]string, len(registry.Connections))
	for _, c := range registry.Connections {
		providers[c.ID] = string(c.Provider)
	}
	out := make([]pasuChatModelOption, 0, len(approved))
	for _, m := range approved {
		efforts := slices.Clone(m.Efforts)
		if efforts == nil {
			efforts = []string{}
		}
		out = append(out, pasuChatModelOption{
			ConnectionID:       m.ConnectionID,
			Provider:           providers[m.ConnectionID],
			Model:              m.Model,
			ConnectionRevision: int64(m.ConnectionRevision),
			Availability:       string(m.Availability),
			Efforts:            efforts,
			ConnectionName:     registry.Name(m.ConnectionID),
			ModelName:          cmp.Or(m.Name, m.Model),
			Default:            registry.Jobs[aiJobAssistant].ConnectionID == m.ConnectionID && registry.Jobs[aiJobAssistant].Model == m.Model,
		})
	}
	cursorFor := func(m pasuChatModelOption) string {
		raw, _ := json.Marshal([]any{m.ConnectionID, m.ConnectionRevision, m.Model})
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	slices.SortFunc(out, func(a, b pasuChatModelOption) int {
		return strings.Compare(cursorFor(a), cursorFor(b))
	})
	if cursor != "" {
		for len(out) > 0 && cursorFor(out[0]) <= cursor {
			out = out[oneTask:]
		}
	}
	var next any
	if len(out) > size {
		out = out[:size]
		next = cursorFor(out[len(out)-1])
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": out, "page": map[string]any{"limit": size, "next_cursor": next}})
}

func (a *App) pasuBotRuntimeGet(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuBotGuard(r.Context(), p, false); err != nil {
		writeErr(w, err)
		return
	}
	rows, err := a.pasuBotRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	pol, err := rows.getPolicy(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	if _, err := rows.ensureDefaultPersonal(r.Context(), p.UserID, pol); err != nil {
		writeErr(w, err)
		return
	}
	bots, err := rows.getIndex(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	runs, err := rows.getRunIndex(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	firmLive, visibleTotal := none, none
	activeBots, disabledBots, archivedBots, publishedBots := none, none, none, none
	for _, b := range bots {
		if !b.Archived {
			firmLive++
		}
		if !pasuBotIndexVisible(p, b) {
			continue
		}
		visibleTotal++
		if b.Archived {
			archivedBots++
			continue
		}
		if !b.Enabled {
			disabledBots++
		} else {
			activeBots++
		}
		if b.Kind == "firm" && b.Published {
			publishedBots++
		}
	}
	activeRuns, queuedRuns, awaitingApproval := none, none, none
	for _, run := range runs {
		if !a.pasuBotRunVisible(r.Context(), p, pasuBotRunRecord{
			ActorID: run.ActorID, BotKind: run.BotKind, MatterID: run.MatterID,
		}) {
			continue
		}
		switch run.State {
		case "running":
			activeRuns++
		case "queued":
			queuedRuns++
		case "awaiting_approval":
			awaitingApproval++
		}
	}
	heapBytes, sysBytes, goroutines := a.pasuBotMemoryMetrics()
	warnings := a.pasuBotWarnings(pol, firmLive)
	pasuResult(w, map[string]any{
		"policy": pol,
		"counts": map[string]any{
			"total_bots":        visibleTotal,
			"active_bots":       activeBots,
			"disabled_bots":     disabledBots,
			"published_bots":    publishedBots,
			"archived_bots":     archivedBots,
			"active_runs":       activeRuns,
			"queued_runs":       queuedRuns,
			"awaiting_approval": awaitingApproval,
		},
		"footprint": map[string]any{
			"heap_alloc_bytes": heapBytes,
			"sys_bytes":        sysBytes,
			"goroutines":       goroutines,
			"idle_bot_workers": none,
		},
		"memory_pressure": len(warnings) > 0,
		"warnings":        warnings,
	}, nil)
}

func (a *App) pasuBotPolicyUpdate(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuBotGuard(r.Context(), p, true); err != nil {
		writeErr(w, err)
		return
	}
	if !pasuChatIsAdmin(p) {
		writeErr(w, domain.Forbidden("only firm administrators can update bot runtime budgets and grants"))
		return
	}
	var in struct {
		ExpectedVersion        int64    `json:"expected_version"`
		MaxConcurrentJobs      int      `json:"max_concurrent_jobs"`
		MaxCPUPercent          int      `json:"max_cpu_percent"`
		MemoryBudgetMB         int      `json:"memory_budget_mb"`
		MemoryWarnMB           int      `json:"memory_warn_mb"`
		VRAMBudgetMB           int      `json:"vram_budget_mb"`
		MaxTokensPerRun        int      `json:"max_tokens_per_run"`
		MaxRunSeconds          int      `json:"max_run_seconds"`
		MaxPersonalBotsWarning int      `json:"max_personal_bots_warning"`
		AllowedTools           []string `json:"allowed_tools"`
		AllowedScopes          []string `json:"allowed_scopes"`
		SkillLearning          string   `json:"skill_learning"`
		AllowBackground        bool     `json:"allow_background"`
	}
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if !slices.Contains([]string{"", "automatic", "ask", "off"}, in.SkillLearning) {
		writeErr(w, domain.Invalid("skill_learning", "choose automatic, ask or off"))
		return
	}
	if in.MaxConcurrentJobs < domain.PasuBotMinConcurrentJobs || in.MaxConcurrentJobs > domain.PasuBotMaxConcurrentJobs {
		writeErr(w, domain.Invalid("max_concurrent_jobs", "choose between 1 and 16 concurrent jobs"))
		return
	}
	if in.MaxCPUPercent < domain.PasuBotMinCPUPercent || in.MaxCPUPercent > domain.PasuBotMaxCPUPercent {
		writeErr(w, domain.Invalid("max_cpu_percent", "choose a CPU ceiling between 10 and 100"))
		return
	}
	if in.MemoryBudgetMB < domain.PasuBotMinMemoryMB || in.MemoryBudgetMB > domain.PasuBotMaxMemoryMB {
		writeErr(w, domain.Invalid("memory_budget_mb", "choose a valid memory budget in MiB"))
		return
	}
	if in.MemoryWarnMB < none || in.MemoryWarnMB > in.MemoryBudgetMB {
		writeErr(w, domain.Invalid("memory_warn_mb", "memory warning threshold cannot exceed memory budget"))
		return
	}
	if in.VRAMBudgetMB < none || in.VRAMBudgetMB > domain.PasuBotMaxVRAMMB {
		writeErr(w, domain.Invalid("vram_budget_mb", "choose a valid VRAM budget in MiB"))
		return
	}
	if in.MaxTokensPerRun < domain.PasuBotMinMaxTokens || in.MaxTokensPerRun > domain.PasuBotMaxTokensCeiling {
		writeErr(w, domain.Invalid("max_tokens_per_run", "choose a valid per-run token budget"))
		return
	}
	if in.MaxRunSeconds < domain.PasuBotMinRunSeconds || in.MaxRunSeconds > domain.PasuBotMaxRunSeconds {
		writeErr(w, domain.Invalid("max_run_seconds", "choose a valid per-run time budget in seconds"))
		return
	}
	if in.MaxPersonalBotsWarning < none || in.MaxPersonalBotsWarning > domain.PasuBotMaxSoftTarget {
		writeErr(w, domain.Invalid("max_personal_bots_warning", "choose a valid soft warning threshold"))
		return
	}
	validTools, err := pasuBotValidateTools(in.AllowedTools, nil, true)
	if err != nil {
		writeErr(w, err)
		return
	}
	validScopes, err := pasuBotValidateScopes(in.AllowedScopes, nil, true, "firm")
	if err != nil {
		writeErr(w, err)
		return
	}
	rows, err := a.pasuBotRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	saved, err := rows.updatePolicy(r.Context(), p.UserID, in.ExpectedVersion, pasuBotPolicy{
		MaxConcurrentJobs:      in.MaxConcurrentJobs,
		MaxCPUPercent:          in.MaxCPUPercent,
		MemoryBudgetMB:         in.MemoryBudgetMB,
		MemoryWarnMB:           in.MemoryWarnMB,
		VRAMBudgetMB:           in.VRAMBudgetMB,
		MaxTokensPerRun:        in.MaxTokensPerRun,
		MaxRunSeconds:          in.MaxRunSeconds,
		MaxPersonalBotsWarning: in.MaxPersonalBotsWarning,
		AllowedTools:           validTools,
		AllowedScopes:          validScopes,
		SkillLearning:          in.SkillLearning, AllowBackground: in.AllowBackground,
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	// If concurrency increased, wake any queued runs.
	a.kickPasuBotQueue(r.Context())
	pasuResult(w, saved, nil)
}

// verifyPasuBotStage wires PASU-04's PasuTasks.LinkStage verifier to live
// bot runs, stages, and DB-authoritative checkpoints with bidirectional matter
// isolation.
func (a *App) verifyPasuBotStage(ctx context.Context, p domain.Principal, matter *domain.ID, ref pasutasks.Stage) error {
	if pasutasks.RequireStaff(p) != nil {
		return domain.Forbidden("only firm staff can link bot stages")
	}
	if p.Source == domain.SourceAPIToken && !slices.Contains(p.Scopes, "pasu_bots:read") {
		return domain.NotFound("stage")
	}
	readCtx, rows, err := a.pasuBotReadRows(ctx)
	if err != nil {
		return err
	}
	if err := pasu.Require(readCtx, a.Settings, pasu.Bots); err != nil {
		return err
	}
	run, found, err := rows.getRun(readCtx, ref.RunID)
	if err != nil {
		return err
	}
	if !found || !a.pasuBotRunVisible(readCtx, p, run) {
		return domain.NotFound("stage")
	}
	taskMatter := ""
	if matter != nil {
		taskMatter = string(*matter)
	}
	if run.MatterID != taskMatter {
		return domain.NotFound("stage")
	}
	for _, cp := range run.Checkpoints {
		if cp.StageID == ref.StageID && cp.ID == ref.CheckpointID {
			return nil
		}
	}
	return domain.NotFound("stage")
}
