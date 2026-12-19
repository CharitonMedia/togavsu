package files_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentapproval"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentcommit"
)

func apiCode(err error) string {
	var api *domain.APIError
	if errors.As(err, &api) {
		return api.Code
	}
	return ""
}

// DeleteFolder locks the folder row before it counts the folder's files. An
// approved import holds that row FOR NO KEY UPDATE until its file commits, so
// the two serialize in either order and no file is left in a deleted folder.
func TestDeleteFolderSerializesWithApprovedImport(t *testing.T) {
	ctx := context.Background()
	t.Run("import commits first and the delete is refused", func(t *testing.T) {
		w := newWorld(t)
		req := w.approve(t)
		finished := make(chan error, 1)
		portabledocumentcommit.SetAuthorizationBarrier(func() {
			go func() {
				finished <- w.env.Service().DeleteFolder(context.Background(), w.admin, w.folder)
			}()
			// The delete waits on the folder row the import holds, at the
			// lock it takes before it counts files.
			waitForLock(t, w.pool, "%FROM folders WHERE id = $1 FOR UPDATE%")
			if count(t, w.pool, `SELECT count(*) FROM files`) != 0 {
				t.Fatal("the import's file was visible while the delete waited")
			}
		})
		t.Cleanup(func() { portabledocumentcommit.SetAuthorizationBarrier(nil) })
		got, err := w.commit.Commit(ctx, w.admin, req)
		portabledocumentcommit.SetAuthorizationBarrier(nil)
		if err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-finished:
			if apiCode(err) != domain.CodeConflict {
				t.Fatalf("delete after the import committed into the folder: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("delete did not finish after the import committed")
		}
		if count(t, w.pool, `SELECT count(*) FROM folders WHERE id = $1`, string(w.folder)) != 1 {
			t.Fatal("the folder holding the imported file was deleted")
		}
		if count(t, w.pool, `SELECT count(*) FROM files WHERE id = $1 AND folder = $2`, string(got.FileID), string(w.folder)) != 1 {
			t.Fatal("the imported file is not in its folder")
		}
		if count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'folder' AND entity_id = $1 AND new_value = ''`, string(w.folder)) != 0 {
			t.Fatal("a refused delete wrote a folder deletion audit")
		}
		if committedVersion(t, w, w.admin, got.FileID, got.VersionID) != originalBody {
			t.Fatal("the import did not keep the original bytes")
		}
	})
	t.Run("delete commits first and the import is refused", func(t *testing.T) {
		w := newWorld(t)
		req := w.approve(t)
		done := make(chan error, 1)
		// The enclosing transaction holds DeleteFolder's lock and delete
		// open until the import is seen waiting on the folder row.
		err := audit.WithTx(ctx, w.pool, func(ctx context.Context) error {
			if err := w.env.Service().DeleteFolder(ctx, w.admin, w.folder); err != nil {
				return err
			}
			go func() {
				_, err := w.commit.Commit(context.Background(), w.admin, req)
				done <- err
			}()
			waitForLock(t, w.pool, "%portable_auth_folder%")
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if reason(t, err) != portabledocumentapproval.ReasonRejected {
				t.Fatalf("import after the folder was deleted: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("import did not finish after the delete committed")
		}
		assertNoFile(t, w)
		if count(t, w.pool, `SELECT count(*) FROM folders WHERE id = $1`, string(w.folder)) != 0 {
			t.Fatal("the deleted folder came back")
		}
	})
	t.Run("an empty folder still deletes and a second delete is not found", func(t *testing.T) {
		w := newWorld(t)
		if err := w.env.Service().DeleteFolder(ctx, w.admin, w.folder); err != nil {
			t.Fatal(err)
		}
		if count(t, w.pool, `SELECT count(*) FROM folders WHERE id = $1`, string(w.folder)) != 0 {
			t.Fatal("the empty folder was not deleted")
		}
		if count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'folder' AND entity_id = $1 AND new_value = ''`, string(w.folder)) != 1 {
			t.Fatal("the delete did not record its audit")
		}
		if err := w.env.Service().DeleteFolder(ctx, w.admin, w.folder); apiCode(err) != domain.CodeNotFound {
			t.Fatalf("second delete: %v", err)
		}
	})
}
