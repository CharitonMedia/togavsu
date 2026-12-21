package modules

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// AI mediation (PRD 8.7): a module asks the core to run an AI call under ai:use and
// never holds a provider key. The call runs on the AI tab's providers and models, with
// the per-task override and the secondary-provider fallback, through the same router Doc
// Tender uses, and is written to the AI call log with the module that asked.

// AICallInput is the API contract's AiCallRequest.
type AICallInput struct {
	Task     string         `json:"task"`
	Input    map[string]any `json:"input"`
	MatterID *domain.ID     `json:"matter_id"`
}

// AIAttempt is one provider attempt of a call.
type AIAttempt struct {
	Provider      string `json:"provider"`
	Model         string `json:"model"`
	Status        string `json:"status"`
	TokensIn      int    `json:"tokens_in"`
	TokensOut     int    `json:"tokens_out"`
	CostMicroUSD  int64  `json:"cost_micro_usd"`
	UsageReported *bool  `json:"usage_reported,omitempty"`
}

// UsageLabel keeps historical unknown usage distinct from a reported zero.
func (a AIAttempt) UsageLabel() string {
	if a.UsageReported == nil {
		return "Reporting unknown"
	}
	if !*a.UsageReported {
		return "Usage not fully reported"
	}
	return "Usage reported"
}

// AICall is the API contract's AiCall.
type AICall struct {
	ID           domain.ID      `json:"id"`
	CreatedAt    time.Time      `json:"created_at"`
	CreatedBy    string         `json:"created_by"`
	Task         string         `json:"task"`
	Provider     string         `json:"provider"`
	Model        string         `json:"model"`
	TokensIn     int            `json:"tokens_in"`
	TokensOut    int            `json:"tokens_out"`
	CostMicroUSD int64          `json:"cost_micro_usd"`
	FellBack     bool           `json:"fell_back"`
	Failed       bool           `json:"-"`
	Attempts     []AIAttempt    `json:"attempts"`
	Output       map[string]any `json:"output,omitempty"`
	Requester    string         `json:"requester"`
}

// AIRouter runs one model call; doctender.Router is the production one. Tests point it
// at local stand-in providers through its BaseURLs.
type AIRouter interface {
	Call(ctx context.Context, req doctender.Request) (doctender.Response, error)
}

// router builds a Doc Tender router whose call-log rows carry the module and user.
func (s *Service) router(p domain.Principal, logged *[]AIAttempt, ids *domain.ID) *doctender.Router {
	r := &doctender.Router{Settings: s.d.Settings, HTTP: s.d.HTTP, BaseURLs: s.AIBaseURLs}
	r.Log = func(ctx context.Context, task string, resp doctender.Response, fallback doctender.Route, fileID, matterID domain.ID) error {
		id, err := domain.NewID()
		if err != nil {
			return err
		}
		*ids = id
		at := s.now().UnixMicro()
		fell := zero
		if resp.FellBack {
			fell = one
			*logged = append(*logged, AIAttempt{Provider: fallback.Provider, Model: fallback.Model, Status: "failed"})
		}
		*logged = append(*logged, AIAttempt{Provider: resp.Provider, Model: resp.Model, Status: "succeeded", TokensIn: resp.PromptTokens, TokensOut: resp.CompletionTokens})
		var user, matter any
		if !p.UserID.IsZero() {
			user = string(p.UserID)
		}
		if !matterID.IsZero() {
			matter = string(matterID)
		}
		createdBy := string(p.UserID)
		if createdBy == "" {
			createdBy = p.ModuleID
		}
		return s.appendAICall(ctx, []any{string(id), at, at, createdBy, task, resp.Provider, resp.Model, resp.PromptTokens, resp.CompletionTokens,
			int64(0), fell, fallback.Provider, fallback.Model, user, p.ModuleID, matter})
	}
	return r
}

const aiWriterRole = "togavsu_ai_log_writer"

// installAILog makes the AI call log append-only for the role that writes module calls:
// insert and select, no update, delete or truncate (docs/architecture/contracts.md).
func (s *Service) installAILog(ctx context.Context) error {
	return installAILogRole(ctx, s.d.DB, aiWriterRole)
}

// installAILogRole is installAILog with the writer role named, so a test can race it
// against a role no other database on the server shares.
func installAILogRole(ctx context.Context, sqlDB *sql.DB, role string) error {
	// A sealed log (db.SealLedgers) is owned by db.LedgerOwner, which already gave the
	// writer role SELECT and INSERT; the application role only joins the writer.
	owns, err := db.OwnsTable(ctx, sqlDB, "ai_call_log")
	if err != nil {
		return err
	}
	stmts := []string{
		`DO $body$ BEGIN
		  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '` + role + `') THEN
		    CREATE ROLE ` + role + ` NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE;
		  END IF;
		-- The role is shared by every database on the server, so a second start or test
		-- package can create it between the check and the CREATE; it exists either way.
		EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL;
		END $body$`,
		`GRANT ` + role + ` TO CURRENT_USER`,
	}
	if owns {
		stmts = append(stmts,
			`GRANT USAGE ON SCHEMA core TO `+role,
			`GRANT SELECT, INSERT ON TABLE core.ai_call_log TO `+role,
			`REVOKE UPDATE, DELETE, TRUNCATE, TRIGGER ON TABLE core.ai_call_log FROM `+role,
			`REVOKE UPDATE, DELETE, TRUNCATE ON TABLE core.ai_call_log FROM PUBLIC`)
	}
	for _, st := range stmts {
		if _, err := sqlDB.ExecContext(ctx, st); err != nil {
			return err
		}
	}
	return nil
}

// appendAICall inserts one call-log row as the append-only writer role.
func (s *Service) appendAICall(ctx context.Context, args []any) error {
	s.aiOnce.Do(func() { s.aiErr = s.installAILog(ctx) })
	if s.aiErr != nil {
		return s.aiErr
	}
	tx, err := s.d.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SET LOCAL ROLE `+aiWriterRole); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO core.ai_call_log (id, created_at, updated_at, created_by, task, provider, model, prompt_tokens, completion_tokens,
cost_cents, fell_back, fallback_provider, fallback_model, user_id, module_id, matter_id, file_id) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,NULL)`, args...); err != nil {
		return err
	}
	return tx.Commit()
}

// CallAI runs a module's (or a user's) AI call. p is the module principal, delegated to a
// viewer when the module passed a context token; scopes are the token's scopes (nil for
// a session). The task must be one the module declares; a matter is checked against p
// before any provider is called.
func (s *Service) CallAI(ctx context.Context, p domain.Principal, scopes []string, bearer bool, in AICallInput) (AICall, error) {
	if (bearer || p.ModuleID != "") && !hasScope(scopes, "ai:use") {
		return AICall{}, domain.Forbidden("AI calls need the ai:use permission")
	}
	task := strings.TrimSpace(in.Task)
	if task == "" {
		return AICall{}, invalid("task", "task is required")
	}
	requester := ""
	switch {
	case p.ModuleID != "":
		mod, err := s.Installed(ctx, p.ModuleID)
		if err != nil || !mod.Enabled {
			return AICall{}, domain.Forbidden("the module isn't enabled")
		}
		declared := false
		for _, t := range mod.Manifest.AITasks {
			declared = declared || t.ID == task
		}
		if !declared {
			return AICall{}, invalid("task", "module "+p.ModuleID+" doesn't declare AI task "+task)
		}
		requester = "module:" + p.ModuleID
		task = p.ModuleID + "." + task
	case !p.UserID.IsZero() && (p.HasRole(domain.RoleAdmin) || p.HasRole(domain.RoleAttorney) || p.HasRole(domain.RoleStaff)):
		requester = "user:" + string(p.UserID)
	default:
		return AICall{}, domain.Forbidden("AI calls are for staff and modules")
	}
	moduleOwn := p.ModuleID != "" && p.UserID.IsZero()
	var matter domain.ID
	if in.MatterID != nil && !in.MatterID.IsZero() {
		matter = *in.MatterID
		dec, err := s.canReadMatter(ctx, p, matter)
		if err != nil {
			return AICall{}, err
		}
		if !dec.Allow {
			return AICall{}, domain.NotFound("matter")
		}
	} else if moduleOwn && s.mailMatchingCheck != nil {
		cred := TaskAuth(ctx)
		if cred == "" {
			return AICall{}, domain.Forbidden("a mail matching grant is required")
		}
		if err := s.mailMatchingCheck(ctx, p, cred); err != nil {
			return AICall{}, err
		}
	}
	prompt, system, err := aiPrompt(in.Input)
	if err != nil {
		return AICall{}, err
	}
	var attempts []AIAttempt
	var logID domain.ID
	r := s.router(p, &attempts, &logID)
	resp, err := r.Call(ctx, doctender.Request{Task: task, System: system, Parts: []doctender.Part{{Text: prompt}}, MatterID: matter})
	if err != nil {
		if errors.Is(err, doctender.ErrNoAI) {
			return AICall{}, domain.Conflict("no AI provider is set up on the AI tab")
		}
		return AICall{}, &domain.APIError{Code: "ai_unavailable", Message: "the AI call failed on every provider: " + scrub(err.Error(), s.d.Settings, ctx)}
	}
	out := AICall{ID: logID, CreatedAt: s.now(), CreatedBy: string(p.UserID), Task: task, Provider: resp.Provider, Model: resp.Model,
		TokensIn: resp.PromptTokens, TokensOut: resp.CompletionTokens, FellBack: resp.FellBack, Attempts: attempts,
		Output: map[string]any{"text": resp.Text}, Requester: requester}
	if out.CreatedBy == "" {
		out.CreatedBy = p.ModuleID
	}
	return out, nil
}

// scrub removes provider keys from an error message so they never reach a module.
func scrub(msg string, st Settings, ctx context.Context) string {
	for _, k := range []string{"ai.openai_api_key", "ai.anthropic_api_key", "ai.compatible_api_key", "ai.local_api_key"} {
		if v, err := st.Get(ctx, k); err == nil && v != "" {
			msg = strings.ReplaceAll(msg, v, "[redacted]")
		}
	}
	return msg
}

func aiPrompt(input map[string]any) (string, string, error) {
	prompt, _ := input["prompt"].(string)
	if strings.TrimSpace(prompt) == "" {
		if raw, err := json.Marshal(input); err == nil && len(input) > 0 {
			prompt = string(raw)
		}
	}
	if strings.TrimSpace(prompt) == "" {
		return "", "", invalid("input", "input.prompt is required")
	}
	system, _ := input["system"].(string)
	return prompt, system, nil
}

// AICallQuery filters and pages the AI call log (GET /api/v1/ai/calls).
type AICallQuery struct {
	Module, Task, Provider string
	MatterID               domain.ID
	From, To               time.Time
	// Cursor is the opaque page.next_cursor of the previous page; Limit is the page size.
	Cursor string
	Limit  int
}

// AICalls lists the AI call log for admins, newest first, with each call's attempts, and
// returns the next page's cursor ("" on the last page). A call on a matter the admin
// can't read is left out.
func (s *Service) AICalls(ctx context.Context, p domain.Principal, q AICallQuery) ([]AICall, string, error) {
	if err := requireAdmin(p); err != nil {
		return nil, "", err
	}
	if !q.MatterID.IsZero() {
		decision, err := s.canReadMatter(ctx, p, q.MatterID)
		if err != nil {
			return nil, "", err
		}
		if !decision.Allow {
			return nil, "", domain.NotFound("matter")
		}
	}
	if q.Limit < one {
		q.Limit = one
	}
	at, id, err := parseAICursor(q.Cursor)
	if err != nil {
		return nil, "", err
	}
	var from, to int64
	if !q.From.IsZero() {
		from = q.From.UnixMicro()
	}
	if !q.To.IsZero() {
		to = q.To.UnixMicro()
	}
	out := []AICall{}
	readable := map[string]bool{}
	for {
		rows, err := s.q(ctx).QueryContext(ctx, `SELECT id, created_at, created_by, task, provider, model, prompt_tokens, completion_tokens, cost_cents, fell_back,
fallback_provider, fallback_model, COALESCE(module_id, ''), COALESCE(user_id, ''), COALESCE(matter_id, ''), COALESCE((
	SELECT TRUE FROM core.audit_log AS outcome
	WHERE outcome.entity = 'ai_call' AND outcome.entity_id = calls.id AND outcome.field = 'outcome' AND outcome.new_value = 'failed'
	LIMIT 1
), FALSE), COALESCE((
	SELECT accounting.new_value FROM core.audit_log AS accounting
	WHERE accounting.entity = 'ai_call' AND accounting.entity_id = calls.id AND accounting.field = 'accounting'
	LIMIT 1
), '') FROM core.ai_call_log AS calls
WHERE (CAST($1 AS text) = '' OR module_id = $1) AND (CAST($2 AS text) = '' OR task = $2) AND (CAST($3 AS text) = '' OR provider = $3)
AND (CAST($4 AS text) = '' OR matter_id = $4)
AND (CAST($5 AS bigint) = 0 OR created_at >= CAST($5 AS bigint)) AND (CAST($6 AS bigint) = 0 OR created_at < CAST($6 AS bigint))
AND (CAST($7 AS bigint) = 0 OR created_at < CAST($7 AS bigint) OR (created_at = CAST($7 AS bigint) AND id < CAST($8 AS text)))
ORDER BY created_at DESC, id DESC LIMIT $9`, q.Module, q.Task, q.Provider, string(q.MatterID), from, to, at, id, q.Limit+one)
		if err != nil {
			return nil, "", err
		}
		batch, matters := []AICall{}, []string{}
		for rows.Next() {
			var c AICall
			var created, cents int64
			var fell int
			var fbProvider, fbModel, mod, user, matter, accountingJSON string
			if err := rows.Scan(&c.ID, &created, &c.CreatedBy, &c.Task, &c.Provider, &c.Model, &c.TokensIn, &c.TokensOut, &cents, &fell, &fbProvider, &fbModel, &mod, &user, &matter, &c.Failed, &accountingJSON); err != nil {
				rows.Close()
				return nil, "", err
			}
			c.CreatedAt, c.FellBack = time.UnixMicro(created).UTC(), fell == one
			c.CostMicroUSD = cents * microUSDPerCent
			last := AIAttempt{Provider: c.Provider, Model: c.Model, Status: "succeeded", TokensIn: c.TokensIn, TokensOut: c.TokensOut, CostMicroUSD: c.CostMicroUSD}
			if c.Failed {
				last.Status = "failed"
			}
			prior := AIAttempt{Provider: fbProvider, Model: fbModel, Status: "failed"}
			if accountingJSON != "" {
				var accounting doctender.CallAccounting
				if err := json.Unmarshal([]byte(accountingJSON), &accounting); err != nil {
					rows.Close()
					return nil, "", err
				}
				last.UsageReported = &accounting.Reported
				if usage := accounting.Previous; c.FellBack && usage != nil {
					prior.UsageReported = &usage.Reported
					prior.TokensIn, prior.TokensOut = usage.TokensIn, usage.TokensOut
					prior.CostMicroUSD = usage.CostCents * microUSDPerCent
					last.TokensIn -= prior.TokensIn
					last.TokensOut -= prior.TokensOut
					last.CostMicroUSD -= prior.CostMicroUSD
				}
			}
			if c.FellBack && fbProvider != "" {
				c.Attempts = append(c.Attempts, prior)
			}
			c.Attempts = append(c.Attempts, last)
			switch {
			case mod != "":
				c.Requester = "module:" + mod
			case user != "":
				c.Requester = "user:" + user
			default:
				c.Requester = "system"
			}
			batch, matters = append(batch, c), append(matters, matter)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, "", err
		}
		for i, c := range batch {
			at, id = c.CreatedAt.UnixMicro(), string(c.ID)
			if m := matters[i]; m != "" {
				ok, seen := readable[m]
				if !seen {
					dec, err := s.canReadMatter(ctx, p, domain.ID(m))
					if err != nil {
						return nil, "", err
					}
					ok = dec.Allow
					readable[m] = ok
				}
				if !ok {
					continue
				}
			}
			if len(out) == q.Limit {
				last := out[len(out)-one]
				return out, aiCursor(last.CreatedAt.UnixMicro(), string(last.ID)), nil
			}
			out = append(out, c)
		}
		if len(batch) <= q.Limit {
			return out, "", nil
		}
	}
}

// microUSDPerCent converts the log's cost_cents to the contract's cost_micro_usd: a
// dollar is a million micro-dollars and a hundred cents. Not a setting.
var microUSDPerCent = int64(hundred * hundred)

func aiCursor(at int64, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprint(at) + "." + id))
}

func parseAICursor(raw string) (int64, string, error) {
	if raw == "" {
		return int64(zero), "", nil
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	at, id, ok := strings.Cut(string(b), ".")
	n, perr := strconv.Atoi(at)
	if err != nil || !ok || perr != nil || n <= zero || id == "" {
		return int64(zero), "", invalid("cursor", "cursor is not a page.next_cursor from this list")
	}
	return int64(n), id, nil
}
