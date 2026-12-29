package core

import (
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasuassist"
)

func TestPasuStageRowRecoveryControls(t *testing.T) {
	pending := pasuStageRow{Run: &pasuassist.StageRun{State: "pending"}}
	if pending.StateLabel() != "not started" || !pending.CanStart() || pending.CanRetry() || pending.CanResume() {
		t.Fatalf("pending stage controls: %+v label=%s", pending, pending.StateLabel())
	}

	failed := pasuStageRow{Run: &pasuassist.StageRun{
		State: "failed", Attempt: 1,
		Checkpoint: &pasuassist.Checkpoint{Outcome: "failed"},
	}}
	if failed.StateLabel() != "didn't finish" || !failed.CanRetry() || failed.CanResume() || failed.CanStart() {
		t.Fatalf("failed stage controls: %+v label=%s", failed, failed.StateLabel())
	}

	interrupted := pasuStageRow{Run: &pasuassist.StageRun{
		State: "failed", Attempt: 1,
		Checkpoint: &pasuassist.Checkpoint{ID: domain.ID("cp"), Outcome: "started"},
	}}
	if !interrupted.CanResume() || interrupted.CanRetry() || interrupted.CanStart() {
		t.Fatalf("interrupted checkpoint offered the wrong control: %+v", interrupted)
	}

	review := pasuStageRow{Run: &pasuassist.StageRun{State: "review", Attempt: 1}}
	if review.StateLabel() != "waits for your check" || !review.CanReview() || review.CanResume() {
		t.Fatalf("review stage controls: %+v label=%s", review, review.StateLabel())
	}

	running := pasuStageRow{Run: &pasuassist.StageRun{
		State: "running", Attempt: 1,
		Checkpoint: &pasuassist.Checkpoint{ID: domain.ID("cp"), Outcome: "started"},
	}}
	if running.CanResume() || running.CanRetry() || running.CanStart() {
		t.Fatalf("live running stage offered resume: %+v", running)
	}

	blocked := pasuStageRow{Run: &pasuassist.StageRun{State: "pending"}, Blocked: true}
	if blocked.CanStart() {
		t.Fatal("blocked dependent stage offered start")
	}

	freshRunning := pasuStageRow{Run: &pasuassist.StageRun{
		State: "running", Attempt: 1, UpdatedAt: domain.FormatUTC(time.Now().UTC()),
		Checkpoint: &pasuassist.Checkpoint{ID: domain.ID("cp"), Outcome: "started"},
	}}
	if freshRunning.StateLabel() != "being worked on" || freshRunning.CanResume() || freshRunning.CanRetry() || freshRunning.CanStart() {
		t.Fatalf("fresh running stage offered recovery: %+v label=%s", freshRunning, freshRunning.StateLabel())
	}

	expiredRunning := pasuStageRow{Run: &pasuassist.StageRun{
		State: "running", Attempt: 1, UpdatedAt: domain.FormatUTC(time.Now().UTC().Add(-11 * time.Minute)),
		Checkpoint: &pasuassist.Checkpoint{ID: domain.ID("cp"), Outcome: "started"},
	}}
	if expiredRunning.StateLabel() == "being worked on" || !expiredRunning.CanResume() || expiredRunning.CanRetry() || expiredRunning.CanStart() {
		t.Fatalf("expired running lease stayed stuck: %+v label=%s", expiredRunning, expiredRunning.StateLabel())
	}
}
