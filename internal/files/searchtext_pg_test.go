package files

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// addMarkdown adds a Markdown copy of f's current version and returns its id.
func addMarkdown(t *testing.T, e *env, p domain.Principal, f FileView, md string) domain.ID {
	t.Helper()
	r, err := e.svc.AddRendition(context.Background(), p, f.ID, *f.CurrentVersionID, "markdown", strings.NewReader(md), int64(len(md)))
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
}

// heldRow reads a file's search text row: the copy it names and its body, or empty.
func heldRow(t *testing.T, e *env, file domain.ID) (domain.ID, string) {
	t.Helper()
	var r, body string
	err := e.pool.QueryRowContext(context.Background(), `SELECT rendition_id, body FROM file_search_text WHERE file_id = $1`, file).Scan(&r, &body)
	if err != nil && !strings.Contains(err.Error(), "no rows") {
		t.Fatal(err)
	}
	return domain.ID(r), body
}

// asCarried leaves a file's search text as a carry-over leaves it: the row the restored
// database held (from an older copy), or none when it held none.
func asCarried(t *testing.T, e *env, file, older domain.ID, olderText string) {
	t.Helper()
	ctx := context.Background()
	if _, err := e.pool.ExecContext(ctx, `DELETE FROM file_search_text WHERE file_id = $1`, file); err != nil {
		t.Fatal(err)
	}
	if older == "" {
		return
	}
	if _, err := e.pool.ExecContext(ctx, `INSERT INTO file_search_text (file_id, rendition_id, body) VALUES ($1, $2, $3)`,
		file, older, strings.ToLower(olderText)); err != nil {
		t.Fatal(err)
	}
}

func found(t *testing.T, e *env, p domain.Principal, text string, file domain.ID) bool {
	t.Helper()
	out, err := e.svc.Search(context.Background(), p, text, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range out {
		if f.ID == file {
			return true
		}
	}
	return false
}

// TestPGRebuildSearchTextFindsACarriedCopy is the carry-over finding: a Markdown copy
// brought back after a restore had no search text, so its text was not found. The
// rebuild writes the row from the newest copy, and a second run reads nothing.
func TestPGRebuildSearchTextFindsACarriedCopy(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := e.create(e.staff, NewFile{Name: "memo.txt", MatterID: e.open}, "memo")
	older := "# Draft\nearly outline\n"
	r1 := addMarkdown(t, e, e.attorney, f, older)
	newer := "# Final\nSettlement Quokka terms\n"
	r2 := addMarkdown(t, e, e.attorney, f, newer)
	// The restored database's row names the older copy; carry-over wrote r2 and its
	// bytes but no search text.
	asCarried(t, e, f.ID, r1, older)
	if found(t, e, e.staff, "quokka", f.ID) {
		t.Fatal("the carried copy's text is found before the rebuild")
	}
	n, err := e.svc.RebuildSearchText(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n.Written != 1 || n.Removed != 0 {
		t.Fatalf("rebuild = %+v, want one written", n)
	}
	if r, body := heldRow(t, e, f.ID); r != r2 || body != strings.ToLower(newer) {
		t.Fatalf("row = %s %q, want %s %q", r, body, r2, strings.ToLower(newer))
	}
	if !found(t, e, e.staff, "quokka", f.ID) {
		t.Fatal("search misses the carried copy's text after the rebuild")
	}
	// A matching row is never read again: a damaged copy no longer matters to it.
	corruptLocal(t, e, r2)
	if n, err := e.svc.RebuildSearchText(ctx); err != nil || n != (SearchRebuild{}) {
		t.Fatalf("second rebuild = %+v %v, want nothing", n, err)
	}
}

// TestPGRebuildSearchTextWritesAMissingRow: a file with a Markdown copy and no row at
// all (a carried file, or a copy carried onto a file that had none) gets one, read
// through the location's encryption on storage that is always sealed.
func TestPGRebuildSearchTextWritesAMissingRow(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	_, s3 := e.s3()
	e.makeDefault(s3)
	f := e.create(e.staff, NewFile{Name: "letter.txt", MatterID: e.open}, "letter")
	md := "Dear client,\nthe Wombat clause stays.\n"
	r := addMarkdown(t, e, e.attorney, f, md)
	asCarried(t, e, f.ID, "", "")
	n, err := e.svc.RebuildSearchText(ctx)
	if err != nil || n.Written != 1 {
		t.Fatalf("rebuild = %+v %v", n, err)
	}
	if got, body := heldRow(t, e, f.ID); got != r || body != strings.ToLower(md) {
		t.Fatalf("row = %s %q", got, body)
	}
	if !found(t, e, e.staff, "wombat clause", f.ID) {
		t.Fatal("search misses the rebuilt text")
	}
}

// TestPGRebuildSearchTextKeepsAccess: a file's text is rebuilt as AddRendition writes
// it, every staff user finds it, and a client who is not on the matter does not.
func TestPGRebuildSearchTextKeepsAccess(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := e.create(e.attorney, NewFile{Name: "second.txt", MatterID: e.second}, "second")
	md := "privileged Pangolin notes\n"
	addMarkdown(t, e, e.attorney, f, md)
	asCarried(t, e, f.ID, "", "")
	if n, err := e.svc.RebuildSearchText(ctx); err != nil || n.Written != 1 {
		t.Fatalf("rebuild = %+v %v", n, err)
	}
	for _, who := range []domain.Principal{e.attorney, e.staff2} {
		if !found(t, e, who, "pangolin", f.ID) {
			t.Fatal("a firm user does not find the rebuilt text")
		}
	}
	if found(t, e, e.client, "pangolin", f.ID) {
		t.Fatal("a client off the matter finds the file")
	}
}

// TestPGRebuildSearchTextDropsAPurgedFilesRow: a purge carried over sets purged_at,
// but the row the restored database held stays; the rebuild removes it, as Purge does.
func TestPGRebuildSearchTextDropsAPurgedFilesRow(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := e.create(e.staff, NewFile{Name: "gone.txt", MatterID: e.open}, "gone")
	md := "emptied Narwhal text\n"
	r := addMarkdown(t, e, e.attorney, f, md)
	purgeFile(t, e, f)
	asCarried(t, e, f.ID, r, md)
	n, err := e.svc.RebuildSearchText(ctx)
	if err != nil || n != (SearchRebuild{Removed: 1}) {
		t.Fatalf("rebuild = %+v %v, want one removed", n, err)
	}
	if got, _ := heldRow(t, e, f.ID); got != "" {
		t.Fatalf("a purged file keeps search text naming %s", got)
	}
}

// TestPGRebuildSearchTextGoesOnPastAnUnreadableCopy: a copy whose bytes are not in
// storage is named in the error and left for the next run; the other files are still
// written.
func TestPGRebuildSearchTextGoesOnPastAnUnreadableCopy(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	bad := e.create(e.staff, NewFile{Name: "bad.txt", MatterID: e.open}, "bad")
	badCopy := addMarkdown(t, e, e.attorney, bad, "missing bytes\n")
	good := e.create(e.staff, NewFile{Name: "good.txt", MatterID: e.open}, "good")
	addMarkdown(t, e, e.attorney, good, "readable Axolotl copy\n")
	asCarried(t, e, bad.ID, "", "")
	asCarried(t, e, good.ID, "", "")
	if err := os.Remove(localPath(t, e, badCopy)); err != nil {
		t.Fatal(err)
	}
	n, err := e.svc.RebuildSearchText(ctx)
	if err == nil || !strings.Contains(err.Error(), string(bad.ID)) {
		t.Fatalf("error = %v, want one naming %s", err, bad.ID)
	}
	if n.Written != 1 {
		t.Fatalf("rebuild = %+v, want the readable file written", n)
	}
	if !found(t, e, e.staff, "axolotl", good.ID) {
		t.Fatal("the readable file was not rebuilt")
	}
	if got, _ := heldRow(t, e, bad.ID); got != "" {
		t.Fatalf("the unreadable copy got a row naming %s", got)
	}
}
