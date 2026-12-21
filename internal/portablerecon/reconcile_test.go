package portablerecon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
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

func TestAdjacentPeriodOpeningMatchesPriorClosing(t *testing.T) {
	req := load(t, "match.json")
	next := req.Statements[0]
	next.SourceID = "stmt-2"
	next.PeriodStart = "2026-02-01"
	next.PeriodEnd = "2026-02-28"
	next.StatementOn = next.PeriodEnd
	next.OpeningMinor = next.BalanceMinor
	req.Statements = append(req.Statements, next)
	if res := run(t, req); res.Status != StatusReconciled {
		t.Fatalf("matching balance should reconcile: %#v", res.Blockers)
	}
	req.Statements[1].OpeningMinor = "120000"
	req.Statements[1].BalanceMinor = "120000"
	res := run(t, req)
	expectBlocked(t, res, CodeBalanceMismatch)
	for _, bucket := range res.Buckets {
		if bucket.Reconciled {
			t.Fatalf("period adjacent to disputed balance reconciled: %#v", bucket)
		}
	}
	req.Statements = req.Statements[:1]
	movement := req.Controls[0]
	movement.SourceID, movement.PeriodStart, movement.PeriodEnd = "movement-2", next.PeriodStart, next.PeriodEnd
	movement.AmountMinor = "0"
	closing := movement
	closing.SourceID, closing.Kind = "closing-2", ControlClosing
	closing.OpeningMinor, closing.AmountMinor = "120000", "120000"
	req.Controls = append(req.Controls, movement, closing)
	res = run(t, req)
	want := []Blocker{{Code: CodeBalanceMismatch, SourceIDs: []string{closing.SourceID, req.Statements[0].SourceID}}}
	if res.Status != StatusBlocked || !reflect.DeepEqual(res.Blockers, want) {
		t.Fatalf("mixed controls: status %s, blockers %#v, want %#v", res.Status, res.Blockers, want)
	}
}

func TestMovementOnlyPeriodCarriesPriorClosing(t *testing.T) {
	req := load(t, "match.json")
	movement := req.Controls[0]
	movement.SourceID, movement.PeriodStart, movement.PeriodEnd = "feb-movement", "2026-02-01", "2026-02-28"
	movement.AmountMinor = "0"
	req.Controls = append(req.Controls, movement)

	march := req.Statements[0]
	march.SourceID, march.PeriodStart, march.PeriodEnd = "march-statement", "2026-03-01", "2026-03-31"
	march.StatementOn = march.PeriodEnd
	march.OpeningMinor = march.BalanceMinor
	req.Statements = append(req.Statements, march)
	if res := run(t, req); res.Status != StatusReconciled {
		t.Fatalf("matching balances should reconcile: %#v", res.Blockers)
	}
	req.Statements[1].OpeningMinor, req.Statements[1].BalanceMinor = "1", "1"
	expectBlocked(t, run(t, req), CodeBalanceMismatch)
}

func TestVerifiedLinkRequiresCompatibleKinds(t *testing.T) {
	for _, kind := range []string{"flat_fee_credit", "unknown"} {
		t.Run(kind, func(t *testing.T) {
			req := load(t, "match.json")
			req.Billing[0].Kind = kind
			res := run(t, req)
			expectBlocked(t, res, CodeConflictingLink)
			if contains(res.Buckets[0].CountedTrustIDs, "tr-deposit-1") || contains(res.Buckets[0].PairedBillingIDs, "bill-pay-1") {
				t.Fatalf("incompatible pair was counted: %+v", res.Buckets[0])
			}
		})
	}
}

func TestVerifiedRefundLinkRequiresSameOriginal(t *testing.T) {
	for _, original := range []string{"tr-deposit-1", "tr-other", ""} {
		req := load(t, "match.json")
		refund := req.Effects[0]
		refund.SourceID, refund.Kind, refund.AmountMinor = "tr-refund", "refund", "-1000"
		refund.EffectiveOn = "2026-01-06"
		refund.ReversesSourceSystem, refund.ReversesDataset, refund.ReversesSourceID = refund.SourceSystem, refund.Dataset, "tr-deposit-1"
		req.Effects = append(req.Effects, refund)
		bill := req.Billing[0]
		bill.SourceID, bill.Kind, bill.AmountMinor, bill.EffectiveOn = "bill-refund", "refund", refund.AmountMinor, refund.EffectiveOn
		bill.ReversesSourceSystem, bill.ReversesDataset, bill.ReversesSourceID = refund.SourceSystem, refund.Dataset, original
		req.Billing = append(req.Billing, bill)
		req.Links = append(req.Links, Link{TrustSourceID: refund.SourceID, BillingSourceID: bill.SourceID, Proof: ProofVerified})
		req.Statements[0].BalanceMinor, req.Controls[0].AmountMinor = "124000", "124000"
		res := run(t, req)
		if original == refund.ReversesSourceID {
			if res.Status != StatusReconciled || !contains(res.Buckets[0].PairedBillingIDs, bill.SourceID) {
				t.Fatalf("matching original did not reconcile: %+v", res)
			}
			continue
		}
		expectBlocked(t, res, CodeConflictingLink)
		if contains(res.Buckets[0].CountedTrustIDs, refund.SourceID) || contains(res.Buckets[0].PairedBillingIDs, bill.SourceID) {
			t.Fatalf("unverified original %q counted: %+v", original, res.Buckets[0])
		}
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
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-deposit-1",
	}}
	req.Statements[0].BalanceMinor = "0"
	req.Controls[0].AmountMinor = "0"
	res := run(t, req)
	if res.Status != StatusReconciled || res.Buckets[0].CountedMinor != "0" {
		t.Fatalf("status %s bucket %#v blockers %#v", res.Status, res.Buckets[0], res.Blockers)
	}
	req.Effects[1].EffectiveOn = req.Effects[0].EffectiveOn
	res = run(t, req)
	if res.Status != StatusReconciled || res.Buckets[0].CountedMinor != "0" {
		t.Fatalf("same-day reversal %s %#v %#v", res.Status, res.Buckets[0], res.Blockers)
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
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-deposit-1",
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
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-deposit-1",
	}, {
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-reversal-2",
		Kind: "reversal", AmountMinor: "150000", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-19",
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-reversal-1",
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
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-deposit-1",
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
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-deposit-1",
	}}
	res := run(t, req)
	expectBlocked(t, res, CodeAmountConflict)
	if contains(res.Buckets[0].CountedTrustIDs, "tr-refund-1") {
		t.Fatal("oversized refund was counted")
	}
}

func TestStagedOriginalPropagatesAndCyclesFail(t *testing.T) {
	req := load(t, "match.json")
	req.Billing = nil
	req.Links = nil
	deposit := req.Effects[0]
	deposit.AmountMinor = "100"
	refund := TrustEffect{
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-refund-1",
		Kind: "refund", AmountMinor: "-200", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-06",
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-deposit-1",
	}
	reversal := TrustEffect{
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-reversal-1",
		Kind: "reversal", AmountMinor: "200", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-07",
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-refund-1",
	}
	later := reversal
	later.SourceID = "tr-reversal-2"
	later.AmountMinor = "-200"
	later.EffectiveOn = "2026-01-08"
	later.ReversesSourceID = "tr-reversal-1"
	req.Effects = []TrustEffect{deposit, refund, reversal, later}
	req.Statements[0].BalanceMinor = "100"
	req.Statements[0].OpeningMinor = "0"
	req.Controls[0].AmountMinor = "100"
	res := run(t, req)
	expectBlocked(t, res, CodeAmountConflict)
	expectBlocked(t, res, CodeUnverifiedOriginal)
	if res.Buckets[0].CountedMinor != "100" {
		t.Fatalf("dependent of a staged refund was counted %#v", res.Buckets[0])
	}
	if contains(res.Buckets[0].CountedTrustIDs, "tr-refund-1") || contains(res.Buckets[0].CountedTrustIDs, "tr-reversal-1") || contains(res.Buckets[0].CountedTrustIDs, "tr-reversal-2") {
		t.Fatalf("staged chain counted %#v", res.Buckets[0])
	}

	cycle := load(t, "match.json")
	cycle.Billing = nil
	cycle.Links = nil
	refund = TrustEffect{
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-refund-1",
		Kind: "refund", AmountMinor: "-100", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-05",
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-reversal-1",
	}
	reversal = TrustEffect{
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-reversal-1",
		Kind: "reversal", AmountMinor: "100", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-05",
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-refund-1",
	}
	cycle.Effects = []TrustEffect{refund, reversal}
	cycle.Statements[0].BalanceMinor = "0"
	cycle.Statements[0].OpeningMinor = "0"
	cycle.Controls[0].AmountMinor = "0"
	res = run(t, cycle)
	expectBlocked(t, res, CodeUnverifiedOriginal)
	if res.Status == StatusReconciled || contains(res.Buckets[0].CountedTrustIDs, "tr-refund-1") || contains(res.Buckets[0].CountedTrustIDs, "tr-reversal-1") {
		t.Fatalf("reference cycle reconciled %#v", res.Buckets[0])
	}
	assertOrderIndependent(t, req)
	assertOrderIndependent(t, cycle)

	valid := load(t, "match.json")
	valid.Billing = nil
	valid.Links = nil
	valid.Effects = []TrustEffect{deposit, {
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-refund-ok",
		Kind: "refund", AmountMinor: "-40", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-06",
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-deposit-1",
	}, {
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-reversal-ok",
		Kind: "reversal", AmountMinor: "40", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-07",
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-refund-ok",
	}}
	valid.Statements[0].BalanceMinor = "100"
	valid.Statements[0].OpeningMinor = "0"
	valid.Controls[0].AmountMinor = "100"
	got := run(t, valid)
	if got.Status != StatusReconciled || got.Buckets[0].CountedMinor != "100" {
		t.Fatalf("valid chain %s %#v %#v", got.Status, got.Buckets[0], got.Blockers)
	}
	if !contains(got.Buckets[0].CountedTrustIDs, "tr-refund-ok") || !contains(got.Buckets[0].CountedTrustIDs, "tr-reversal-ok") {
		t.Fatalf("valid dependents dropped %#v", got.Buckets[0])
	}
	assertOrderIndependent(t, valid)

	linked := load(t, "match.json")
	linked.Effects = []TrustEffect{deposit, {
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-refund-link",
		Kind: "refund", AmountMinor: "-40", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-06",
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-deposit-1",
	}}
	linked.Billing[0].AmountMinor = "100"
	linked.Billing[0].EffectiveOn = deposit.EffectiveOn
	linked.Links[0].Proof = ProofConflict
	linked.Statements[0].BalanceMinor = "100"
	linked.Statements[0].OpeningMinor = "0"
	linked.Controls[0].AmountMinor = "100"
	got = run(t, linked)
	expectBlocked(t, got, CodeUnverifiedOriginal)
	if contains(got.Buckets[0].CountedTrustIDs, "tr-refund-link") || contains(got.Buckets[0].CountedTrustIDs, "tr-deposit-1") {
		t.Fatalf("linked original stayed usable %#v", got.Buckets[0])
	}
	assertOrderIndependent(t, linked)
}

func TestBrokenPairDoesNotSpoilSiblingRefund(t *testing.T) {
	req := load(t, "match.json")
	deposit := req.Effects[0]
	deposit.AmountMinor = "100"
	req.Effects = []TrustEffect{deposit, {
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-refund-bad",
		Kind: "refund", AmountMinor: "-60", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-06",
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-deposit-1",
	}, {
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-refund-ok",
		Kind: "refund", AmountMinor: "-60", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-06",
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-deposit-1",
	}}
	req.Billing = []BillingEffect{{
		SourceSystem: "synthetic-source", Dataset: "billing-fixture", SourceID: "bill-bad",
		Kind: "refund", AmountMinor: "-60", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-06", Replay: true,
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-deposit-1",
	}}
	req.Links = []Link{{TrustSourceID: "tr-refund-bad", BillingSourceID: "bill-bad", Proof: ProofVerified}}
	req.Statements[0].BalanceMinor = "40"
	req.Statements[0].OpeningMinor = "0"
	req.Controls[0].AmountMinor = "40"
	res := run(t, req)
	if res.Buckets[0].CountedMinor != "40" || !contains(res.Buckets[0].CountedTrustIDs, "tr-refund-ok") || contains(res.Buckets[0].CountedTrustIDs, "tr-refund-bad") {
		t.Fatalf("sibling refund %#v blockers %#v", res.Buckets[0], res.Blockers)
	}
}

func TestPropagatedRefundReleasesItsBillingPair(t *testing.T) {
	req := load(t, "match.json")
	deposit := req.Effects[0]
	deposit.AmountMinor = "100"
	req.Effects = []TrustEffect{deposit, {
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "a-refund",
		Kind: "refund", AmountMinor: "-200", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-06",
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-deposit-1",
	}, {
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-reversal-1",
		Kind: "reversal", AmountMinor: "200", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-07",
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "a-refund",
	}}
	req.Billing = []BillingEffect{{
		SourceSystem: "synthetic-source", Dataset: "billing-fixture", SourceID: "bill-refund",
		Kind: "refund", AmountMinor: "-200", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-06",
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-deposit-1",
	}, {
		SourceSystem: "synthetic-source", Dataset: "billing-fixture", SourceID: "bill-reversal",
		Kind: "reversal", AmountMinor: "200", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-07",
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "a-refund",
	}}
	req.Links = []Link{
		{TrustSourceID: "a-refund", BillingSourceID: "bill-refund", Proof: ProofVerified},
		{TrustSourceID: "tr-reversal-1", BillingSourceID: "bill-reversal", Proof: ProofVerified},
	}
	req.Statements[0].BalanceMinor = "100"
	req.Statements[0].OpeningMinor = "0"
	req.Controls[0].AmountMinor = "100"
	res := run(t, req)
	if res.Buckets[0].CountedMinor != "100" || contains(res.Buckets[0].CountedTrustIDs, "a-refund") || contains(res.Buckets[0].CountedTrustIDs, "tr-reversal-1") {
		t.Fatalf("propagated chain %#v", res.Buckets[0])
	}
	if contains(res.Buckets[0].PairedBillingIDs, "bill-refund") || contains(res.Buckets[0].PairedBillingIDs, "bill-reversal") {
		t.Fatalf("broken billing pair still paired %#v", res.Buckets[0])
	}
}

func TestDepositReplayStagesRefundBillingPair(t *testing.T) {
	req := load(t, "match.json")
	deposit := req.Effects[0]
	deposit.AmountMinor = "100"
	req.Effects = []TrustEffect{deposit, {
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-refund-1",
		Kind: "refund", AmountMinor: "-40", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-06",
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-deposit-1",
	}}
	req.Billing = []BillingEffect{{
		SourceSystem: "synthetic-source", Dataset: "billing-fixture", SourceID: "bill-deposit",
		Kind: "payment", AmountMinor: "100", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: deposit.EffectiveOn, Replay: true,
	}, {
		SourceSystem: "synthetic-source", Dataset: "billing-fixture", SourceID: "bill-refund",
		Kind: "refund", AmountMinor: "-40", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-06",
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-deposit-1",
	}}
	req.Links = []Link{
		{TrustSourceID: "tr-deposit-1", BillingSourceID: "bill-deposit", Proof: ProofVerified},
		{TrustSourceID: "tr-refund-1", BillingSourceID: "bill-refund", Proof: ProofVerified},
	}
	req.Statements[0].BalanceMinor = "0"
	req.Statements[0].OpeningMinor = "0"
	req.Controls[0].AmountMinor = "0"
	res := run(t, req)
	if contains(res.Buckets[0].CountedTrustIDs, "tr-refund-1") || contains(res.Buckets[0].CountedTrustIDs, "tr-deposit-1") {
		t.Fatalf("staged deposit chain counted %#v", res.Buckets[0])
	}
	if contains(res.Buckets[0].PairedBillingIDs, "bill-refund") || contains(res.Buckets[0].PairedBillingIDs, "bill-deposit") {
		t.Fatalf("staged billing pair still paired %#v", res.Buckets[0])
	}
	assertOrderIndependent(t, req)
}

func TestLinkCheckStagesOriginalBeforeSum(t *testing.T) {
	req := load(t, "match.json")
	deposit := req.Effects[0]
	deposit.AmountMinor = "100"
	req.Billing[0].AmountMinor = "100"
	req.Billing[0].EffectiveOn = deposit.EffectiveOn
	req.Billing[0].Replay = true
	req.Links[0].Proof = ProofVerified
	req.Effects = []TrustEffect{deposit, {
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-refund-link",
		Kind: "refund", AmountMinor: "-40", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-06",
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-deposit-1",
	}, {
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-reversal-link",
		Kind: "reversal", AmountMinor: "40", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-07",
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-refund-link",
	}, {
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-reversal-later",
		Kind: "reversal", AmountMinor: "-40", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-08",
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-reversal-link",
	}}
	req.Statements[0].BalanceMinor = "0"
	req.Statements[0].OpeningMinor = "0"
	req.Controls[0].AmountMinor = "0"
	res := run(t, req)
	expectBlocked(t, res, CodeUnverifiedLinkage)
	expectBlocked(t, res, CodeUnverifiedOriginal)
	if res.Buckets[0].CountedMinor != "0" {
		t.Fatalf("counted %#v", res.Buckets[0])
	}
	for _, id := range []string{"tr-deposit-1", "tr-refund-link", "tr-reversal-link", "tr-reversal-later"} {
		if contains(res.Buckets[0].CountedTrustIDs, id) {
			t.Fatalf("%s counted after the link check staged the original %#v", id, res.Buckets[0])
		}
	}
	assertOrderIndependent(t, req)
}

func TestGraphWalkHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	first := &row{sourceID: "tr-refund-1"}
	second := &row{sourceID: "tr-reversal-1"}
	link := map[*row]*row{first: second, second: first}
	if err := rejectCycles(ctx, link, &report{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("rejectCycles err %v", err)
	}
	first.stage = true
	straight := map[*row]*row{second: first}
	if err := propagateStagedOriginals(ctx, straight, &report{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("propagate err %v", err)
	}
}

func assertOrderIndependent(t *testing.T, req Request) {
	t.Helper()
	if !reflect.DeepEqual(run(t, req), run(t, reverseEffects(req))) {
		t.Fatal("input order changed the reconciliation")
	}
}

func reverseEffects(req Request) Request {
	effects := append([]TrustEffect(nil), req.Effects...)
	for i, j := 0, len(effects)-1; i < j; i, j = i+1, j-1 {
		effects[i], effects[j] = effects[j], effects[i]
	}
	req.Effects = effects
	return req
}

func TestCountedTrustTotalUsesFullSourceIdentity(t *testing.T) {
	bucket := &target{}
	first := row{system: "source", dataset: "alpha", sourceID: "first", trust: true, placed: true, bucket: bucket, amountOK: true, amount: math.MaxInt64}
	debit := first
	debit.sourceID, debit.amount = "shared", -1
	credit := debit
	credit.dataset, credit.amount = "beta", 1
	for _, effects := range [][]*row{{&first, &debit, &credit}, {&first, &credit, &debit}} {
		var rep report
		total, ok, _ := sumCounted(effects, bucket, &rep)
		if !ok || total != math.MaxInt64 {
			t.Fatalf("got total %v, ok %t, report %+v", total, ok, rep)
		}
	}
}

func TestSameIDDifferentDatasets(t *testing.T) {
	req := load(t, "match.json")
	req.Billing = nil
	req.Links = nil
	shared := TrustEffect{
		SourceSystem: "synthetic-source", SourceID: "tr-shared", Kind: "deposit", Currency: "USD",
		AccountID: "acct-trust-1", ClientID: "client-1", MatterID: "matter-1",
	}
	alpha := shared
	alpha.Dataset = "alpha"
	alpha.AmountMinor = "100000"
	alpha.EffectiveOn = "2026-01-05"
	beta := shared
	beta.Dataset = "beta"
	beta.AmountMinor = "50000"
	beta.EffectiveOn = "2026-01-06"
	reversal := shared
	reversal.Dataset = "beta"
	reversal.SourceID = "tr-reversal-beta"
	reversal.Kind = "reversal"
	reversal.AmountMinor = "-50000"
	reversal.EffectiveOn = "2026-01-12"
	reversal.ReversesSourceSystem = "synthetic-source"
	reversal.ReversesDataset = "beta"
	reversal.ReversesSourceID = "tr-shared"
	req.Effects = []TrustEffect{alpha, beta, reversal}
	req.Statements[0].BalanceMinor = "100000"
	req.Controls[0].AmountMinor = "100000"
	res := run(t, req)
	if res.Status != StatusReconciled || res.Buckets[0].CountedMinor != "100000" {
		t.Fatalf("status %s bucket %#v blockers %#v", res.Status, res.Buckets[0], res.Blockers)
	}
	if !contains(res.Buckets[0].CountedTrustIDs, "tr-reversal-beta") {
		t.Fatalf("named dataset was not the original %#v", res.Buckets[0])
	}

	bare := reversal
	bare.SourceID = "tr-reversal-bare"
	bare.ReversesSourceSystem = ""
	bare.ReversesDataset = ""
	req.Effects = []TrustEffect{alpha, beta, bare}
	req.Statements[0].BalanceMinor = "150000"
	req.Controls[0].AmountMinor = "150000"
	res = run(t, req)
	expectBlocked(t, res, CodeUnverifiedOriginal)
	if contains(res.Buckets[0].CountedTrustIDs, "tr-reversal-bare") || res.Buckets[0].CountedMinor != "150000" {
		t.Fatalf("bare id matched a dataset %#v", res.Buckets[0])
	}

	wrongSet := reversal
	wrongSet.SourceID = "tr-reversal-alpha-amount"
	wrongSet.AmountMinor = "-50000"
	wrongSet.ReversesDataset = "alpha"
	req.Effects = []TrustEffect{alpha, beta, wrongSet}
	res = run(t, req)
	expectBlocked(t, res, CodeAmountConflict)
	if contains(res.Buckets[0].CountedTrustIDs, "tr-reversal-alpha-amount") || res.Buckets[0].CountedMinor != "150000" {
		t.Fatalf("other dataset was used %#v", res.Buckets[0])
	}
}

func TestStagedOriginalAndContradictoryDate(t *testing.T) {
	req := load(t, "match.json")
	req.Billing = nil
	req.Links = nil
	req.Effects[0].Replay = true
	req.Effects = append(req.Effects, TrustEffect{
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-reversal-1",
		Kind: "reversal", AmountMinor: "-150000", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-18",
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-deposit-1",
	})
	res := run(t, req)
	expectBlocked(t, res, CodeUnverifiedOriginal)
	if contains(res.Buckets[0].CountedTrustIDs, "tr-reversal-1") {
		t.Fatal("reversal of a staged original was counted")
	}

	dated := load(t, "match.json")
	dated.Billing = nil
	dated.Links = nil
	dated.Effects = []TrustEffect{dated.Effects[0], {
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", SourceID: "tr-reversal-1",
		Kind: "reversal", AmountMinor: "-150000", Currency: "USD", AccountID: "acct-trust-1",
		ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-04",
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-deposit-1",
	}}
	res = run(t, dated)
	expectBlocked(t, res, CodeDateMismatch)
	if contains(res.Buckets[0].CountedTrustIDs, "tr-reversal-1") {
		t.Fatal("reversal before its original was counted")
	}
}

func TestDoubleReversalAndMixedRefund(t *testing.T) {
	base := func() Request {
		req := load(t, "match.json")
		req.Billing = nil
		req.Links = nil
		req.Effects = []TrustEffect{req.Effects[0]}
		return req
	}
	ref := TrustEffect{
		SourceSystem: "synthetic-source", Dataset: "trust-fixture", Kind: "reversal", AmountMinor: "-150000",
		Currency: "USD", AccountID: "acct-trust-1", ClientID: "client-1", MatterID: "matter-1", EffectiveOn: "2026-01-18",
		ReversesSourceSystem: "synthetic-source", ReversesDataset: "trust-fixture", ReversesSourceID: "tr-deposit-1",
	}
	first := ref
	first.SourceID = "tr-reversal-z"
	second := ref
	second.SourceID = "tr-reversal-a"
	req := base()
	req.Effects = append(req.Effects, first, second)
	req.Statements[0].BalanceMinor = "0"
	req.Controls[0].AmountMinor = "0"
	res := run(t, req)
	expectBlocked(t, res, CodeAmountConflict)
	if contains(res.Buckets[0].CountedTrustIDs, "tr-reversal-z") || contains(res.Buckets[0].CountedTrustIDs, "tr-reversal-a") {
		t.Fatalf("one reversal was preferred %#v", res.Buckets[0])
	}
	if res.Buckets[0].Reconciled || res.Buckets[0].CountedMinor == "0" {
		t.Fatalf("double reversal netted %#v", res.Buckets[0])
	}

	mixed := base()
	refund := ref
	refund.SourceID = "tr-refund-a"
	refund.Kind = "refund"
	refund.AmountMinor = "-10000"
	only := ref
	only.SourceID = "tr-reversal-z"
	mixed.Effects = append(mixed.Effects, only, refund)
	res = run(t, mixed)
	expectBlocked(t, res, CodeAmountConflict)
	if contains(res.Buckets[0].CountedTrustIDs, "tr-reversal-z") || contains(res.Buckets[0].CountedTrustIDs, "tr-refund-a") {
		t.Fatalf("mixed group kept a winner %#v", res.Buckets[0])
	}

	excess := base()
	small := refund
	small.SourceID = "tr-refund-a"
	small.AmountMinor = "-40000"
	large := refund
	large.SourceID = "tr-refund-b"
	large.AmountMinor = "-120000"
	excess.Effects = append(excess.Effects, small, large)
	res = run(t, excess)
	expectBlocked(t, res, CodeAmountConflict)
	if contains(res.Buckets[0].CountedTrustIDs, "tr-refund-a") || contains(res.Buckets[0].CountedTrustIDs, "tr-refund-b") {
		t.Fatalf("earlier refund was kept %#v", res.Buckets[0])
	}

	fit := base()
	other := small
	other.SourceID = "tr-refund-b"
	other.AmountMinor = "-10000"
	fit.Effects = append(fit.Effects, small, other)
	fit.Statements[0].BalanceMinor = "100000"
	fit.Controls[0].AmountMinor = "100000"
	res = run(t, fit)
	if res.Status != StatusReconciled || res.Buckets[0].CountedMinor != "100000" {
		t.Fatalf("fitting refunds %s %#v %#v", res.Status, res.Buckets[0], res.Blockers)
	}
}

func TestBoundsAndCancellationDuringWork(t *testing.T) {
	statements := load(t, "match.json")
	statements.Effects = nil
	statements.Billing = nil
	statements.Links = nil
	statements.Controls = nil
	statements.Limit = 0
	res := run(t, statements)
	expectBlocked(t, res, CodeBoundExceeded)
	if len(res.Dates) != 0 || len(res.Buckets) != 0 {
		t.Fatalf("statement limit built a result %#v", res)
	}

	links := load(t, "match.json")
	links.Effects = nil
	links.Billing = nil
	links.Statements = nil
	links.Controls = nil
	links.Limit = 0
	res = run(t, links)
	expectBlocked(t, res, CodeBoundExceeded)
	if len(res.Dates) != 0 || len(res.Buckets) != 0 {
		t.Fatalf("link limit built a result %#v", res)
	}

	controls := load(t, "match.json")
	controls.Effects = nil
	controls.Billing = nil
	controls.Statements = nil
	controls.Links = nil
	controls.Limit = 0
	res = run(t, controls)
	expectBlocked(t, res, CodeBoundExceeded)
	if len(res.Dates) != 0 || len(res.Buckets) != 0 {
		t.Fatalf("control limit built a result %#v", res)
	}

	ctx := &cancelAfter{Context: context.Background(), remain: 1}
	cancelled, err := Reconcile(ctx, load(t, "match.json"))
	if !errors.Is(err, context.Canceled) || cancelled.Status != StatusCancelled {
		t.Fatalf("status %s err %v", cancelled.Status, err)
	}
	for _, bucket := range cancelled.Buckets {
		if bucket.Reconciled {
			t.Fatal("cancelled run reconciled a bucket")
		}
	}
}

type cancelAfter struct {
	context.Context
	remain int
}

func (c *cancelAfter) Err() error {
	if c.remain == 0 {
		return context.Canceled
	}
	c.remain--
	return nil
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
	req.Limit = len(req.Effects) + len(req.Billing)
	res = run(t, req)
	expectBlocked(t, res, CodeBoundExceeded)
	if len(res.Buckets) != 0 || len(res.Dates) != 0 {
		t.Fatalf("over-limit run built a result %#v", res)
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
	alias := strings.Replace(body, `"amount_minor": "150000"`, `"amount_minor": "150000", "AMOUNT_MINOR": "1"`, 1)
	if _, err := DecodeRequest(strings.NewReader(alias)); err == nil {
		t.Fatal("accepted a differently cased alias for an amount field")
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
