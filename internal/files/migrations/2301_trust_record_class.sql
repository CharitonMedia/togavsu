-- +goose Up
-- PRD batch 3 section 7.8: a signed trust reconciliation's report PDF is a file record of
-- class trust_record. Expand-only: the class check takes one more value.
ALTER TABLE files DROP CONSTRAINT files_financial_class_check;
ALTER TABLE files ADD CONSTRAINT files_financial_class_check CHECK (financial_class IN ('general', 'receipt', 'invoice_pdf', 'trust_record'));

-- +goose Down
ALTER TABLE files DROP CONSTRAINT files_financial_class_check;
ALTER TABLE files ADD CONSTRAINT files_financial_class_check CHECK (financial_class IN ('general', 'receipt', 'invoice_pdf'));
