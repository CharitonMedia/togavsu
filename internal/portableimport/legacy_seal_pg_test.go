package portableimport_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/portabledocumentapproval"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentcommit"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
)

// Each test below places on disk the pending or published approval seal an
// earlier release wrote, from testdata/legacy-document-approvals.json, and
// drives it through the real approval, commit, cancellation, and cleanup
// paths with a real PostgreSQL audit log.

func lifecycleFixtures(t *testing.T, only ...string) []portableimport.LegacyApprovalFields {
	t.Helper()
	legacy, _ := portableimport.LegacyDocumentApprovals(t)
	var out []portableimport.LegacyApprovalFields
	for _, entry := range legacy {
		if !entry.Lifecycle {
			continue
		}
		if len(only) > 0 {
			keep := false
			for _, name := range only {
				keep = keep || entry.Name == name
			}
			if !keep {
				continue
			}
		}
		out = append(out, entry)
	}
	if len(out) == 0 || (len(only) > 0 && len(out) != len(only)) {
		t.Fatalf("legacy lifecycle fixtures %v not found", only)
	}
	return out
}

const (
	legacyID256    = "source file id of 256 bytes"
	legacyMedia256 = "media type of 256 bytes"
)

func (w *replacementWorld) ask() portabledocumentapproval.Request {
	return portabledocumentapproval.Request{
		FirmID: w.install, JobID: "job-1", ProfileID: replProfile, EvidenceReference: replEvidence, EvidenceRevision: replRevision,
		MatterID: string(w.matter), FolderID: string(w.folder), DisplayName: replName,
	}
}

// interruptedLegacy stops an approval after its intent audit and pending seal
// are durable and before publication, then rewrites that pending seal with
// entry's fields, as an earlier release would have written it.
func (w *replacementWorld) interruptedLegacy(t *testing.T, entry portableimport.LegacyApprovalFields) portabledocumentapproval.Request {
	t.Helper()
	ctx := context.Background()
	ask := w.ask()
	revision, err := w.approval.Revision(ctx, w.admin, ask)
	if err != nil {
		t.Fatal(err)
	}
	ask.Revision = revision
	portableimport.SetDocumentApprovalBarrier(func() error { return errors.New("stopped before publication") })
	_, err = w.approval.Approve(ctx, w.admin, ask)
	portableimport.SetDocumentApprovalBarrier(nil)
	if err == nil {
		t.Fatal("the approval was not interrupted")
	}
	if err := w.repo.RewriteDocumentSeal(w.scope(), true, false, entry.Apply); err != nil {
		t.Fatalf("legacy pending seal: %v", err)
	}
	if n := w.approvalAudits(t, "approval_intent"); n != 1 {
		t.Fatalf("intent audits %d", n)
	}
	return ask
}

func (w *replacementWorld) scope() portableimport.Scope {
	return portableimport.Scope{Owner: w.install, Job: "job-1"}
}

func (w *replacementWorld) approvalAudits(t *testing.T, field string) int {
	t.Helper()
	return replacementCount(t, w.pool, `SELECT count(*) FROM audit_log WHERE field = $1`, field)
}

func (w *replacementWorld) assertNothingStored(t *testing.T) {
	t.Helper()
	if replacementCount(t, w.pool, `SELECT count(*) FROM files`) != 0 || replacementCount(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 0 || replacementCount(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`) != 0 {
		t.Fatal("a legacy seal wrote a file, provenance row, or file audit")
	}
	if replacementObjects(t, w.root) != 0 {
		t.Fatal("a legacy seal left stored bytes")
	}
}

// Cancelling an upload whose pending approval an earlier release wrote
// records that intent's abandonment and removes the seal; a second cancel is
// a no-op.
func TestLegacyPendingSealIsAbandonedOnCancel(t *testing.T) {
	ctx := context.Background()
	for _, entry := range lifecycleFixtures(t) {
		t.Run(entry.Name, func(t *testing.T) {
			w := newReplacementWorld(t)
			w.interruptedLegacy(t, entry)
			if err := w.repo.Cancel(ctx, w.scope()); err != nil {
				t.Fatalf("cancel: %v", err)
			}
			if w.approvalAudits(t, "approval_abandoned") != 1 || w.approvalAudits(t, "approval_published") != 0 {
				t.Fatalf("abandoned %d published %d", w.approvalAudits(t, "approval_abandoned"), w.approvalAudits(t, "approval_published"))
			}
			if err := w.repo.Cancel(ctx, w.scope()); err != nil || w.approvalAudits(t, "approval_abandoned") != 1 {
				t.Fatalf("repeat cancel %v abandoned %d", err, w.approvalAudits(t, "approval_abandoned"))
			}
			w.assertNothingStored(t)
		})
	}
}

// Expiry cleanup releases a legacy pending approval, records its abandonment,
// and goes on to remove the other expired uploads in the same repository.
func TestLegacyPendingSealCleanupContinues(t *testing.T) {
	ctx := context.Background()
	for _, entry := range lifecycleFixtures(t, legacyID256, legacyMedia256) {
		t.Run(entry.Name, func(t *testing.T) {
			w := newReplacementWorld(t)
			w.interruptedLegacy(t, entry)
			raw := replacementArchive(t)
			for _, job := range []string{"job-2", "job-3"} {
				if _, err := w.repo.Stage(ctx, portableimport.Scope{Owner: w.install, Job: job}, bytes.NewReader(raw), int64(len(raw))); err != nil {
					t.Fatal(err)
				}
			}
			result, err := w.repo.Cleanup(ctx, time.Now().Add(time.Hour))
			if err != nil {
				t.Fatalf("cleanup stopped: %v", err)
			}
			if result.RemovedJobs != 3 {
				t.Fatalf("cleanup removed %d of 3 expired uploads", result.RemovedJobs)
			}
			if w.approvalAudits(t, "approval_abandoned") != 1 || w.approvalAudits(t, "approval_published") != 0 {
				t.Fatalf("abandoned %d published %d", w.approvalAudits(t, "approval_abandoned"), w.approvalAudits(t, "approval_published"))
			}
			w.assertNothingStored(t)
		})
	}
}

// A fresh approval of the same upload abandons the legacy pending intent,
// publishes a seal under the current rules, and that seal commits.
func TestFreshApprovalReplacesALegacyPendingSeal(t *testing.T) {
	ctx := context.Background()
	for _, entry := range lifecycleFixtures(t, legacyID256, legacyMedia256) {
		t.Run(entry.Name, func(t *testing.T) {
			w := newReplacementWorld(t)
			ask := w.interruptedLegacy(t, entry)
			granted, err := w.approval.Approve(ctx, w.admin, ask)
			if err != nil || granted.Revision != ask.Revision || granted.SourceFileID != replFile || granted.SourceVersionID != replVersion || granted.MediaType != "application/pdf" {
				t.Fatalf("fresh approval %+v %v", granted, err)
			}
			if w.approvalAudits(t, "approval_abandoned") != 1 || w.approvalAudits(t, "approval_intent") != 2 || w.approvalAudits(t, "approval_published") != 1 {
				t.Fatalf("abandoned %d intent %d published %d", w.approvalAudits(t, "approval_abandoned"), w.approvalAudits(t, "approval_intent"), w.approvalAudits(t, "approval_published"))
			}
			got, err := w.commit.Commit(ctx, w.admin, portabledocumentcommit.Request{FirmID: w.install, JobID: "job-1", Revision: ask.Revision})
			if err != nil || got.Repeated || got.SourceFileID != replFile || got.SourceVersionID != replVersion {
				t.Fatalf("commit of the fresh approval: %+v %v", got, err)
			}
		})
	}
}

// A published seal an earlier release wrote, whose publication audit was not
// yet recorded, keeps the upload from being cleaned up until revalidation
// recovers that audit. Revalidation and the commit both refuse it as stale,
// before and after the recovery, and write nothing. Once the audit is
// recovered, cleanup removes the upload.
func TestLegacyPublishedSealRecoversItsAuditAndIsNeverCommitted(t *testing.T) {
	ctx := context.Background()
	for _, entry := range lifecycleFixtures(t) {
		t.Run(entry.Name, func(t *testing.T) {
			w := newReplacementWorld(t)
			req := w.approve(t)
			outcome := replacementLabel(t)
			if err := w.repo.RewriteDocumentSeal(w.scope(), false, true, func(a *portableimport.DocumentApproval) {
				entry.Apply(a)
				a.OutcomeAuditID = outcome
			}); err != nil {
				t.Fatalf("legacy published seal: %v", err)
			}
			if _, err := w.commit.Commit(ctx, w.admin, req); !errors.Is(err, portabledocumentapproval.ErrStale) {
				t.Fatalf("commit of a legacy seal: %v", err)
			}
			w.assertNothingStored(t)
			kept, err := w.repo.Cleanup(ctx, time.Now().Add(time.Hour))
			if err != nil || kept.RemovedJobs != 0 {
				t.Fatalf("cleanup before the audit is recovered: %+v %v", kept, err)
			}
			ask := w.ask()
			ask.Revision = req.Revision
			if _, err := w.approval.Revalidate(ctx, w.admin, ask); !errors.Is(err, portabledocumentapproval.ErrStale) {
				t.Fatalf("revalidation of a legacy seal: %v", err)
			}
			if replacementCount(t, w.pool, `SELECT count(*) FROM audit_log WHERE id = $1 AND field = 'approval_published'`, outcome) != 1 {
				t.Fatal("the legacy seal's publication audit was not recovered")
			}
			if _, err := w.commit.Commit(ctx, w.admin, req); !errors.Is(err, portabledocumentapproval.ErrStale) {
				t.Fatalf("commit after recovery: %v", err)
			}
			w.assertNothingStored(t)
			removed, err := w.repo.Cleanup(ctx, time.Now().Add(time.Hour))
			if err != nil || removed.RemovedJobs != 1 {
				t.Fatalf("cleanup after the audit is recovered: %+v %v", removed, err)
			}
		})
	}
}
