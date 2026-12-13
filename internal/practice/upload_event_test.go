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
