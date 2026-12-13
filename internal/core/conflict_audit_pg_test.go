package core

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

func TestConflictAuditSealRequirementsAndImmutability(t *testing.T) {
	f, _ := pmsCore(t)
	matter, contact := f.matter("Seal requirements", "seal@example.test", nil)
	ctx := context.Background()
	p := testkit.Caller(t, f.app.Identity, f.atty.kit()).Principal
	if _, err := f.app.Practice.CreateConflict(ctx, p, practice.ConflictInput{Name: "Seal requirements", Reason: "Synthetic", Scope: "client"}); err != nil {
		t.Fatal(err)
	}
	run, err := f.app.Practice.RunConflictCheck(ctx, p, domain.ID(matter), "Seal requirements")
	if err != nil {
		t.Fatal(err)
	}
	// Select the explicit client-level conflict hit rather than the contact hit.
	var hitID domain.ID
	for _, hit := range run.Hits {
		if hit.MatchedRecordType == "conflict_record" {
			hitID = hit.ID
		}
	}
	cleared, err := f.app.Practice.DecideConflict(ctx, p, hitID, practice.DecisionClear, "Synthetic earlier review")
	if err != nil {
		t.Fatal(err)
	}
	var reviewTime string
	if err := f.app.Pool.QueryRow(`SELECT body::jsonb->>'CreatedAt' FROM core.practice_records WHERE kind='review' AND id=$1`, cleared.ReviewID).Scan(&reviewTime); err != nil {
		t.Fatal(err)
	}
	earliest, err := time.Parse(time.RFC3339Nano, reviewTime)
	if err != nil {
		t.Fatal(err)
	}
	hit, err := f.app.Practice.DecideConflict(ctx, p, hitID, practice.DecisionNoGo, "Synthetic reason")
	if err != nil || hit.NoGo == nil || !hit.NoGo.Success {
		t.Fatalf("No-Go: %+v %v", hit, err)
	}
	id := hit.NoGo.AuditRecordID
	var raw []byte
	var sealed time.Time
	if err := f.app.Pool.QueryRow(`SELECT body, sealed_at FROM core.conflict_audit_records WHERE id=$1`, id).Scan(&raw, &sealed); err != nil {
		t.Fatal(err)
	}
	var record practice.NoGoAudit
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	if sealed.IsZero() || !record.ConflictFlag || record.ConflictType != "client_level" || record.ConflictReason != "Synthetic reason" || record.DecidedBy != p.UserID || record.MatterID != domain.ID(matter) || record.ClientEmail != "seal@example.test" || record.ClientName == "" || record.EmailDeliveryConfirmation != "sent" || record.AccountLockStatus != "not locked" || record.AccountLockedAt != nil {
		t.Fatalf("audit evidence: %+v", record)
	}
	if !record.CheckRunAt.Equal(earliest) || !record.FlagSurfacedAt.Equal(earliest) {
		t.Fatalf("audit did not use earliest conflict review: %+v want %v", record, earliest)
	}
	if len(record.FieldsDeleted) != 4 || len(record.FieldsRetained) != 5 || record.RefundError == "" {
		t.Fatalf("audit lists/outcome: %+v", record)
	}
	if f.count(`SELECT jsonb_array_length(login_attempts) FROM core.conflict_audit_records WHERE id=$1`, id) != 0 {
		t.Fatal("initial login attempts")
	}
	insert := func(body map[string]any) domain.ID {
		t.Helper()
		newID, err := domain.NewID()
		if err != nil {
			t.Fatal(err)
		}
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.app.Pool.Exec(`INSERT INTO core.conflict_audit_records(id,matter_id,created_at,updated_at,created_by,body)
SELECT $1,matter_id,created_at,updated_at,created_by,$2::jsonb FROM core.conflict_audit_records WHERE id=$3`, newID, string(payload), id)
		if err != nil {
			t.Fatal(err)
		}
		return newID
	}
	baseline := func() map[string]any {
		var b map[string]any
		if err := json.Unmarshal(raw, &b); err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, key := range []string{"intake_submitted_at", "check_run_at", "flag_surfaced_at", "no_go_decision_at", "data_purge_at", "email_sent_at", "fields_deleted", "fields_retained", "account_lock_outcome", "refund_error"} {
		t.Run("missing_"+key, func(t *testing.T) {
			body := baseline()
			delete(body, key)
			newID := insert(body)
			if _, err := f.app.Pool.Exec(`SELECT core.seal_conflict_audit_record($1)`, newID); err == nil {
				t.Fatal("sealed without " + key)
			}
			if f.count(`SELECT count(*) FROM core.conflict_audit_records WHERE id=$1 AND sealed_at IS NULL`, newID) != 1 {
				t.Fatal("failed seal changed sealed_at")
			}
			if _, err := f.app.Pool.Exec(`DELETE FROM core.conflict_audit_records WHERE id=$1`, newID); err == nil {
				t.Fatal("deleted unsealed audit")
			}
		})
	}
	for _, key := range []string{"fields_deleted", "fields_retained"} {
		body := baseline()
		body[key] = []string{}
		if _, err := f.app.Pool.Exec(`SELECT core.seal_conflict_audit_record($1)`, insert(body)); err == nil {
			t.Fatal("sealed empty " + key)
		}
	}
	// A refund-issued timestamp is sufficient without a refund error.
	body := baseline()
	body["refund_error"] = ""
	body["refund_issued_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := f.app.Pool.Exec(`SELECT core.seal_conflict_audit_record($1)`, insert(body)); err != nil {
		t.Fatal(err)
	}
	// With a core Client user, an account lock timestamp becomes mandatory.
	pmsClient(t, f, contact, "seal@example.test")
	body = baseline()
	body["account_lock_outcome"] = "locked"
	if _, err := f.app.Pool.Exec(`SELECT core.seal_conflict_audit_record($1)`, insert(body)); err == nil {
		t.Fatal("sealed a user lock without timestamp")
	}
	body["account_locked_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := f.app.Pool.Exec(`SELECT core.seal_conflict_audit_record($1)`, insert(body)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Pool.Exec(`SELECT core.seal_conflict_audit_record($1)`, insert(baseline())); err == nil {
		t.Fatal("not locked accepted with a core user")
	}

	for _, q := range []string{
		`UPDATE core.conflict_audit_records SET body=jsonb_set(body,'{conflict_reason}','"changed"') WHERE id=$1`,
		`UPDATE core.conflict_audit_records SET sealed_at=NULL WHERE id=$1`,
		`UPDATE core.conflict_audit_records SET updated_at=CURRENT_TIMESTAMP WHERE id=$1`,
		`DELETE FROM core.conflict_audit_records WHERE id=$1`,
	} {
		if _, err := f.app.Pool.Exec(q, id); err == nil {
			t.Fatal("sealed mutation accepted: " + q)
		}
	}
	if _, err := f.app.Pool.Exec(`TRUNCATE core.conflict_audit_records`); err == nil {
		t.Fatal("audit truncated")
	}
	if _, err := f.app.Pool.Exec(`UPDATE core.conflict_audit_records SET login_attempts=login_attempts || '[{"at":"synthetic","result":"denied"}]'::jsonb WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	for _, attempts := range []string{`[]`, `[{"at":"replacement"}]`, `[{"at":"prepended"},{"at":"synthetic","result":"denied"}]`} {
		if _, err := f.app.Pool.Exec(`UPDATE core.conflict_audit_records SET login_attempts=$2::jsonb WHERE id=$1`, id, attempts); err == nil {
			t.Fatal("replaced login attempts: " + attempts)
		}
	}
	if _, err := f.app.Pool.Exec(`UPDATE core.conflict_audit_records SET login_attempts=login_attempts || '[{"at":"second"}]'::jsonb WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	var after []byte
	if err := f.app.Pool.QueryRow(`SELECT body FROM core.conflict_audit_records WHERE id=$1`, id).Scan(&after); err != nil || string(raw) != string(after) {
		t.Fatal("appending login changed evidence", err)
	}
}

func TestPortalDirectInvoicePaymentReturns422(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Invoice refusal", "invoice-refusal@example.test", nil)
	c := pmsClient(t, f, contact, "invoice-refusal@example.test")
	result := c.must(422, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "invoice_pay", "matter_id": matter})
	if !strings.Contains(result.body, "Use trust deposit") || g.ChargeCalls != 0 || f.count(`SELECT count(*) FROM core.payments`) != 0 || f.count(`SELECT count(*) FROM core.trust_ledger`) != 0 {
		t.Fatal("invoice payment reached gateway or changed money", result.body)
	}
}

func TestNoGoFailureReportsRefundToStaff(t *testing.T) {
	for _, failure := range []string{"email", "seal"} {
		t.Run(failure, func(t *testing.T) {
			f, g := pmsCore(t)
			matter, contact := f.matter("Staff failure outcome", "failure@example.test", nil)
			pmsClient(t, f, contact, "failure@example.test")
			f.staff.must(200, "POST", "/api/v1/operating/pay", map[string]any{"token_id": fake.CardToken, "fee_type": "standard_consultation", "matter_id": matter, "contact_id": contact})
			p := testkit.Caller(t, f.app.Identity, f.atty.kit()).Principal
			ctx := context.Background()
			if _, err := f.app.Practice.CreateConflict(ctx, p, practice.ConflictInput{Name: "Staff failure outcome", Reason: "Synthetic conflict", Scope: "matter"}); err != nil {
				t.Fatal(err)
			}
			run, err := f.app.Practice.RunConflictCheck(ctx, p, domain.ID(matter), "Staff failure outcome")
			if err != nil || len(run.Hits) == 0 {
				t.Fatalf("run %+v %v", run, err)
			}
			if failure == "email" {
				f.smtp.setReject(true)
			} else {
				su := f.superuser()
				defer su.Close()
				if _, err := su.Exec(`ALTER TABLE core.conflict_audit_records ADD CONSTRAINT staff_seal_failure CHECK(sealed_at IS NULL) NOT VALID`); err != nil {
					t.Fatal(err)
				}
			}
			result := f.atty.must(409, "POST", "/practice/conflict-checks/"+string(run.ID)+"/decisions", url.Values{"hit_id": {string(run.Hits[0].ID)}, "decision": {"no_go"}, "reason": {"Synthetic failure"}, "csrf": {f.atty.csrf}})
			var receipt string
			if err := f.app.Pool.QueryRow(`SELECT body::jsonb->>'refund_confirmation_id' FROM core.billing_records WHERE kind='payment' AND body::jsonb->>'Status'='reversed'`).Scan(&receipt); err != nil {
				t.Fatal(err)
			}
			for _, text := range []string{"No-Go sequence failed", "Refund issued:", receipt, "17500 cents", "the refund stands"} {
				if text == "" || !strings.Contains(result.body, text) {
					t.Fatalf("staff lack %q: %s", text, result.body)
				}
			}
			if g.RefundCalls != 1 || f.count(`SELECT count(*) FROM core.conflict_audit_records`) != 0 || f.count(`SELECT count(*) FROM core.users WHERE contact_id=$1 AND active=1`, contact) != 1 {
				t.Fatal("failure boundary")
			}
			sent := len(f.smtp.to("failure@example.test"))
			if failure == "email" && sent != 0 || failure == "seal" && sent != 1 {
				t.Fatalf("email outcome after %s failure: %d", failure, sent)
			}
		})
	}
}
