package practice

import (
	"context"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestUploadEventsShowOnlyToTheirOwner: a file_upload event reaches timelines and the
// Activities feed only for the user and module pair that opened the upload, the same
// pair the upload row is bound to. Admins get no bypass.
func TestUploadEventsShowOnlyToTheirOwner(t *testing.T) {
	s := &Service{}
	ctx := context.Background()
	staff := person(tid(3), domain.RoleStaff)
	other := person(tid(4), domain.RoleStaff)
	admin := person(tid(1), domain.RoleAdmin)
	viaModule := domain.Principal{Source: domain.SourceModule, ModuleID: "drop-folder", UserID: tid(4), Roles: []domain.Role{domain.RoleStaff}}
	userOwned := domain.Event{Action: "file_upload.created", RecordType: "file_upload", RecordID: "upload-1", ActorID: staff.UserID}
	moduleAlone := domain.Event{Action: "file_upload.created", RecordType: "file_upload", RecordID: "upload-3", ActorID: domain.ID("drop-folder"), ModuleID: "drop-folder"}
	moduleOwned := domain.Event{Action: "file_upload.created", RecordType: "file_upload", RecordID: "upload-2", ActorID: tid(4), ModuleID: "drop-folder"}
	for _, c := range []struct {
		name string
		p    domain.Principal
		row  domain.Event
		want bool
	}{
		{"uploader", staff, userOwned, true},
		{"other staff", other, userOwned, false},
		{"admin", admin, userOwned, false},
		{"owning module", viaModule, moduleOwned, true},
		{"same user without the module", other, moduleOwned, false},
		{"another module", domain.Principal{Source: domain.SourceModule, ModuleID: "other-mod", UserID: tid(4)}, moduleOwned, false},
		{"another user through the same module", domain.Principal{Source: domain.SourceModule, ModuleID: "drop-folder", UserID: tid(3), Roles: []domain.Role{domain.RoleStaff}}, moduleOwned, false},
		{"the module on its own", domain.Principal{Source: domain.SourceModule, ModuleID: "drop-folder"}, moduleOwned, false},
		{"the module on its own, its own upload", domain.Principal{Source: domain.SourceModule, ModuleID: "drop-folder"}, moduleAlone, true},
		{"a user through the module, the module's own upload", viaModule, moduleAlone, false},
	} {
		if got := s.fileEventAllows(ctx, c.p, c.row); got != c.want {
			t.Errorf("%s: sees the upload event %v, want %v", c.name, got, c.want)
		}
	}
}

type movedFileStore struct {
	Store
	now, contact domain.ID
}

func (m movedFileStore) FilePlacement(context.Context, domain.ID) (domain.ID, domain.ID, error) {
	return m.now, m.contact, nil
}

// A file that moves onto a walled matter takes its earlier events with it: staff
// outside the wall stop seeing them on the matter where they were written.
func TestFileEventsFollowTheFilesCurrentMatter(t *testing.T) {
	svc, db := newSvc(t)
	ctx := context.Background()
	admin := person(tid(1), domain.RoleAdmin)
	staff := person(tid(3), domain.RoleStaff)
	putUser(t, db, admin, "Admin")
	area := makeArea(t, svc, admin, "Probate")
	open := makeMatter(t, svc, staff, area, "Open matter", "")
	walled := makeMatter(t, svc, staff, area, "Walled matter", "")
	if err := svc.SetWall(ctx, admin, walled.ID, []domain.ID{admin.UserID}); err != nil {
		t.Fatal(err)
	}
	ev := domain.Event{Action: "file.created", RecordType: "file", RecordID: tid(90), MatterID: open.ID}
	svc.db = movedFileStore{Store: svc.db, now: open.ID}
	if !svc.fileEventAllows(ctx, staff, ev) {
		t.Fatal("staff lost an event for a file still on an open matter")
	}
	svc.db = movedFileStore{Store: svc.db.(movedFileStore).Store, now: walled.ID}
	if svc.fileEventAllows(ctx, staff, ev) {
		t.Fatal("staff outside the wall still see an event for a file that moved behind it")
	}
	if !svc.fileEventAllows(ctx, admin, ev) {
		t.Fatal("an admin lost the event")
	}
	// A file that now has only a contact, one seen only through the walled matter.
	hidden, err := svc.CreateContact(ctx, admin, ContactInput{Kind: KindPerson, GivenName: "Wall", FamilyName: "Party"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddParty(ctx, admin, walled.ID, PartyInput{ContactID: hidden.ID, Role: "client", Primary: true}); err != nil {
		t.Fatal(err)
	}
	svc.db = movedFileStore{Store: svc.db.(movedFileStore).Store, contact: hidden.ID}
	if svc.fileEventAllows(ctx, staff, ev) {
		t.Fatal("staff outside the wall see an event for a file on a contact behind it")
	}
	if !svc.fileEventAllows(ctx, admin, ev) {
		t.Fatal("an admin lost the contact-only file's event")
	}
}
