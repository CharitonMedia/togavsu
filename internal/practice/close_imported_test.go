package practice

import (
	"context"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestCloseImportedMatterRequiresSourceTimeline: a historical close records
// the source's own timeline. The practice entry point refuses a close that
// runs before the matter's opening, so a closed historical matter can never
// be created with a close before its opening — including a matter whose
// opening is the service's own default date: the default never stands in for
// a missing source open date on a closed historical matter.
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
	if _, _, err := svc.CloseImportedMatter(ctx, admin, plain.ID, ""); !isCode(err, domain.CodeValidation) {
		t.Fatal(err)
	}
	stillPlain, err := svc.db.Matter(ctx, plain.ID)
	if err != nil || stillPlain.Status != StatusOpen {
		t.Fatalf("status %q err %v: a refused close changed the matter", stillPlain.Status, err)
	}
}
