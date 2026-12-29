package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// Pasu assistant and worker persistence (PASU-07) follows the PASU-05/06
// precedent: sealed settings rows in Postgres with deterministic lock ordering
// (policy / bot index / run index before individual records). No new database
// tables or migrations are added, and idle bot identities cost only lightweight
// metadata rows with zero per-bot processes, VMs, or always-on models.

const (
	pasuBotsKeyPrefix     = "pasu.private.bots."
	pasuBotsPolicyKey     = "pasu.private.bots.policy"
	pasuBotsIndexKey      = "pasu.private.bots.index"
	pasuBotsBotKeyPrefix  = "pasu.private.bots.bot."
	pasuBotsPrefKeyPrefix = "pasu.private.bots.pref."
	pasuBotsRunsIndexKey  = "pasu.private.bots.runs.index"
	pasuBotsRunKeyPrefix  = "pasu.private.bots.run."
	pasuBotsIdemKeyPrefix = "pasu.private.bots.idem."
	pasuBotsICMKeyPrefix  = "pasu.private.bots.icm."
)

var errPasuBotSkip = errors.New("pasu bots: skip persist")

func pasuBotKey(id domain.ID) string { return pasuBotsBotKeyPrefix + string(id) }

func pasuBotPrefKey(userID, botID domain.ID) string {
	return pasuBotsPrefKeyPrefix + string(userID) + "." + string(botID)
}

func pasuBotRunKey(id domain.ID) string { return pasuBotsRunKeyPrefix + string(id) }

func pasuBotICMKey(scopeKey string) string { return pasuBotsICMKeyPrefix + scopeKey }
func pasuBotIdemKey(actor, bot domain.ID, key string) string {
	sum := sha256.Sum256([]byte(string(actor) + "\x00" + string(bot) + "\x00" + key))
	return pasuBotsIdemKeyPrefix + hex.EncodeToString(sum[:])
}

func pasuBotRunFingerprint(botID domain.ID, matterID, input, source, connID string, connRev int64, model, effort, reqAction, actionNS, actionPath string, seesDays int) string {
	fields := []any{string(botID), matterID, input, source, connID, connRev, model, effort, reqAction, actionNS, actionPath}
	if seesDays > none { // left out otherwise, so that a request from before this field still matches
		fields = append(fields, seesDays)
	}
	raw, _ := json.Marshal(fields)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func pasuBotRunsMatchIdem(existing, incoming pasuBotRunRecord) bool {
	if existing.IdempotencyFingerprint != "" && incoming.IdempotencyFingerprint != "" {
		return existing.IdempotencyFingerprint == incoming.IdempotencyFingerprint
	}
	return existing.BotID == incoming.BotID &&
		existing.MatterID == incoming.MatterID &&
		existing.Input == incoming.Input &&
		existing.InitiatorSource == incoming.InitiatorSource &&
		existing.ConnectionID == incoming.ConnectionID &&
		existing.ConnectionRevision == incoming.ConnectionRevision &&
		existing.Model == incoming.Model &&
		existing.Effort == incoming.Effort &&
		existing.RequestedAction == incoming.RequestedAction &&
		existing.ActionNamespace == incoming.ActionNamespace &&
		existing.ActionPath == incoming.ActionPath
}

// pasuBotPolicy holds the admin-configurable resource budgets and grant
// ceilings for the bot runtime.
type pasuBotPolicy struct {
	SkillLearning          string   `json:"skill_learning"`
	Version                int64    `json:"version"`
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
	AllowBackground        bool     `json:"allow_background"`
	UpdatedAt              int64    `json:"updated_at,omitempty"`
}

func defaultPasuBotPolicy() pasuBotPolicy {
	return pasuBotPolicy{
		SkillLearning:          "automatic",
		Version:                int64(domain.PasuBotVersionInitial),
		MaxConcurrentJobs:      domain.PasuBotDefaultConcurrentJobs,
		MaxCPUPercent:          domain.PasuBotDefaultCPUPercent,
		MemoryBudgetMB:         domain.PasuBotDefaultMemoryMB,
		MemoryWarnMB:           domain.PasuBotDefaultMemoryWarnMB,
		VRAMBudgetMB:           domain.PasuBotDefaultVRAMMB,
		MaxTokensPerRun:        domain.PasuBotDefaultMaxTokens,
		MaxRunSeconds:          domain.PasuBotDefaultRunSeconds,
		MaxPersonalBotsWarning: domain.PasuBotDefaultSoftTarget,
		AllowedTools:           []string{"icm.read", "icm.write", "task.read"},
		AllowedScopes:          []string{"user", "matter", "firm"},
		AllowBackground:        false,
	}
}

// pasuBotRecord is one logical assistant or worker identity.
type pasuBotRecord struct {
	ID                        domain.ID   `json:"id"`
	Version                   int64       `json:"version"`
	Kind                      string      `json:"kind"`
	IsDefault                 bool        `json:"is_default,omitempty"`
	OwnerID                   domain.ID   `json:"owner_id"`
	Name                      string      `json:"name"`
	Role                      string      `json:"role,omitempty"`
	Description               string      `json:"description,omitempty"`
	Instructions              string      `json:"instructions,omitempty"`
	Face                      pasuBotFace `json:"face,omitzero"`
	Published                 bool        `json:"published"`
	Enabled                   bool        `json:"enabled"`
	Archived                  bool        `json:"archived"`
	ArchivedAt                int64       `json:"archived_at,omitempty"`
	DefaultConnectionID       string      `json:"default_connection_id,omitempty"`
	DefaultConnectionRevision int64       `json:"default_connection_revision,omitempty"`
	DefaultModel              string      `json:"default_model,omitempty"`
	DefaultEffort             string      `json:"default_effort,omitempty"`
	AllowedTools              []string    `json:"allowed_tools,omitempty"`
	AllowedScopes             []string    `json:"allowed_scopes,omitempty"`
	BackgroundGrant           bool        `json:"background_grant"`
	MaxTokens                 int         `json:"max_tokens,omitempty"`
	MaxRunSeconds             int         `json:"max_run_seconds,omitempty"`
	CreatedBy                 domain.ID   `json:"created_by"`
	CreatedAt                 int64       `json:"created_at"`
	UpdatedAt                 int64       `json:"updated_at"`
}

type pasuBotIndexEntry struct {
	ID        domain.ID   `json:"id"`
	Kind      string      `json:"kind"`
	IsDefault bool        `json:"is_default,omitempty"`
	OwnerID   domain.ID   `json:"owner_id"`
	Name      string      `json:"name"`
	Role      string      `json:"role,omitempty"`
	Face      pasuBotFace `json:"face,omitzero"`
	Published bool        `json:"published"`
	Enabled   bool        `json:"enabled"`
	Archived  bool        `json:"archived"`
	CreatedAt int64       `json:"created_at"`
	UpdatedAt int64       `json:"updated_at"`
}

func pasuBotIndexEntryOf(b *pasuBotRecord) pasuBotIndexEntry {
	return pasuBotIndexEntry{
		ID: b.ID, Kind: b.Kind, IsDefault: b.IsDefault, OwnerID: b.OwnerID, Name: b.Name, Role: b.Role, Face: b.Face,
		Published: b.Published, Enabled: b.Enabled, Archived: b.Archived,
		CreatedAt: b.CreatedAt, UpdatedAt: b.UpdatedAt,
	}
}

// pasuBotPickerSelection stores one user's next-turn Model·Effort choice for a
// bot without touching admin worker defaults, grants, or queued/running work.
type pasuBotPickerSelection struct {
	ConnectionID       string `json:"connection_id,omitempty"`
	ConnectionRevision int64  `json:"connection_revision,omitempty"`
	Model              string `json:"model,omitempty"`
	Effort             string `json:"effort,omitempty"`
	UpdatedAt          int64  `json:"updated_at,omitempty"`
}

type pasuBotStageRecord struct {
	ID           domain.ID `json:"id"`
	Name         string    `json:"name"`
	Status       string    `json:"status"`
	CheckpointID domain.ID `json:"checkpoint_id,omitempty"`
	StartedAt    int64     `json:"started_at,omitempty"`
	CompletedAt  int64     `json:"completed_at,omitempty"`
}

type pasuBotCheckpointRecord struct {
	ID                 domain.ID `json:"id"`
	Seq                int64     `json:"seq"`
	StageID            domain.ID `json:"stage_id"`
	StageName          string    `json:"stage_name"`
	Status             string    `json:"status"`
	Output             string    `json:"output,omitempty"`
	EffectApplied      bool      `json:"effect_applied,omitempty"`
	EffectKey          string    `json:"effect_key,omitempty"`
	ConnectionID       string    `json:"connection_id,omitempty"`
	ConnectionRevision int64     `json:"connection_revision,omitempty"`
	Model              string    `json:"model,omitempty"`
	Effort             string    `json:"effort,omitempty"`
	Provider           string    `json:"provider,omitempty"`
	Marker             string    `json:"marker,omitempty"`
	CreatedAt          int64     `json:"created_at"`
}

type pasuBotApprovalRecord struct {
	ID              domain.ID `json:"id"`
	Action          string    `json:"action"`
	Summary         string    `json:"summary"`
	TargetNamespace string    `json:"target_namespace,omitempty"`
	TargetPath      string    `json:"target_path,omitempty"`
	Payload         string    `json:"payload,omitempty"`
	Status          string    `json:"status"`
	DecidedBy       domain.ID `json:"decided_by,omitempty"`
	DecidedAt       int64     `json:"decided_at,omitempty"`
	Reason          string    `json:"reason,omitempty"`
}

type pasuBotRunMetrics struct {
	HeapAllocBytes    uint64 `json:"heap_alloc_bytes"`
	SysBytes          uint64 `json:"sys_bytes"`
	ActiveAtAdmission int    `json:"active_at_admission"`
	QueuedAtAdmission int    `json:"queued_at_admission"`
	DurationMs        int64  `json:"duration_ms,omitempty"`
}

// pasuBotRunRecord is the durable DB-authoritative state for one bot turn.
type pasuBotRunRecord struct {
	LearningPolicyVersion  int64                     `json:"learning_policy_version,omitempty"`
	ID                     domain.ID                 `json:"id"`
	BotID                  domain.ID                 `json:"bot_id"`
	BotKind                string                    `json:"bot_kind"`
	BotName                string                    `json:"bot_name"`
	ActorID                domain.ID                 `json:"actor_id"`
	ActorRoles             []domain.Role             `json:"actor_roles,omitempty"`
	ActorSource            domain.ActorSource        `json:"actor_source,omitempty"`
	ActorTokenID           domain.ID                 `json:"actor_token_id,omitempty"`
	ActorScopes            []string                  `json:"actor_scopes,omitempty"`
	InitiatorSource        string                    `json:"initiator_source"`
	MatterID               string                    `json:"matter_id,omitempty"`
	DataClass              string                    `json:"data_class,omitempty"`
	IdempotencyKey         string                    `json:"idempotency_key,omitempty"`
	IdempotencyFingerprint string                    `json:"idempotency_fingerprint,omitempty"`
	Attempt                int64                     `json:"attempt,omitempty"`
	State                  string                    `json:"state"`
	Input                  string                    `json:"input"`
	ConnectionID           string                    `json:"connection_id"`
	ConnectionRevision     int64                     `json:"connection_revision"`
	Model                  string                    `json:"model"`
	Effort                 string                    `json:"effort,omitempty"`
	Provider               string                    `json:"provider,omitempty"`
	Marker                 string                    `json:"marker,omitempty"`
	AllowedTools           []string                  `json:"allowed_tools,omitempty"`
	AllowedScopes          []string                  `json:"allowed_scopes,omitempty"`
	MaxTokens              int                       `json:"max_tokens,omitempty"`
	MaxRunSeconds          int                       `json:"max_run_seconds,omitempty"`
	RequestedAction        string                    `json:"requested_action,omitempty"`
	ActionNamespace        string                    `json:"action_namespace,omitempty"`
	ActionPath             string                    `json:"action_path,omitempty"`
	SeesDays               int                       `json:"sees_days,omitempty"`
	Shown                  string                    `json:"shown,omitempty"` // the tasks and dates that it saw
	Quiet                  bool                      `json:"quiet,omitempty"` // it may answer that there is nothing to report
	Stages                 []pasuBotStageRecord      `json:"stages,omitempty"`
	Checkpoints            []pasuBotCheckpointRecord `json:"checkpoints,omitempty"`
	PendingApproval        *pasuBotApprovalRecord    `json:"pending_approval,omitempty"`
	Output                 string                    `json:"output,omitempty"`
	Error                  string                    `json:"error,omitempty"`
	Warnings               []string                  `json:"warnings,omitempty"`
	Metrics                pasuBotRunMetrics         `json:"metrics"`
	EffectCount            int                       `json:"effect_count,omitempty"`
	CreatedAt              int64                     `json:"created_at"`
	StartedAt              int64                     `json:"started_at,omitempty"`
	UpdatedAt              int64                     `json:"updated_at"`
	CompletedAt            int64                     `json:"completed_at,omitempty"`
}

type pasuBotRunIndexEntry struct {
	ID        domain.ID `json:"id"`
	BotID     domain.ID `json:"bot_id"`
	BotKind   string    `json:"bot_kind"`
	ActorID   domain.ID `json:"actor_id"`
	MatterID  string    `json:"matter_id,omitempty"`
	State     string    `json:"state"`
	CreatedAt int64     `json:"created_at"`
	UpdatedAt int64     `json:"updated_at"`
}

func pasuBotRunIndexEntryOf(r *pasuBotRunRecord) pasuBotRunIndexEntry {
	return pasuBotRunIndexEntry{
		ID: r.ID, BotID: r.BotID, BotKind: r.BotKind, ActorID: r.ActorID,
		MatterID: r.MatterID, State: r.State, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

type pasuICMVersionRef struct {
	Version   int64     `json:"version"`
	SHA256    string    `json:"sha256"`
	UpdatedBy domain.ID `json:"updated_by"`
	UpdatedAt int64     `json:"updated_at"`
	// Content is kept for the newest few, so that a note can be read as it was and brought back.
	Content string `json:"content,omitempty"`
}

type pasuICMDocRecord struct {
	SkillBotIDs []domain.ID         `json:"skill_bot_ids,omitempty"`
	Path        string              `json:"path"`
	Version     int64               `json:"version"`
	SHA256      string              `json:"sha256"`
	Content     string              `json:"content"`
	DataClass   string              `json:"data_class,omitempty"`
	UpdatedBy   domain.ID           `json:"updated_by"`
	UpdatedAt   int64               `json:"updated_at"`
	History     []pasuICMVersionRef `json:"history,omitempty"`
}

type pasuICMNamespaceRecord struct {
	Docs map[string]pasuICMDocRecord `json:"docs"`
}

type pasuBotStore struct {
	rows *settings.SealingStore
	now  func() time.Time
}

func newPasuBotStore(rows settings.Store, key []byte, now func() time.Time) (*pasuBotStore, error) {
	if now == nil {
		return nil, errors.New("pasu bots: a clock is required")
	}
	sealed, err := settings.NewSealingStore(rows, key, func(k string) bool {
		return strings.HasPrefix(k, pasuBotsKeyPrefix)
	})
	if err != nil {
		return nil, err
	}
	return &pasuBotStore{rows: sealed, now: now}, nil
}

func (a *App) pasuBotRows() (*pasuBotStore, error) {
	return newPasuBotStore(db.SettingsStore{DB: a.Pool, Dialect: "postgres"}, a.setupKey, a.now)
}

func (a *App) pasuBotRowsForContext(ctx context.Context) (*pasuBotStore, error) {
	if tx := audit.Tx(ctx, a.Pool); tx != nil {
		return newPasuBotStore(db.SettingsInTx(tx, "postgres"), a.setupKey, a.now)
	}
	return a.pasuBotRows()
}

func (a *App) pasuBotReadRows(ctx context.Context) (context.Context, *pasuBotStore, error) {
	if tx := audit.Tx(ctx, a.Pool); tx != nil {
		ctx = db.SettingsReadInTx(ctx, a.Pool, tx)
	}
	rows, err := a.pasuBotRows()
	return ctx, rows, err
}

func (s *pasuBotStore) getPolicy(ctx context.Context) (pasuBotPolicy, error) {
	raw, found, err := s.rows.Get(ctx, pasuBotsPolicyKey)
	if err != nil {
		return pasuBotPolicy{}, err
	}
	if !found {
		return defaultPasuBotPolicy(), nil
	}
	pol := defaultPasuBotPolicy()
	if err := json.Unmarshal([]byte(raw), &pol); err != nil {
		return pasuBotPolicy{}, err
	}
	return pol, nil
}

func (s *pasuBotStore) updatePolicy(ctx context.Context, actor domain.ID, expectedVersion int64, next pasuBotPolicy) (pasuBotPolicy, error) {
	var saved pasuBotPolicy
	err := s.rows.Transact(ctx, func(tx settings.Store) error {
		cur := defaultPasuBotPolicy()
		raw, found, err := tx.Get(ctx, pasuBotsPolicyKey)
		if err != nil {
			return err
		}
		if found {
			if err := json.Unmarshal([]byte(raw), &cur); err != nil {
				return err
			}
		}
		if expectedVersion != cur.Version {
			return domain.Conflict("bot policy changed; reload the current version and retry")
		}
		if next.SkillLearning == "" {
			next.SkillLearning = cur.SkillLearning
		}
		next.Version = cur.Version + int64(oneTask)
		next.UpdatedAt = domain.UnixMicroUTC(s.now())
		doc, err := json.Marshal(&next)
		if err != nil {
			return err
		}
		if err := tx.Put(ctx, pasuBotsPolicyKey, string(doc), s.now(), actor); err != nil {
			return err
		}
		saved = next
		return nil
	})
	return saved, err
}

func (s *pasuBotStore) getIndex(ctx context.Context) ([]pasuBotIndexEntry, error) {
	raw, found, err := s.rows.Get(ctx, pasuBotsIndexKey)
	if err != nil || !found {
		return nil, err
	}
	var entries []pasuBotIndexEntry
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		return nil, err
	}
	pasuBotSortEntries(entries)
	return entries, nil
}

func pasuBotSortEntries(entries []pasuBotIndexEntry) {
	slices.SortFunc(entries, func(x, y pasuBotIndexEntry) int {
		if x.IsDefault != y.IsDefault {
			if x.IsDefault {
				return -oneTask
			}
			return oneTask
		}
		if x.CreatedAt != y.CreatedAt {
			if x.CreatedAt < y.CreatedAt {
				return -oneTask
			}
			return oneTask
		}
		return strings.Compare(string(x.ID), string(y.ID))
	})
}

func (s *pasuBotStore) getBot(ctx context.Context, id domain.ID) (pasuBotRecord, bool, error) {
	raw, found, err := s.rows.Get(ctx, pasuBotKey(id))
	if err != nil || !found {
		return pasuBotRecord{}, false, err
	}
	var rec pasuBotRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return pasuBotRecord{}, false, err
	}
	return rec, true, nil
}

// ensureDefaultPersonal lazily provisions one default personal assistant for
// ownerID under the index lock so concurrent requests never create duplicates.
func (s *pasuBotStore) ensureDefaultPersonal(ctx context.Context, ownerID domain.ID, policy pasuBotPolicy) (pasuBotRecord, error) {
	var out pasuBotRecord
	err := s.rows.Transact(ctx, func(tx settings.Store) error {
		entries, err := pasuBotReadIndexTx(ctx, tx)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if e.Kind == "personal" && e.IsDefault && e.OwnerID == ownerID {
				raw, found, err := tx.Get(ctx, pasuBotKey(e.ID))
				if err != nil {
					return err
				}
				if found {
					return json.Unmarshal([]byte(raw), &out)
				}
			}
		}
		id, err := domain.NewID()
		if err != nil {
			return err
		}
		at := domain.UnixMicroUTC(s.now())
		tools := slices.Clone(policy.AllowedTools)
		scopes := []string{"user", "matter"}
		rec := pasuBotRecord{
			ID:            id,
			Version:       int64(domain.PasuBotVersionInitial),
			Kind:          "personal",
			IsDefault:     true,
			OwnerID:       ownerID,
			Name:          "Personal Assistant",
			Role:          "Personal legal workspace assistant",
			Description:   "Default personal assistant provisioned for your workspace within firm grants.",
			Enabled:       true,
			AllowedTools:  tools,
			AllowedScopes: scopes,
			MaxTokens:     policy.MaxTokensPerRun,
			MaxRunSeconds: policy.MaxRunSeconds,
			CreatedBy:     ownerID,
			CreatedAt:     at,
			UpdatedAt:     at,
		}
		pasuBotFaceInput{}.dress(id, &rec.Face, nil)
		doc, err := json.Marshal(&rec)
		if err != nil {
			return err
		}
		if err := tx.Put(ctx, pasuBotKey(rec.ID), string(doc), s.now(), ownerID); err != nil {
			return err
		}
		if err := pasuBotPutIndexEntryTx(ctx, tx, s, entries, pasuBotIndexEntryOf(&rec), ownerID); err != nil {
			return err
		}
		out = rec
		return nil
	})
	return out, err
}

func (s *pasuBotStore) createBot(ctx context.Context, actor domain.ID, rec pasuBotRecord, picture *string) (int, error) {
	var activeCount int
	err := s.rows.Transact(ctx, func(tx settings.Store) error {
		entries, err := pasuBotReadIndexTx(ctx, tx)
		if err != nil {
			return err
		}
		doc, err := json.Marshal(&rec)
		if err != nil {
			return err
		}
		if err := tx.Put(ctx, pasuBotKey(rec.ID), string(doc), s.now(), actor); err != nil {
			return err
		}
		if err := s.putPicture(ctx, tx, actor, rec.ID, picture); err != nil {
			return err
		}
		entries = append(entries, pasuBotIndexEntryOf(&rec))
		for _, e := range entries {
			if !e.Archived {
				activeCount++
			}
		}
		raw, err := json.Marshal(entries)
		if err != nil {
			return err
		}
		return tx.Put(ctx, pasuBotsIndexKey, string(raw), s.now(), actor)
	})
	return activeCount, err
}

func (s *pasuBotStore) mutateBot(ctx context.Context, actor, id domain.ID, picture *string, fn func(*pasuBotRecord) error) (*pasuBotRecord, error) {
	var out *pasuBotRecord
	err := s.rows.Transact(ctx, func(tx settings.Store) error {
		entries, err := pasuBotReadIndexTx(ctx, tx)
		if err != nil {
			return err
		}
		raw, found, err := tx.Get(ctx, pasuBotKey(id))
		if err != nil {
			return err
		}
		if !found {
			return domain.NotFound("bot")
		}
		var rec pasuBotRecord
		if err := json.Unmarshal([]byte(raw), &rec); err != nil {
			return err
		}
		if err := fn(&rec); err != nil {
			if errors.Is(err, errPasuBotSkip) {
				out = &rec
				return nil
			}
			return err
		}
		doc, err := json.Marshal(&rec)
		if err != nil {
			return err
		}
		if err := tx.Put(ctx, pasuBotKey(id), string(doc), s.now(), actor); err != nil {
			return err
		}
		if err := s.putPicture(ctx, tx, actor, id, picture); err != nil {
			return err
		}
		if err := pasuBotPutIndexEntryTx(ctx, tx, s, entries, pasuBotIndexEntryOf(&rec), actor); err != nil {
			return err
		}
		out = &rec
		return nil
	})
	return out, err
}

func pasuBotReadIndexTx(ctx context.Context, tx settings.Store) ([]pasuBotIndexEntry, error) {
	raw, found, err := tx.Get(ctx, pasuBotsIndexKey)
	if err != nil || !found {
		return nil, err
	}
	var entries []pasuBotIndexEntry
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		return nil, err
	}
	return entries, nil
}

func pasuBotPutIndexEntryTx(ctx context.Context, tx settings.Store, s *pasuBotStore, entries []pasuBotIndexEntry, entry pasuBotIndexEntry, actor domain.ID) error {
	replaced := false
	for i := range entries {
		if entries[i].ID == entry.ID {
			entries[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		entries = append(entries, entry)
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	return tx.Put(ctx, pasuBotsIndexKey, string(raw), s.now(), actor)
}

func (s *pasuBotStore) getUserSelection(ctx context.Context, userID, botID domain.ID) (pasuBotPickerSelection, bool, error) {
	raw, found, err := s.rows.Get(ctx, pasuBotPrefKey(userID, botID))
	if err != nil || !found {
		return pasuBotPickerSelection{}, false, err
	}
	var sel pasuBotPickerSelection
	if err := json.Unmarshal([]byte(raw), &sel); err != nil {
		return pasuBotPickerSelection{}, false, err
	}
	return sel, true, nil
}

func (s *pasuBotStore) putUserSelection(ctx context.Context, userID, botID domain.ID, sel pasuBotPickerSelection) error {
	sel.UpdatedAt = domain.UnixMicroUTC(s.now())
	doc, err := json.Marshal(&sel)
	if err != nil {
		return err
	}
	return s.rows.Transact(ctx, func(tx settings.Store) error {
		return tx.Put(ctx, pasuBotPrefKey(userID, botID), string(doc), s.now(), userID)
	})
}

func (s *pasuBotStore) getRunIndex(ctx context.Context) ([]pasuBotRunIndexEntry, error) {
	raw, found, err := s.rows.Get(ctx, pasuBotsRunsIndexKey)
	if err != nil || !found {
		return nil, err
	}
	var entries []pasuBotRunIndexEntry
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		return nil, err
	}
	pasuBotSortRuns(entries)
	return entries, nil
}

func pasuBotSortRuns(entries []pasuBotRunIndexEntry) {
	slices.SortFunc(entries, func(x, y pasuBotRunIndexEntry) int {
		if x.CreatedAt != y.CreatedAt {
			if x.CreatedAt > y.CreatedAt {
				return -oneTask
			}
			return oneTask
		}
		return strings.Compare(string(y.ID), string(x.ID))
	})
}

func (s *pasuBotStore) getRun(ctx context.Context, id domain.ID) (pasuBotRunRecord, bool, error) {
	raw, found, err := s.rows.Get(ctx, pasuBotRunKey(id))
	if err != nil || !found {
		return pasuBotRunRecord{}, false, err
	}
	var rec pasuBotRunRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return pasuBotRunRecord{}, false, err
	}
	return rec, true, nil
}

// createRunWithIdem atomically checks any idempotency key and persists a new
// queued run record alongside the run index.
func (s *pasuBotStore) createRunWithIdem(ctx context.Context, actor domain.ID, rec pasuBotRunRecord) (pasuBotRunRecord, bool, error) {
	var saved pasuBotRunRecord
	var replayed bool
	err := s.rows.Transact(ctx, func(tx settings.Store) error {
		entries, err := pasuBotReadRunIndexTx(ctx, tx)
		if err != nil {
			return err
		}
		if rec.IdempotencyKey != "" {
			ik := pasuBotIdemKey(actor, rec.BotID, rec.IdempotencyKey)
			existingID, found, err := tx.Get(ctx, ik)
			if err != nil {
				return err
			}
			if found {
				raw, ok, err := tx.Get(ctx, pasuBotRunKey(domain.ID(existingID)))
				if err != nil {
					return err
				}
				if ok {
					if err := json.Unmarshal([]byte(raw), &saved); err != nil {
						return err
					}
					if !pasuBotRunsMatchIdem(saved, rec) {
						return &domain.APIError{Code: domain.CodeIdempotencyConflict, Message: "this Idempotency-Key was used with a different body"}
					}
					replayed = true
					return nil
				}
			}
		}
		active, queued := none, none
		for _, e := range entries {
			if e.State == "running" {
				active++
			} else if e.State == "queued" {
				queued++
			}
		}
		rec.Metrics.ActiveAtAdmission = active
		rec.Metrics.QueuedAtAdmission = queued
		doc, err := json.Marshal(&rec)
		if err != nil {
			return err
		}
		if err := tx.Put(ctx, pasuBotRunKey(rec.ID), string(doc), s.now(), actor); err != nil {
			return err
		}
		if rec.IdempotencyKey != "" {
			if err := tx.Put(ctx, pasuBotIdemKey(actor, rec.BotID, rec.IdempotencyKey), string(rec.ID), s.now(), actor); err != nil {
				return err
			}
		}
		if err := pasuBotPutRunIndexEntryTx(ctx, tx, s, entries, pasuBotRunIndexEntryOf(&rec), actor); err != nil {
			return err
		}
		saved = rec
		return nil
	})
	return saved, replayed, err
}

func (s *pasuBotStore) mutateRun(ctx context.Context, actor, id domain.ID, fn func(*pasuBotRunRecord) error) (*pasuBotRunRecord, error) {
	var out *pasuBotRunRecord
	err := s.rows.Transact(ctx, func(tx settings.Store) error {
		entries, err := pasuBotReadRunIndexTx(ctx, tx)
		if err != nil {
			return err
		}
		raw, found, err := tx.Get(ctx, pasuBotRunKey(id))
		if err != nil {
			return err
		}
		if !found {
			return domain.NotFound("run")
		}
		var rec pasuBotRunRecord
		if err := json.Unmarshal([]byte(raw), &rec); err != nil {
			return err
		}
		if err := fn(&rec); err != nil {
			if errors.Is(err, errPasuBotSkip) {
				out = &rec
				return nil
			}
			return err
		}
		doc, err := json.Marshal(&rec)
		if err != nil {
			return err
		}
		if err := tx.Put(ctx, pasuBotRunKey(id), string(doc), s.now(), actor); err != nil {
			return err
		}
		if err := pasuBotPutRunIndexEntryTx(ctx, tx, s, entries, pasuBotRunIndexEntryOf(&rec), actor); err != nil {
			return err
		}
		out = &rec
		return nil
	})
	return out, err
}

// claimNextQueuedRun transitions the oldest eligible queued run to running
// inside one transaction while respecting both general and local-VRAM
// concurrency ceilings.
func (s *pasuBotStore) claimNextQueuedRun(ctx context.Context, maxConcurrent, localMaxConcurrent int, localConns map[string]bool, runningLocal int) (*pasuBotRunRecord, int, error) {
	var claimed *pasuBotRunRecord
	var claimedMax int
	err := s.rows.Transact(ctx, func(tx settings.Store) error {
		if runningLocal >= maxConcurrent {
			return nil
		}
		entries, err := pasuBotReadRunIndexTx(ctx, tx)
		if err != nil {
			return err
		}
		queued := make([]pasuBotRunIndexEntry, none, len(entries))
		for _, e := range entries {
			if e.State == "queued" {
				queued = append(queued, e)
			}
		}
		sort.Slice(queued, func(i, j int) bool {
			if queued[i].CreatedAt != queued[j].CreatedAt {
				return queued[i].CreatedAt < queued[j].CreatedAt
			}
			return queued[i].ID < queued[j].ID
		})
		for _, pick := range queued {
			raw, found, err := tx.Get(ctx, pasuBotRunKey(pick.ID))
			if err != nil {
				return err
			}
			if !found {
				continue
			}
			var rec pasuBotRunRecord
			if err := json.Unmarshal([]byte(raw), &rec); err != nil {
				return err
			}
			if rec.State != "queued" {
				continue
			}
			runMax := maxConcurrent
			if localConns[rec.ConnectionID] {
				runMax = localMaxConcurrent
			}
			if runningLocal >= runMax {
				continue
			}
			at := domain.UnixMicroUTC(s.now())
			rec.Attempt += int64(oneTask)
			rec.State = "running"
			if rec.StartedAt == int64(none) {
				rec.StartedAt = at
			}
			for i := range rec.Stages {
				if rec.Stages[i].Name == "inference" && rec.Stages[i].Status != "complete" {
					rec.Stages[i].Status = "running"
					if rec.Stages[i].StartedAt == int64(none) {
						rec.Stages[i].StartedAt = at
					}
					rec.Stages[i].CompletedAt = int64(none)
				}
			}
			rec.UpdatedAt = at
			doc, err := json.Marshal(&rec)
			if err != nil {
				return err
			}
			if err := tx.Put(ctx, pasuBotRunKey(rec.ID), string(doc), s.now(), rec.ActorID); err != nil {
				return err
			}
			if err := pasuBotPutRunIndexEntryTx(ctx, tx, s, entries, pasuBotRunIndexEntryOf(&rec), rec.ActorID); err != nil {
				return err
			}
			claimed = &rec
			claimedMax = runMax
			return nil
		}
		return nil
	})
	return claimed, claimedMax, err
}

func pasuBotReadRunIndexTx(ctx context.Context, tx settings.Store) ([]pasuBotRunIndexEntry, error) {
	raw, found, err := tx.Get(ctx, pasuBotsRunsIndexKey)
	if err != nil || !found {
		return nil, err
	}
	var entries []pasuBotRunIndexEntry
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		return nil, err
	}
	return entries, nil
}

func pasuBotPutRunIndexEntryTx(ctx context.Context, tx settings.Store, s *pasuBotStore, entries []pasuBotRunIndexEntry, entry pasuBotRunIndexEntry, actor domain.ID) error {
	replaced := false
	for i := range entries {
		if entries[i].ID == entry.ID {
			entries[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		entries = append(entries, entry)
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	return tx.Put(ctx, pasuBotsRunsIndexKey, string(raw), s.now(), actor)
}

func (s *pasuBotStore) getICMNamespace(ctx context.Context, scopeKey string) (pasuICMNamespaceRecord, error) {
	raw, found, err := s.rows.Get(ctx, pasuBotICMKey(scopeKey))
	if err != nil {
		return pasuICMNamespaceRecord{}, err
	}
	if !found {
		return pasuICMNamespaceRecord{Docs: map[string]pasuICMDocRecord{}}, nil
	}
	var ns pasuICMNamespaceRecord
	if err := json.Unmarshal([]byte(raw), &ns); err != nil {
		return pasuICMNamespaceRecord{}, err
	}
	if ns.Docs == nil {
		ns.Docs = map[string]pasuICMDocRecord{}
	}
	return ns, nil
}

func pasuBotPutICMDocTx(ctx context.Context, tx settings.Store, s *pasuBotStore, actor domain.ID, scopeKey, docPath, content, dataClass string, expectedVersion int64, skillBots []domain.ID) (pasuICMDocRecord, error) {
	ns := pasuICMNamespaceRecord{Docs: map[string]pasuICMDocRecord{}}
	raw, found, err := tx.Get(ctx, pasuBotICMKey(scopeKey))
	if err != nil {
		return pasuICMDocRecord{}, err
	}
	if found {
		if err := json.Unmarshal([]byte(raw), &ns); err != nil {
			return pasuICMDocRecord{}, err
		}
		if ns.Docs == nil {
			ns.Docs = map[string]pasuICMDocRecord{}
		}
	}
	cur, exists := ns.Docs[docPath]
	if scopeKey == "firm" && pasuSkillPath.MatchString(docPath) && exists && expectedVersion != cur.Version {
		return pasuICMDocRecord{}, domain.Conflict("skill changed; reload and review the current version")
	}
	if expectedVersion > int64(none) {
		if !exists || cur.Version != expectedVersion {
			return pasuICMDocRecord{}, domain.Conflict("ICM document version mismatch; reload and retry")
		}
	}
	at := domain.UnixMicroUTC(s.now())
	sum := pasuChatSHA256(content)
	nextVersion := int64(domain.PasuBotVersionInitial)
	var history []pasuICMVersionRef
	if exists {
		nextVersion = cur.Version + int64(oneTask)
		history = append(slices.Clone(cur.History), pasuICMVersionRef{
			Version: cur.Version, SHA256: cur.SHA256, UpdatedBy: cur.UpdatedBy, UpdatedAt: cur.UpdatedAt, Content: cur.Content,
		})
		for i := range history[:max(none, len(history)-domain.PasuBotICMKeptVersions)] {
			history[i].Content = ""
		}
		if len(history) > domain.PasuBotICMHistoryMax {
			history = history[len(history)-domain.PasuBotICMHistoryMax:]
		}
	}
	if exists && cur.DataClass == string(inference.Protected) {
		dataClass = string(inference.Protected)
	}
	saved := pasuICMDocRecord{
		SkillBotIDs: skillBots, Path: docPath, Version: nextVersion, SHA256: sum, Content: content, DataClass: dataClass,
		UpdatedBy: actor, UpdatedAt: at, History: history,
	}
	ns.Docs[docPath] = saved
	for _, id := range skillBots {
		if _, err := pasuSkillContext(ns, id); err != nil {
			return pasuICMDocRecord{}, err
		}
	}
	doc, err := json.Marshal(&ns)
	if err != nil {
		return pasuICMDocRecord{}, err
	}
	if err := tx.Put(ctx, pasuBotICMKey(scopeKey), string(doc), s.now(), actor); err != nil {
		return pasuICMDocRecord{}, err
	}
	return saved, nil
}

func (s *pasuBotStore) putICMDoc(ctx context.Context, actor domain.ID, scopeKey, docPath, content, dataClass string, expectedVersion int64, skillBots []domain.ID) (pasuICMDocRecord, error) {
	var saved pasuICMDocRecord
	err := s.rows.Transact(ctx, func(tx settings.Store) error {
		var err error
		saved, err = pasuBotPutICMDocTx(ctx, tx, s, actor, scopeKey, docPath, content, dataClass, expectedVersion, skillBots)
		return err
	})
	return saved, err
}

// approveRunAndApplyICM atomically revalidates live policy, bot, and pending
// approval state, writes the approved ICM document (when not already applied),
// and persists the approval checkpoint in one transaction using the store's
// deterministic lock order (policy -> bot index -> bot -> run index -> run -> icm).
func (s *pasuBotStore) approveRunAndApplyICM(
	ctx context.Context,
	approver, botID, runID domain.ID,
	reason string,
	cpID domain.ID,
	validate func(cur *pasuBotRunRecord, bot pasuBotRecord, pol pasuBotPolicy) (scopeKey, cleanPath string, err error),
) (*pasuBotRunRecord, error) {
	var out *pasuBotRunRecord
	err := s.rows.Transact(ctx, func(tx settings.Store) error {
		pol := defaultPasuBotPolicy()
		polRaw, polFound, err := tx.Get(ctx, pasuBotsPolicyKey)
		if err != nil {
			return err
		}
		if polFound {
			if err := json.Unmarshal([]byte(polRaw), &pol); err != nil {
				return err
			}
		}
		if _, err := pasuBotReadIndexTx(ctx, tx); err != nil {
			return err
		}
		botRaw, botFound, err := tx.Get(ctx, pasuBotKey(botID))
		if err != nil {
			return err
		}
		if !botFound {
			return domain.Conflict("the bot was disabled or archived before approval")
		}
		var bot pasuBotRecord
		if err := json.Unmarshal([]byte(botRaw), &bot); err != nil {
			return err
		}
		entries, err := pasuBotReadRunIndexTx(ctx, tx)
		if err != nil {
			return err
		}
		runRaw, runFound, err := tx.Get(ctx, pasuBotRunKey(runID))
		if err != nil {
			return err
		}
		if !runFound {
			return domain.NotFound("run")
		}
		var cur pasuBotRunRecord
		if err := json.Unmarshal([]byte(runRaw), &cur); err != nil {
			return err
		}
		if cur.BotID != botID {
			return domain.Conflict("the bot changed before approval")
		}
		if cur.State != "awaiting_approval" || cur.PendingApproval == nil || cur.PendingApproval.Status != "pending" {
			return domain.Conflict("this run is no longer awaiting approval")
		}
		scopeKey, cleanPath, err := validate(&cur, bot, pol)
		if err != nil {
			return err
		}
		ap := cur.PendingApproval
		effectKey := "effect:" + string(cur.ID) + ":" + string(ap.ID)
		alreadyApplied := false
		for _, cp := range cur.Checkpoints {
			if cp.EffectApplied && cp.EffectKey == effectKey {
				alreadyApplied = true
				break
			}
		}
		if !alreadyApplied {
			docClass := cur.DataClass
			if cur.MatterID != "" || docClass == string(inference.Protected) || ap.TargetNamespace == "matter" {
				docClass = string(inference.Protected)
			}
			if scopeKey == "firm" && strings.HasPrefix(cleanPath, "skill-drafts/") && docClass == string(inference.Protected) {
				return domain.Forbidden("do not use protected inputs in shared skill drafts")
			}
			if scopeKey == "firm" && strings.HasPrefix(cleanPath, "skills/") {
				return domain.Forbidden("bots can only write skill drafts")
			}
			if _, err := pasuBotPutICMDocTx(ctx, tx, s, approver, scopeKey, cleanPath, ap.Payload, docClass, int64(none), nil); err != nil {
				return err
			}
		}
		at := domain.UnixMicroUTC(s.now())
		cur.PendingApproval.Status = "approved"
		cur.PendingApproval.DecidedBy = approver
		cur.PendingApproval.DecidedAt = at
		cur.PendingApproval.Reason = reason
		stageID := cur.ID
		if len(cur.Stages) > oneTask {
			stageID = cur.Stages[oneTask].ID
			cur.Stages[oneTask].Status = "complete"
			cur.Stages[oneTask].CheckpointID = cpID
			cur.Stages[oneTask].CompletedAt = at
		}
		cur.Checkpoints = append(cur.Checkpoints, pasuBotCheckpointRecord{
			ID: cpID, Seq: int64(len(cur.Checkpoints) + oneTask), StageID: stageID,
			StageName: "approval_effect", Status: "complete", Output: "approved ICM write applied",
			EffectApplied: true, EffectKey: effectKey,
			ConnectionID: cur.ConnectionID, ConnectionRevision: cur.ConnectionRevision,
			Model: cur.Model, Effort: cur.Effort, Provider: cur.Provider, Marker: cur.Marker,
			CreatedAt: at,
		})
		if !alreadyApplied {
			cur.EffectCount++
		}
		cur.State = "complete"
		cur.UpdatedAt = at
		cur.CompletedAt = at
		doc, err := json.Marshal(&cur)
		if err != nil {
			return err
		}
		if err := tx.Put(ctx, pasuBotRunKey(runID), string(doc), s.now(), approver); err != nil {
			return err
		}
		if err := pasuBotPutRunIndexEntryTx(ctx, tx, s, entries, pasuBotRunIndexEntryOf(&cur), approver); err != nil {
			return err
		}
		out = &cur
		return nil
	})
	return out, err
}
