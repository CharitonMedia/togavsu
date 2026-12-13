package practice

import (
	"context"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestGenericMatterWritesCannotChangeNoGoStatus(t *testing.T) {
	svc, mem := newSvc(t)
	ctx := context.Background()
	admin := person(tid(1), domain.RoleAdmin)
	staff := person(tid(2), domain.RoleStaff)
	attorney := person(tid(3), domain.RoleAttorney)
	for _, p := range []domain.Principal{admin, staff, attorney} {
		putUser(t, mem, p, "Synthetic")
	}
	area := makeArea(t, svc, admin, "Intake")
	matter := makeMatter(t, svc, staff, area, "Intake", "")
	for _, p := range []domain.Principal{staff, attorney, {UserID: staff.UserID, Roles: staff.Roles, Source: domain.SourceModule, ModuleID: "intake"}} {
		in := MatterInput{Name: "Bypass", PracticeAreaID: area, Status: StatusConflictNoGo}
		if _, err := svc.CreateMatter(ctx, p, in); err == nil {
			t.Fatal("generic create accepted No-Go")
		}
		if _, err := svc.UpdateMatter(ctx, p, matter.ID, in); err == nil {
			t.Fatal("generic update accepted No-Go")
		}
	}
	matter.Status = StatusConflictNoGo
	if err := svc.db.UpdateMatter(ctx, matter); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{StatusOpen, StatusProspect, StatusOnHold, StatusClosed} {
		if _, err := svc.UpdateMatter(ctx, staff, matter.ID, MatterInput{Name: matter.Name, PracticeAreaID: area, Status: status}); err == nil {
			t.Fatalf("No-Go changed to %s", status)
		}
	}
	got, err := svc.UpdateMatter(ctx, staff, matter.ID, MatterInput{Name: "Allowed rename", PracticeAreaID: area})
	if err != nil || got.Status != StatusConflictNoGo {
		t.Fatalf("%+v %v", got, err)
	}
}
