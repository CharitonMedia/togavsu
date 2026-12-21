package practice

import (
	"context"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestCloseImportedMatterRequiresSourceTimeline(t *testing.T) {
	svc, _ := newSvc(t)
	ctx := context.Background()
	admin := person(tid(1), domain.RoleAdmin)
	staff := person(tid(3), domain.RoleStaff)
	area := makeArea(t, svc, admin, "Probate")
	opened, err := svc.CreateMatter(ctx, admin, MatterInput{Name: "Historical Estate", PracticeAreaID: area, OpenedOn: "2025-01-02"})
	if err != nil {
		t.Fatal(err)
	}
	// A close before the matter's opening is refused, and the matter stays open.
	if _, _, err := svc.CloseImportedMatter(ctx, admin, opened.ID, "2024-01-01"); !isCode(err, domain.CodeValidation) {
		t.Fatal(err)
	}
	still, err := svc.db.Matter(ctx, opened.ID)
	if err != nil || still.Status != StatusOpen {
		t.Fatalf("status %q err %v: a refused close changed the matter", still.Status, err)
	}
	// The source's own close date on or after the opening closes the matter.
	closed, _, err := svc.CloseImportedMatter(ctx, admin, opened.ID, "2025-01-02")
	if err != nil {
		t.Fatal(err)
	}
	if closed.Status != StatusClosed || closed.ClosedOn != "2025-01-02" {
		t.Fatalf("closed matter: status %q closed_on %q", closed.Status, closed.ClosedOn)
	}
	// Only an administrator imports a historical close.
	plain, err := svc.CreateMatter(ctx, admin, MatterInput{Name: "Plain Estate", PracticeAreaID: area})
	if err != nil {
		t.Fatal(err)
	}
	if plain.OpenedOn == "" {
		t.Fatal("the service default opened date is missing")
	}
	if _, _, err := svc.CloseImportedMatter(ctx, staff, plain.ID, "2020-01-01"); !isCode(err, domain.CodeForbidden) {
		t.Fatal(err)
	}
	// The create default is the import date, and a source close before it is
	// refused: the service never records a close before an opening, even one
	// it defaulted itself.
	if _, _, err := svc.CloseImportedMatter(ctx, admin, plain.ID, "2020-01-01"); !isCode(err, domain.CodeValidation) {
		t.Fatal(err)
	}
	unknown, err := svc.CreateImportedMatter(ctx, admin, MatterInput{Name: "Undated Estate", PracticeAreaID: area})
	if err != nil {
		t.Fatal(err)
	}
	if unknown.OpenedOn != "" {
		t.Fatalf("an unknown source opening date was filled in: %q", unknown.OpenedOn)
	}
	closedUnknown, _, err := svc.CloseImportedMatter(ctx, admin, unknown.ID, "")
	if err != nil || closedUnknown.Status != StatusClosed || closedUnknown.ClosedOn != "" {
		t.Fatalf("undated close: status %q date %q error %v", closedUnknown.Status, closedUnknown.ClosedOn, err)
	}

	historical, err := svc.CreateImportedMatter(ctx, admin, MatterInput{Name: "Historical matter without opening date", PracticeAreaID: area})
	if err != nil {
		t.Fatal(err)
	}
	const closedOn = "2025-01-12"
	if _, _, err := svc.CloseImportedMatter(ctx, admin, historical.ID, closedOn); err != nil {
		t.Fatal(err)
	}
	name := "Renamed historical matter"
	edited, err := svc.PatchMatter(ctx, admin, historical.ID, MatterPatch{Name: &name})
	if err != nil || edited.Name != name || edited.ClosedOn != closedOn || edited.OpenedOn != "" {
		t.Fatalf("editing a closed imported matter changed its history: %+v, %v", edited, err)
	}
	later := "2025-02-01"
	if _, err := svc.PatchMatter(ctx, admin, historical.ID, MatterPatch{OpenedOn: &later}); !isCode(err, domain.CodeValidation) {
		t.Fatalf("opening date after close was not rejected: %v", err)
	}
	if _, err := svc.ReopenMatter(ctx, admin, historical.ID, "Reopened for additional work"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.CloseImportedMatter(ctx, admin, historical.ID, "2026-01-12"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PatchMatter(ctx, admin, historical.ID, MatterPatch{OpenedOn: &later}); !isCode(err, domain.CodeValidation) {
		t.Fatalf("opening date after an earlier historical close was accepted: %v", err)
	}
	edited, err = svc.db.Matter(ctx, historical.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a date recorded by an earlier version before this validation.
	edited.OpenedOn = later
	if err := svc.db.UpdateMatter(ctx, edited); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PatchMatter(ctx, admin, historical.ID, MatterPatch{Name: &name}); err != nil {
		t.Fatalf("an unrelated edit of a legacy matter was rejected: %v", err)
	}
	if _, err := svc.PatchMatter(ctx, admin, historical.ID, MatterPatch{OpenedOn: &later}); !isCode(err, domain.CodeValidation) {
		t.Fatalf("explicit resubmission of an invalid date was accepted: %v", err)
	}
}
