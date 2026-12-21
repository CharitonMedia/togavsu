package doctender

import (
	"context"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// RecordPasuAICall writes the normal append-only call row, sharing model prices
// and its ID with the separate durable transport receipt. Legacy non-null
// numeric storage uses placeholders only when the adjacent usage marker says
// unavailable. Native readers project null values for those rows.
func (s *Service) RecordPasuAICall(ctx context.Context, actor domain.Principal, id domain.ID, task string, response Response, fallback Route, fileID, matterID domain.ID, known bool) error {
	if known {
		prices, err := s.prices(ctx)
		if err != nil {
			return err
		}
		return s.insertPasuAICall(ctx, actor, id, task, response, fallback, fileID, matterID, prices.costCents(response.Model, response.PromptTokens, response.CompletionTokens), true)
	}
	response.PromptTokens, response.CompletionTokens = zero, zero
	return s.insertPasuAICall(ctx, actor, id, task, response, fallback, fileID, matterID, int64(zero), false)
}

func (s *Service) insertPasuAICall(ctx context.Context, actor domain.Principal, id domain.ID, task string, response Response, fallback Route, fileID, matterID domain.ID, cost int64, known bool) error {
	return audit.WithTx(ctx, s.d.Pool, func(ctx context.Context) error {
		at := us(s.now())
		fell := zero
		if response.FellBack {
			fell = one
		}
		if _, err := audit.Conn(ctx, s.d.Pool).ExecContext(ctx, db.Rebind(`INSERT INTO ai_call_log (id, created_at, updated_at, created_by, task, provider, model, prompt_tokens, completion_tokens,
cost_cents, fell_back, fallback_provider, fallback_model, user_id, module_id, matter_id, file_id) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, s.d.Dialect),
			string(id), at, at, string(s.d.System.UserID), task, response.Provider, response.Model, response.PromptTokens, response.CompletionTokens,
			cost, fell, fallback.Provider, fallback.Model, nullID(actor.UserID), actor.ModuleID, nullID(matterID), nullID(fileID)); err != nil {
			return err
		}
		state := "unknown"
		if known {
			state = "reported"
		}
		_, err := s.d.Audit.Record(ctx, actor, audit.Change{Entity: "ai_call", EntityID: id, Field: "pasu_usage", New: state})
		return err
	})
}
