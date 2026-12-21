package doctender

import (
	"context"
	"encoding/json"
	"math"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// PasuPriorAttempt links the failed primary to its distinct wire outcome.
type PasuPriorAttempt struct {
	Route   Route
	Outcome domain.ID
	Facts   PasuAttemptFacts
}

// PasuUsageLog is the secret-free metadata attached to a native AI log row.
// The selected route's token counts remain in existing native columns.
type PasuUsageLog struct {
	Reported  bool               `json:"reported"`
	CostCents *int64             `json:"cost_cents"`
	Prior     *PasuUsageLogPrior `json:"prior,omitempty"`
}

type PasuUsageLogPrior struct {
	Outcome          domain.ID `json:"outcome"`
	PromptTokens     *int      `json:"prompt_tokens"`
	CompletionTokens *int      `json:"completion_tokens"`
	CostCents        *int64    `json:"cost_cents"`
}

// RecordPasuAICall writes the native call history with independently known
// primary and selected usage. Numeric storage has no nullable fields, so
// the accompanying typed audit metadata controls the admin projections.
func (s *Service) RecordPasuAICall(ctx context.Context, actor domain.Principal, id domain.ID, task string, response Response, prior *PasuPriorAttempt, fileID, matterID domain.ID, known bool) error {
	var prices modelPrices
	if known || prior != nil && prior.Facts.UsageReported {
		var err error
		prices, err = s.prices(ctx)
		if err != nil {
			return err
		}
	}
	estimate := func(model string, prompt, completion int) *int64 {
		if _, configured := prices[model]; !configured {
			return nil
		}
		cost := prices.costCents(model, prompt, completion)
		// Admin history adds at most the primary and secondary, then
		// converts cents to microdollars. An out-of-range estimate is
		// unavailable, not negative or rounded down to zero.
		const safeAttemptCents = math.MaxInt64 / 20000
		if cost < int64(zero) || cost > safeAttemptCents {
			return nil
		}
		return &cost
	}
	usage := PasuUsageLog{Reported: known}
	if known {
		usage.CostCents = estimate(response.Model, response.PromptTokens, response.CompletionTokens)
	} else {
		response.PromptTokens, response.CompletionTokens = zero, zero
	}
	var total int64
	if usage.CostCents != nil {
		total = *usage.CostCents
	}
	var fallback Route
	fell := zero
	if prior != nil {
		fell, fallback = one, prior.Route
		usage.Prior = &PasuUsageLogPrior{Outcome: prior.Outcome, PromptTokens: prior.Facts.PromptTokens, CompletionTokens: prior.Facts.CompletionTokens}
		if prior.Facts.UsageReported && prior.Facts.PromptTokens != nil && prior.Facts.CompletionTokens != nil &&
			(!prior.Facts.ModelReported || prior.Facts.ModelMatched) {
			usage.Prior.CostCents = estimate(prior.Route.Model, *prior.Facts.PromptTokens, *prior.Facts.CompletionTokens)
			if usage.Prior.CostCents != nil {
				total += *usage.Prior.CostCents
			}
		}
	}
	raw, err := json.Marshal(usage)
	if err != nil {
		return err
	}
	return audit.WithTx(ctx, s.d.Pool, func(ctx context.Context) error {
		at := us(s.now())
		if _, err := audit.Conn(ctx, s.d.Pool).ExecContext(ctx, db.Rebind(`INSERT INTO ai_call_log (id, created_at, updated_at, created_by, task, provider, model, prompt_tokens, completion_tokens,
cost_cents, fell_back, fallback_provider, fallback_model, user_id, module_id, matter_id, file_id) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, s.d.Dialect),
			string(id), at, at, string(s.d.System.UserID), task, response.Provider, response.Model, response.PromptTokens, response.CompletionTokens,
			total, fell, fallback.Provider, fallback.Model, nullID(actor.UserID), actor.ModuleID, nullID(matterID), nullID(fileID)); err != nil {
			return err
		}
		_, err := s.d.Audit.Record(ctx, actor, audit.Change{Entity: "ai_call", EntityID: id, Field: "pasu_usage", New: string(raw)})
		return err
	})
}
