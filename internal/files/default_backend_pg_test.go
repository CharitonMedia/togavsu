package files

import (
	"context"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestPGNewFilesGoToTheDefaultBackendSetting: files.default_backend picks the kind of
// storage new files go to, and marking a storage default saves its kind there.
func TestPGNewFilesGoToTheDefaultBackendSetting(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	_, s3 := e.s3()
	landed := func(name string) domain.ID {
		t.Helper()
		f := e.create(e.staff, NewFile{Name: name, MatterID: e.open}, "body")
		v, err := e.svc.st.getVersion(ctx, *f.CurrentVersionID)
		if err != nil {
			t.Fatal(err)
		}
		return v.StorageBackendID
	}
	if got := landed("a.txt"); got != e.local.ID {
		t.Fatalf("default local disk: landed on %s", got)
	}
	if _, err := e.reg.Set(ctx, "files.default_backend", "s3", e.admin); err != nil {
		t.Fatal(err)
	}
	if got := landed("b.txt"); got != s3.ID {
		t.Fatalf("setting s3: landed on %s", got)
	}
	// No Dropbox storage yet: the storage marked default takes new files.
	if _, err := e.reg.Set(ctx, "files.default_backend", "dropbox", e.admin); err != nil {
		t.Fatal(err)
	}
	if got := landed("c.txt"); got != e.local.ID {
		t.Fatalf("no dropbox: landed on %s", got)
	}
	// Marking S3 default saves s3 in the setting.
	e.makeDefault(s3)
	if v, err := e.reg.Get(ctx, "files.default_backend"); err != nil || v != "s3" {
		t.Fatalf("setting after marking s3 default = %q %v", v, err)
	}
	if got := landed("d.txt"); got != s3.ID {
		t.Fatalf("s3 marked default: landed on %s", got)
	}
	// An older install that never saved the setting keeps using the marked storage.
	if _, err := e.reg.Reset(ctx, "files.default_backend", e.admin); err != nil {
		t.Fatal(err)
	}
	if got := landed("e.txt"); got != s3.ID {
		t.Fatalf("setting never saved, s3 marked default: landed on %s", got)
	}
}
