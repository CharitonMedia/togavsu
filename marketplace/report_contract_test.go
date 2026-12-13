package marketplace

import (
	"testing"
	"time"
)

// The API Python contract test runs this handler test and validates the logged
// response bytes against the published OpenAPI schema, without duplicating them.
func TestMKT11ReportHandlerContractResponses(t *testing.T) {
	for _, state := range []string{"pending", "worse", "protected"} {
		t.Run(state, func(t *testing.T) {
			e := reviewListing(t)
			if state != "pending" {
				if err := e.m.Report("192.0.2.1", Report{ModuleID: "review", Reason: "check"}); err != nil {
					t.Fatal(err)
				}
				if state == "worse" {
					scannerFake(t, e, highReviewScan)
				}
				scanOne(t, e)
				// A distinct address can report while the clean image is protected.
				e.now = e.now.Add(time.Hour)
			}
			r := e.do("POST", "/v1/reports", "", map[string]string{"module_id": "review", "reason": "check"})
			expectCode(t, r, 202, "")
			var answer reportResult
			r.json(t, &answer)
			if answer.Hidden != (state != "protected") || (answer.Status == "received_protected") != (state == "protected") || (answer.Message != "") != (state == "worse") {
				t.Fatalf("state=%s response=%s", state, r.body)
			}
			t.Logf("REPORT_CONTRACT_RESPONSE %s", r.body)
		})
	}
}
