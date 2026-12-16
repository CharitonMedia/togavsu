package core

import (
	"bytes"
	"log"
	"net/http"
	"os"
	"strings"
	"testing"
)

// TestPaymentClientErrorLegacyFields: an older pay page or portal module still sends
// error_message and page_url beside the code. The report is accepted (204) and stored with
// only the matter, the code (or "other") and the page the server knows; the two values are
// discarded unread, so no row and no log line holds them. A non-string value in either
// field, and any other field, is still refused with 400 and stores nothing.
func TestPaymentClientErrorLegacyFields(t *testing.T) {
	f, _ := pmsCore(t)
	matter, contact := f.matter("Legacy client error", "legacy-error@example.test", nil)
	c := pmsClient(t, f, contact, "legacy-error@example.test")
	const message = "Synthetic legacy message 4242818175753939"
	const page = "https://legacy.example.test/portal/pay?marker=synthetic-legacy-page"
	rows := func() int {
		return f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log' AND body::jsonb->>'matter_id'=$1`, matter)
	}

	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)

	for code, want := range map[string]string{"PAY-104": "PAY-104", "PAY-UNKNOWN": "other"} {
		if res := c.do("POST", "/api/v1/portal/pay/client-error", map[string]any{"matter_id": matter, "error_code": code, "error_message": message, "page_url": page}); res.code != http.StatusNoContent {
			t.Fatalf("legacy report %s: %d %s", code, res.code, res.body)
		}
		if n := f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log' AND body::jsonb->>'matter_id'=$1
			AND body::jsonb->>'error_code'=$2 AND body::jsonb->>'page'='/portal/pay'`, matter, want); n != 1 {
			t.Fatalf("legacy report %s stored as %s: %d rows; want 1", code, want, n)
		}
	}
	if n := rows(); n != 2 {
		t.Fatalf("legacy reports stored %d rows; want 2", n)
	}
	if n := f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log' AND (body::jsonb ? 'error_message' OR body::jsonb ? 'page_url'
		OR body::jsonb ? 'user_agent' OR body LIKE '%Synthetic legacy%' OR body LIKE '%synthetic-legacy-page%' OR body LIKE '%4242818175753939%')`); n != 0 {
		t.Fatalf("%d payment error rows hold a legacy field or its value", n)
	}

	// A legacy field that isn't a string, or any other field, is refused and stores nothing.
	for name, body := range map[string]map[string]any{
		"number message": {"matter_id": matter, "error_code": "PAY-104", "error_message": 4242},
		"object page":    {"matter_id": matter, "error_code": "PAY-104", "page_url": map[string]any{"href": page}},
		"other field":    {"matter_id": matter, "error_code": "PAY-104", "error_message": message, "detail": message},
		"user agent":     {"matter_id": matter, "error_code": "PAY-104", "user_agent": message},
	} {
		if res := c.do("POST", "/api/v1/portal/pay/client-error", body); res.code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s; want 400", name, res.code, res.body)
		}
	}
	if n := rows(); n != 2 {
		t.Fatalf("refused reports stored rows: %d; want 2", n)
	}

	log.SetOutput(os.Stderr)
	for _, marker := range []string{"Synthetic legacy", "synthetic-legacy-page", "4242818175753939"} {
		if strings.Contains(logged.String(), marker) {
			t.Fatalf("a log line holds the legacy value %q", marker)
		}
	}
}
