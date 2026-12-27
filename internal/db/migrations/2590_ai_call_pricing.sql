-- +goose Up
-- d08-ai-call-pricing range 2590-2599.
-- Persist the call-time pricing kind so later price-table edits cannot relabel
-- historical AI calls. Empty means a legacy row recorded before this column.
ALTER TABLE ai_call_log ADD COLUMN pricing TEXT NOT NULL DEFAULT ''
  CHECK (pricing IN ('', 'priced', 'free', 'unpriced'));

-- +goose Down
ALTER TABLE ai_call_log DROP COLUMN pricing;
