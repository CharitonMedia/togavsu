package portablerecon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/settings"
)

func TestMatchingTotals(t *testing.T) {
	res := run(t, load(t, "match.json"))
	if res.Status != StatusReconciled {
		t.Fatalf("status %s blockers %#v", res.Status, res.Blockers)
	}
	if len(res.Blockers) != 0 {
		t.Fatalf("blockers %#v", res.Blockers)
	}
	if len(res.Buckets) != 1 {
		t.Fatalf("buckets %d", len(res.Buckets))
	}
	bucket := res.Buckets[0]
	if !bucket.Reconciled || bucket.CountedMinor != "125000" || bucket.OpeningMinor != "0" {
		t.Fatalf("bucket %#v", bucket)
	}
	if bucket.MovementMinor != "125000" || bucket.StatementMinor != "125000" {
		t.Fatalf("targets %#v", bucket)
	}
	if bucket.MovementDifferenceMinor != "" || bucket.StatementDifferenceMinor != "" {
		t.Fatalf("differences %#v", bucket)
	}
	if strings.Join(bucket.CountedTrustIDs, ",") != "tr-deposit-1,tr-withdraw-1" {
		t.Fatalf("counted %v", bucket.CountedTrustIDs)
	}
	if strings.Join(bucket.PairedBillingIDs, ",") != "bill-pay-1" {
		t.Fatalf("paired %v", bucket.PairedBillingIDs)
	}
	if len(bucket.StagedTrustIDs) != 0 || len(bucket.StagedBillingIDs) != 0 {
		t.Fatalf("staged %#v", bucket)
	}
	// A linked billing payment is the same deposit. Counting it again would total 275000.
	if bucket.CountedMinor == "275000" {
		t.Fatal("linked billing effect was counted twice")
	}
	assertDates(t, res)
}

func TestUnknownCompleteness(t *testing.T) {
	req := load(t, "match.json")
	req.Completeness = CompletenessUnknown
	res := run(t, req)
	expectBlocked(t, res, CodeUnknownCompleteness)
	if res.Buckets[0].Reconciled || res.Buckets[0].CountedMinor != "125000" {
		t.Fatalf("bucket %#v", res.Buckets[0])
	}
}

func TestPartialCompleteness(t *testing.T) {
	req := load(t, "match.json")
	req.Completeness = CompletenessPartial
	res := run(t, req)
	expectBlocked(t, res, CodePartialCompleteness)
	if res.Buckets[0].Reconciled {
		t.Fatal("partial coverage reconciled")
	}
}

func TestBalanceMismatch(t *testing.T) {
	req := load(t, "match.json")
	req.Statements[0].BalanceMinor = "100000"
	req.Controls[0].AmountMinor = "100000"
	res := run(t, req)
	expectBlocked(t, res, CodeBalanceMismatch)
	bucket := res.Buckets[0]
	if bucket.Reconciled || bucket.CountedMinor != "125000" {
		t.Fatalf("bucket %#v", bucket)
	}
	if bucket.MovementDifferenceMinor != "25000" || bucket.StatementDifferenceMinor != "25000" {
		t.Fatalf("differences %#v", bucket)
	}
}

func TestMissingSourceLink(t *testing.T) {
	req := load(t, "match.json")
	req.Links = nil
	res := run(t, req)
	expectBlocked(t, res, CodeMissingSourceLink)
	bucket := res.Buckets[0]
	if bucket.Reconciled || bucket.CountedMinor != "125000" {
		t.Fatalf("bucket %#v", bucket)
	}
	if strings.Join(bucket.StagedBillingIDs, ",") != "bill-pay-1" || len(bucket.PairedBillingIDs) != 0 {
		t.Fatalf("billing %#v", bucket)
	}
}

func TestConflictingSourceLink(t *testing.T) {
	req := load(t, "match.json")
	req.Links[0].Proof = ProofConflict
	res := run(t, req)
	expectBlocked(t, res, CodeConflictingLink)
	bucket := res.Buckets[0]
	if bucket.Reconciled || contains(bucket.CountedTrustIDs, "tr-deposit-1") {
		t.Fatalf("counted %v", bucket.CountedTrustIDs)
	}
	if !contains(bucket.StagedTrustIDs, "tr-deposit-1") || !contains(bucket.StagedBillingIDs, "bill-pay-1") {
		t.Fatalf("staged %#v", bucket)
	}
}

func TestUnverifiedLinkageStaysStaged(t *testing.T) {
	req := load(t, "match.json")
	req.Links[0].Proof = ProofUnverified
	res := run(t, req)
	expectBlocked(t, res, CodeUnverifiedLinkage)
	if contains(res.Buckets[0].CountedTrustIDs, "tr-deposit-1") || res.Buckets[0].Reconciled {
		t.Fatalf("unverified pair counted %#v", res.Buckets[0])
	}
}

func TestVerifiedLinkAmountConflict(t *testing.T) {
	req := load(t, "match.json")
	req.Billing[0].AmountMinor = "-150000"
	res := run(t, req)
	expectBlocked(t, res, CodeConflictingLink)
	if contains(res.Buckets[0].CountedTrustIDs, "tr-deposit-1") {
		t.Fatal("conflicting pair was counted")
	}
}

func TestRefundWithoutOriginal(t *testing.T) {
	req := load(t, "match.json")
	req.Effects = append(req.Effects, TrustEffect{
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-refund-1",
		Kind: "refund", AmountMinor: "-10000", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-22",
		ReversesSourceID: "tr-missing",
	})
	res := run(t, req)
	expectBlocked(t, res, CodeUnverifiedOriginal)
	if contains(res.Buckets[0].CountedTrustIDs, "tr-refund-1") || !contains(res.Buckets[0].StagedTrustIDs, "tr-refund-1") {
		t.Fatalf("refund %#v", res.Buckets[0])
	}
	if res.Buckets[0].Reconciled {
		t.Fatal("refund without an original reconciled")
	}
}

func TestReversalWithoutOriginal(t *testing.T) {
	req := load(t, "match.json")
	req.Effects = append(req.Effects, TrustEffect{
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-reversal-1",
		Kind: "reversal", AmountMinor: "-150000", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-23",
		ReversesSourceID: "tr-missing",
	})
	res := run(t, req)
	expectBlocked(t, res, CodeUnverifiedOriginal)
	if contains(res.Buckets[0].CountedTrustIDs, "tr-reversal-1") || res.Buckets[0].Reconciled {
		t.Fatalf("reversal %#v", res.Buckets[0])
	}
}

func TestVerifiedReversalNets(t *testing.T) {
	req := load(t, "match.json")
	req.Billing = nil
	req.Links = nil
	req.Effects = []TrustEffect{req.Effects[0], {
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-reversal-1",
		Kind: "reversal", AmountMinor: "-150000", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-18",
		ReversesSourceID: "tr-deposit-1",
	}}
	req.Statements[0].BalanceMinor = "0"
	req.Controls[0].AmountMinor = "0"
	res := run(t, req)
	if res.Status != StatusReconciled || res.Buckets[0].CountedMinor != "0" {
		t.Fatalf("status %s bucket %#v blockers %#v", res.Status, res.Buckets[0], res.Blockers)
	}
}

func TestPartialRefund(t *testing.T) {
	req := load(t, "match.json")
	req.Billing = nil
	req.Links = nil
	req.Effects = []TrustEffect{req.Effects[0], {
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-refund-1",
		Kind: "refund", AmountMinor: "-40000", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-18",
		ReversesSourceID: "tr-deposit-1",
	}}
	req.Statements[0].BalanceMinor = "110000"
	req.Controls[0].AmountMinor = "110000"
	res := run(t, req)
	if res.Status != StatusReconciled || res.Buckets[0].CountedMinor != "110000" {
		t.Fatalf("status %s bucket %#v blockers %#v", res.Status, res.Buckets[0], res.Blockers)
	}
}

func TestReversalOfReversalIsNotVerified(t *testing.T) {
	req := load(t, "match.json")
	req.Billing = nil
	req.Links = nil
	req.Effects = []TrustEffect{req.Effects[0], {
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-reversal-1",
		Kind: "reversal", AmountMinor: "-150000", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-18",
		ReversesSourceID: "tr-deposit-1",
	}, {
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-reversal-2",
		Kind: "reversal", AmountMinor: "150000", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-19",
		ReversesSourceID: "tr-reversal-1",
	}}
	req.Statements[0].BalanceMinor = "0"
	req.Controls[0].AmountMinor = "0"
	res := run(t, req)
	expectBlocked(t, res, CodeUnverifiedOriginal)
	if contains(res.Buckets[0].CountedTrustIDs, "tr-reversal-2") {
		t.Fatal("reversal of a reversal was counted")
	}
}

func TestRefundDoesNotMoveMatter(t *testing.T) {
	req := load(t, "match.json")
	req.Billing = nil
	req.Links = nil
	req.Effects = append(req.Effects, TrustEffect{
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-refund-1",
		Kind: "refund", AmountMinor: "-10000", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-2", EffectiveOn: "2026-01-22",
		ReversesSourceID: "tr-deposit-1",
	})
	res := run(t, req)
	expectBlocked(t, res, CodeUnverifiedOriginal)
	if contains(res.Buckets[0].CountedTrustIDs, "tr-refund-1") {
		t.Fatal("refund was applied to a different matter")
	}
}

func TestRefundExceedsOriginal(t *testing.T) {
	req := load(t, "match.json")
	req.Billing = nil
	req.Links = nil
	req.Effects = []TrustEffect{req.Effects[0], {
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-refund-1",
		Kind: "refund", AmountMinor: "-200000", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-18",
		ReversesSourceID: "tr-deposit-1",
	}}
	res := run(t, req)
	expectBlocked(t, res, CodeAmountConflict)
	if contains(res.Buckets[0].CountedTrustIDs, "tr-refund-1") {
		t.Fatal("oversized refund was counted")
	}
}

func TestDuplicateAndReplay(t *testing.T) {
	dup := load(t, "match.json")
	dup.Billing = nil
	dup.Links = nil
	dup.Effects = append(dup.Effects, dup.Effects[0])
	dup.Effects[2].AmountMinor = "100"
	res := run(t, dup)
	expectBlocked(t, res, CodeDuplicate)
	if contains(res.Buckets[0].CountedTrustIDs, "tr-deposit-1") {
		t.Fatal("duplicate deposit was counted")
	}

	replay := load(t, "match.json")
	replay.Billing = nil
	replay.Links = nil
	replay.Effects[0].Replay = true
	res = run(t, replay)
	expectBlocked(t, res, CodeReplay)
	if contains(res.Buckets[0].CountedTrustIDs, "tr-deposit-1") || res.Buckets[0].Reconciled {
		t.Fatalf("replay counted %#v", res.Buckets[0])
	}
}

func TestCurrencyAndDateMismatch(t *testing.T) {
	currency := load(t, "match.json")
	currency.Billing = nil
	currency.Links = nil
	for i := range currency.Effects {
		currency.Effects[i].Currency = "EUR"
	}
	res := run(t, currency)
	expectBlocked(t, res, CodeCurrencyMismatch)
	if len(res.Buckets[0].CountedTrustIDs) != 0 || res.Buckets[0].Reconciled {
		t.Fatalf("currency %#v", res.Buckets[0])
	}

	dates := load(t, "match.json")
	dates.Billing = nil
	dates.Links = nil
	for i := range dates.Effects {
		dates.Effects[i].EffectiveOn = "2026-02-15"
	}
	res = run(t, dates)
	expectBlocked(t, res, CodeDateMismatch)
	if len(res.Buckets[0].CountedTrustIDs) != 0 {
		t.Fatalf("date %#v", res.Buckets[0])
	}
	found := false
	for _, dated := range res.Dates {
		if dated.SourceID == "tr-deposit-1" && dated.EffectiveOn == "2026-02-15" {
			found = true
		}
	}
	if !found {
		t.Fatalf("effective date rewritten %#v", res.Dates)
	}
}

func TestCancellation(t *testing.T) {
	req := load(t, "match.json")
	req.Cancelled = true
	res := run(t, req)
	if res.Status != StatusCancelled || len(res.Buckets) != 0 {
		t.Fatalf("status %s buckets %#v", res.Status, res.Buckets)
	}
	expectBlocked(t, res, CodeCancelled)
	assertDates(t, res)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req.Cancelled = false
	cancelled, err := Reconcile(ctx, req)
	if !errors.Is(err, context.Canceled) || cancelled.Status != StatusCancelled {
		t.Fatalf("ctx status %s err %v", cancelled.Status, err)
	}
}

func TestOpeningBalanceNotInferred(t *testing.T) {
	req := load(t, "match.json")
	req.Statements[0].OpeningMinor = ""
	res := run(t, req)
	expectBlocked(t, res, CodeMissingOpening)
	bucket := res.Buckets[0]
	if bucket.Reconciled || bucket.OpeningMinor != "" || bucket.StatementDifferenceMinor != "" {
		t.Fatalf("opening was inferred %#v", bucket)
	}
	if bucket.CountedMinor != "125000" || bucket.StatementMinor != "125000" {
		t.Fatalf("figures %#v", bucket)
	}
}

func TestMovementControlWithoutStatement(t *testing.T) {
	req := load(t, "match.json")
	req.Statements = nil
	res := run(t, req)
	if res.Status != StatusReconciled || res.Buckets[0].OpeningMinor != "" {
		t.Fatalf("status %s bucket %#v blockers %#v", res.Status, res.Buckets[0], res.Blockers)
	}
}

func TestMattersStaySeparate(t *testing.T) {
	req := load(t, "match.json")
	req.Effects = append(req.Effects, TrustEffect{
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-deposit-2",
		Kind: "deposit", AmountMinor: "5000", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-2", MatterID: "matter-2", EffectiveOn: "2026-01-08",
	})
	req.Statements = append(req.Statements, req.Statements[0])
	req.Statements[1].SourceID = "stmt-2"
	req.Statements[1].ClientID = "client-2"
	req.Statements[1].MatterID = "matter-2"
	req.Statements[1].BalanceMinor = "5000"
	req.Controls = append(req.Controls, req.Controls[0])
	req.Controls[1].SourceID = "ctrl-move-2"
	req.Controls[1].ClientID = "client-2"
	req.Controls[1].MatterID = "matter-2"
	req.Controls[1].AmountMinor = "5000"
	res := run(t, req)
	if res.Status != StatusReconciled || len(res.Buckets) != 2 {
		t.Fatalf("status %s buckets %#v blockers %#v", res.Status, res.Buckets, res.Blockers)
	}
	if res.Buckets[0].MatterID != "matter-1" || res.Buckets[0].CountedMinor != "125000" {
		t.Fatalf("first %#v", res.Buckets[0])
	}
	if res.Buckets[1].MatterID != "matter-2" || res.Buckets[1].CountedMinor != "5000" {
		t.Fatalf("second %#v", res.Buckets[1])
	}
}

func TestSignIsNotFlipped(t *testing.T) {
	req := load(t, "match.json")
	req.Billing = nil
	req.Links = nil
	req.Effects[0].AmountMinor = "-150000"
	res := run(t, req)
	expectBlocked(t, res, CodeSignMismatch)
	if contains(res.Buckets[0].CountedTrustIDs, "tr-deposit-1") {
		t.Fatal("negative deposit was counted as a credit")
	}
}

func TestCurrencyIsNotInferred(t *testing.T) {
	req := load(t, "match.json")
	req.Billing = nil
	req.Links = nil
	req.Effects[0].Currency = ""
	req.Effects[1].Currency = "usd"
	res := run(t, req)
	expectBlocked(t, res, CodeMissingCurrency)
	expectBlocked(t, res, CodeInvalidCurrency)
	if len(res.Buckets[0].CountedTrustIDs) != 0 || res.Buckets[0].Reconciled {
		t.Fatalf("currency inferred %#v", res.Buckets[0])
	}
}

func TestOverflowAndBound(t *testing.T) {
	req := load(t, "match.json")
	req.Billing = nil
	req.Links = nil
	req.Effects[0].AmountMinor = "9223372036854775808"
	res := run(t, req)
	expectBlocked(t, res, CodeOverflow)
	if contains(res.Buckets[0].CountedTrustIDs, "tr-deposit-1") {
		t.Fatal("overflow amount was counted")
	}

	req = load(t, "match.json")
	req.Limit = 1
	res = run(t, req)
	expectBlocked(t, res, CodeBoundExceeded)
	if len(res.Buckets) != 0 {
		t.Fatalf("over-limit run produced buckets %#v", res.Buckets)
	}
}

func TestDeterministicOrder(t *testing.T) {
	req := load(t, "match.json")
	left := run(t, req)
	req.Effects[0], req.Effects[1] = req.Effects[1], req.Effects[0]
	right := run(t, req)
	if !reflect.DeepEqual(left, right) {
		t.Fatalf("order changed result\n%#v\n%#v", left, right)
	}
}

func TestDecodeContract(t *testing.T) {
	body := string(readFixture(t, "match.json"))
	if _, err := DecodeRequest(strings.NewReader(strings.Replace(body, `"kind": "deposit"`, `"kind": "deposit", "description": "Ada Example"`, 1))); err == nil {
		t.Fatal("description was accepted")
	}
	if _, err := DecodeRequest(strings.NewReader(strings.Replace(body, `"amount_minor": "150000"`, `"amount_minor": 150000`, 1))); err == nil {
		t.Fatal("numeric amount was accepted")
	}
	dup := strings.Replace(body, `"completeness": "complete"`, `"completeness": "complete", "completeness": "partial"`, 1)
	if _, err := DecodeRequest(strings.NewReader(dup)); err == nil {
		t.Fatal("duplicate field was accepted")
	}
	res := run(t, load(t, "match.json"))
	encoded, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"description", "Ada", "Example", "memo", "client name"} {
		if strings.Contains(string(encoded), banned) {
			t.Fatalf("result contains %q", banned)
		}
	}
}

func TestNilContext(t *testing.T) {
	if _, err := Reconcile(nil, Request{}); err == nil {
		t.Fatal("nil context")
	}
}

func TestSourceHasNoTunables(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if msgs := settings.ScanSource(name, string(body)); len(msgs) != 0 {
			t.Fatalf("settings check:\n%s", strings.Join(msgs, "\n"))
		}
	}
}

func assertDates(t *testing.T, res Result) {
	t.Helper()
	wantImport := time.Date(2026, 3, 15, 18, 4, 0, 0, time.UTC)
	if !res.ImportAt.Equal(wantImport) {
		t.Fatalf("import %s", res.ImportAt)
	}
	var deposit time.Time
	for _, dated := range res.Dates {
		if !dated.ImportAt.Equal(wantImport) {
			t.Fatalf("date import %s", dated.ImportAt)
		}
		if dated.SourceID == "tr-deposit-1" {
			if dated.EffectiveOn != "2026-01-05" {
				t.Fatalf("effective %s", dated.EffectiveOn)
			}
			parsed, err := time.Parse(time.DateOnly, dated.EffectiveOn)
			if err != nil {
				t.Fatal(err)
			}
			deposit = parsed
		}
	}
	if deposit.IsZero() || deposit.Equal(res.ImportAt) {
		t.Fatal("effective date was not kept apart from the import timestamp")
	}
}

func load(t *testing.T, name string) Request {
	t.Helper()
	req, err := DecodeRequest(bytes.NewReader(readFixture(t, name)))
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func run(t *testing.T, req Request) Result {
	t.Helper()
	res, err := Reconcile(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func expectBlocked(t *testing.T, res Result, code string) {
	t.Helper()
	if res.Status == StatusReconciled {
		t.Fatalf("reconciled with %s", code)
	}
	for _, blocker := range res.Blockers {
		if blocker.Code == code {
			return
		}
	}
	t.Fatalf("missing %s in %#v", code, res.Blockers)
}

func contains(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}
