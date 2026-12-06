-- +goose Up
-- PMS payment metadata (fee_type, processed_at, failure_reason, webhook_payload,
-- refunded_at, refund_confirmation_id) stays in the existing payment document.
-- Log equivalents use the existing transactional document store: one UUID per
-- delivery/error, with raw payload and received-at in the body, never deduplicated.
CREATE UNIQUE INDEX billing_lawpay_transaction ON core.billing_records ((body::jsonb->>'ReferenceNumber'))
WHERE kind = 'payment' AND body::jsonb->>'Source' = 'lawpay' AND body::jsonb->>'ReferenceNumber' <> '';
CREATE INDEX billing_lawpay_webhook_transaction ON core.billing_records ((body::jsonb->>'lawpay_transaction_id'))
WHERE kind = 'lawpay_webhook_log';
CREATE INDEX billing_payment_error_matter ON core.billing_records ((body::jsonb->>'matter_id'))
WHERE kind = 'payment_error_log';

-- Conflict audit records have their own seal; they are not trust ledger rows.
CREATE TABLE core.conflict_audit_records (
 id TEXT PRIMARY KEY,
 matter_id TEXT NOT NULL REFERENCES core.matters(id) ON DELETE RESTRICT,
 created_at TIMESTAMPTZ NOT NULL,
 updated_at TIMESTAMPTZ NOT NULL,
 created_by TEXT NOT NULL REFERENCES core.users(id) ON DELETE RESTRICT,
 body JSONB NOT NULL CHECK (jsonb_typeof(body) = 'object'),
 login_attempts JSONB NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(login_attempts) = 'array'),
 sealed_at TIMESTAMPTZ,
 CHECK (body->>'matter_id' IS NOT NULL AND body->>'matter_id' = matter_id::text),
 CHECK (body->>'conflict_type' IS NOT NULL AND body->>'conflict_type' IN ('client_level','matter_level'))
);
-- SQL string bodies keep functions opaque to the existing core-table inventory.
-- Module migration validation is unchanged.
-- +goose StatementBegin
CREATE FUNCTION core.guard_conflict_audit_record() RETURNS trigger LANGUAGE plpgsql AS '
DECLARE
 required_key TEXT;
 old_attempts JSONB;
 has_user BOOLEAN;
BEGIN
 IF TG_OP IN (''DELETE'',''TRUNCATE'') THEN
  RAISE EXCEPTION ''Conflict audit records cannot be deleted'';
 END IF;
 IF TG_OP = ''UPDATE'' AND OLD.sealed_at IS NOT NULL THEN
  SELECT COALESCE(jsonb_agg(value ORDER BY ord), ''[]''::jsonb) INTO old_attempts
   FROM jsonb_array_elements(NEW.login_attempts) WITH ORDINALITY AS a(value, ord)
   WHERE ord <= jsonb_array_length(OLD.login_attempts);
  IF (to_jsonb(NEW) - ''login_attempts'') IS DISTINCT FROM (to_jsonb(OLD) - ''login_attempts'')
   OR jsonb_array_length(NEW.login_attempts) <= jsonb_array_length(OLD.login_attempts)
   OR old_attempts IS DISTINCT FROM OLD.login_attempts THEN
   RAISE EXCEPTION ''Sealed conflict audit records allow only appended login attempts'';
  END IF;
  RETURN NEW;
 END IF;
 IF NEW.sealed_at IS NOT NULL THEN
  FOREACH required_key IN ARRAY ARRAY[''intake_submitted_at'',''check_run_at'',''flag_surfaced_at'',''no_go_decision_at'',''data_purge_at'',''email_sent_at''] LOOP
   IF NULLIF(NEW.body->>required_key, '''') IS NULL
    OR (NEW.body->>required_key)::timestamptz <= ''0001-01-01T00:00:00Z''::timestamptz THEN
    RAISE EXCEPTION ''Conflict audit seal requires %'', required_key;
   END IF;
  END LOOP;
  FOREACH required_key IN ARRAY ARRAY[''fields_deleted'',''fields_retained''] LOOP
   IF jsonb_typeof(NEW.body->required_key) IS DISTINCT FROM ''array''
    OR jsonb_array_length(NEW.body->required_key) = 0 THEN
    RAISE EXCEPTION ''Conflict audit seal requires %'', required_key;
   END IF;
  END LOOP;
  SELECT EXISTS(SELECT 1 FROM core.users WHERE contact_id = NEW.body->>''contact_id''
   AND roles::jsonb ? ''client'') INTO has_user;
  IF has_user THEN
   IF NEW.body->>''account_lock_outcome'' IS DISTINCT FROM ''locked''
    OR NULLIF(NEW.body->>''account_locked_at'','''') IS NULL
    OR (NEW.body->>''account_locked_at'')::timestamptz <= ''0001-01-01T00:00:00Z''::timestamptz THEN
    RAISE EXCEPTION ''Conflict audit seal requires account_locked_at for a core Client user'';
   END IF;
  ELSIF NEW.body->>''account_lock_outcome'' IS DISTINCT FROM ''not locked''
    OR NEW.body->>''account_locked_at'' IS NOT NULL THEN
   RAISE EXCEPTION ''Conflict audit seal requires not locked when no core Client user exists'';
  END IF;
  IF NULLIF(NEW.body->>''refund_error'','''') IS NULL AND
   (NULLIF(NEW.body->>''refund_issued_at'','''') IS NULL
    OR (NEW.body->>''refund_issued_at'')::timestamptz <= ''0001-01-01T00:00:00Z''::timestamptz) THEN
   RAISE EXCEPTION ''Conflict audit seal requires a refund-issued timestamp or recorded error'';
  END IF;
 END IF;
 RETURN NEW;
END ';
-- +goose StatementEnd
CREATE TRIGGER conflict_audit_guard BEFORE INSERT OR UPDATE OR DELETE ON core.conflict_audit_records
 FOR EACH ROW EXECUTE FUNCTION core.guard_conflict_audit_record();
CREATE TRIGGER conflict_audit_no_truncate BEFORE TRUNCATE ON core.conflict_audit_records
 FOR EACH STATEMENT EXECUTE FUNCTION core.guard_conflict_audit_record();
-- +goose StatementBegin
CREATE FUNCTION core.seal_conflict_audit_record(record_id TEXT) RETURNS void LANGUAGE plpgsql AS '
BEGIN
 UPDATE core.conflict_audit_records SET sealed_at = CURRENT_TIMESTAMP WHERE id = record_id;
 IF NOT FOUND THEN RAISE EXCEPTION ''Conflict audit record not found''; END IF;
END ';
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION core.seal_conflict_audit_record(TEXT);
DROP TABLE core.conflict_audit_records;
DROP FUNCTION core.guard_conflict_audit_record();
DROP INDEX core.billing_payment_error_matter;
DROP INDEX core.billing_lawpay_webhook_transaction;
DROP INDEX core.billing_lawpay_transaction;
