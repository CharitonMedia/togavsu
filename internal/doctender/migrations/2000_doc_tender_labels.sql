-- +goose Up
-- The label's tags for the discovery module and search (PRD 8.21): status, provenance,
-- parties and the discovery role, phase and kind, as one JSON object. A version labeled
-- before this migration has an empty object.
ALTER TABLE doc_tender_results ADD COLUMN labels TEXT NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE doc_tender_results DROP COLUMN labels;
