package modules

import (
	"context"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestUploadEventGoesOnlyToTheOwningModule: file_upload.created is delivered to the
// module that opened the upload and to no other, even one holding files:write.
func TestUploadEventGoesOnlyToTheOwningModule(t *testing.T) {
	s := &Service{d: Deps{Now: time.Now}}
	approved := map[string]bool{"events:read": true, "files:write": true}
	ev := domain.Event{Meta: domain.Meta{ID: "upload-event"}, Action: "file_upload.created", RecordType: "file_upload", RecordID: "upload-1", ModuleID: "drop-folder"}
	for id, want := range map[string]bool{"drop-folder": true, "other-mod": false} {
		ok, err := s.mayRead(context.Background(), &Installed{ID: id, Approved: approved}, ev, nil)
		if err != nil || ok != want {
			t.Errorf("%s: may read %v (%v), want %v", id, ok, err, want)
		}
	}
	ev.ModuleID = ""
	if ok, err := s.mayRead(context.Background(), &Installed{ID: "drop-folder", Approved: approved}, ev, nil); err != nil || ok {
		t.Errorf("a user's upload event reached a module: %v %v", ok, err)
	}
}
