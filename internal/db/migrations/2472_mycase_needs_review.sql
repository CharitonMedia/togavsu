-- +goose Up
ALTER TABLE matters DROP CONSTRAINT matters_billing_type_check;
ALTER TABLE matters ADD CONSTRAINT matters_billing_type_check
  CHECK (billing_type IN ('', 'flat', 'hourly', 'mixed', 'contingency', 'pro_bono'));

CREATE TABLE mycase_needs_review (
  matter_id TEXT NOT NULL REFERENCES matters(id) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED,
  field TEXT NOT NULL,
  source_value TEXT NOT NULL,
  reason TEXT NOT NULL,
  resolved_at TIMESTAMPTZ,
  PRIMARY KEY (matter_id, field)
);

-- +goose Down
DROP TABLE mycase_needs_review;
ALTER TABLE matters DROP CONSTRAINT matters_billing_type_check;
ALTER TABLE matters ADD CONSTRAINT matters_billing_type_check
  CHECK (billing_type IN ('flat', 'hourly', 'mixed', 'contingency', 'pro_bono'));
