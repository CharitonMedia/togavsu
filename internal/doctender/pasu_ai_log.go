package doctender

import (
	"context"
	"encoding/json"
	"math"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// PasuLoggedAttempt links separately realized transport outcomes to one native history row.
type PasuLoggedAttempt struct {
	Route     Route
	Outcome   domain.ID
	Facts     PasuAttemptFacts
	Succeeded bool
}

// PasuUsageLog is the typed, secret-free sibling metadata of a native AI log row.
// Independent counters are nullable; an unknown price never implies a free call.
type PasuUsageLog struct {
	Last  PasuUsageAttempt  `json:"last"`
	Prior *PasuUsageAttempt `json:"prior,omitempty"`
}

type PasuUsageAttempt struct {
	Outcome          domain.ID `json:"outcome"`
	PromptTokens     *int      `json:"prompt_tokens"`
	CompletionTokens *int      `json:"completion_tokens"`
	CostCents        *int64    `json:"cost_cents"`
	Succeeded        bool      `json:"succeeded"`
}

// RecordPasuAICall persists the logical call on every terminal path, including
// all realized failed attempts. It shares existing native call, audit and
// pricing storage without changing legacy writers.
func (s *Service) RecordPasuAICall(ctx context.Context, actor domain.Principal, task string, last PasuLoggedAttempt, prior *PasuLoggedAttempt, fileID, matterID domain.ID) error {
	var prices modelPrices
	if last.Facts.UsageReported || prior != nil && prior.Facts.UsageReported {
		var err error
		prices, err = s.prices(ctx)
		if err != nil {
			// A failed price lookup must not discard known provider counters.
			prices = nil
		}
	}
	var total int64
	project := func(a PasuLoggedAttempt) PasuUsageAttempt {
		f := a.Facts
		out := PasuUsageAttempt{Outcome: a.Outcome, PromptTokens: f.PromptTokens, CompletionTokens: f.CompletionTokens, Succeeded: a.Succeeded}
		_, priced := prices[a.Route.Model]
		if priced && f.PromptTokens != nil && f.CompletionTokens != nil && (!f.ModelReported || f.ModelMatched) {
			// Two attempts may be summed then converted from cents to
			// microdollars. Reject out-of-range estimates instead of
			// showing a negative or false zero.
			const safeAttemptCents = math.MaxInt64 / 20000
			cost := prices.costCents(a.Route.Model, *f.PromptTokens, *f.CompletionTokens)
			if cost >= int64(zero) && cost <= safeAttemptCents {
				out.CostCents = &cost
				total += cost
			}
		}
		return out
	}
	usage := PasuUsageLog{Last: project(last)}
	var earlier Route
	fell := zero
	if prior != nil {
		fell, earlier = one, prior.Route
		p := project(*prior)
		usage.Prior = &p
	}
	raw, err := json.Marshal(usage)
	if err != nil {
		return err
	}
	token := func(value *int) int {
		if value == nil {
			return zero
		}
		return *value
	}
	return audit.WithTx(ctx, s.d.Pool, func(ctx context.Context) error {
		at := us(s.now())
		if _, err := audit.Conn(ctx, s.d.Pool).ExecContext(ctx, db.Rebind(`INSERT INTO ai_call_log (id, created_at, updated_at, created_by, task, provider, model, prompt_tokens, completion_tokens,
cost_cents, fell_back, fallback_provider, fallback_model, user_id, module_id, matter_id, file_id) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, s.d.Dialect),
			string(last.Outcome), at, at, string(s.d.System.UserID), task, last.Route.Provider, last.Route.Model, token(usage.Last.PromptTokens), token(usage.Last.CompletionTokens),
			total, fell, earlier.Provider, earlier.Model, nullID(actor.UserID), actor.ModuleID, nullID(matterID), nullID(fileID)); err != nil {
			return err
		}
		_, err := s.d.Audit.Record(ctx, actor, audit.Change{Entity: "ai_call", EntityID: last.Outcome, Field: "pasu_usage", New: string(raw)})
		return err
	})
}
