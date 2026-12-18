package portabledocuments

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/portabledata"
)

func TestPrepareOriginalsByteForByte(t *testing.T) {
	docs := positiveDocs(t)
	validated, vErr := Validate(context.Background(), docs.reader, docs.size)
	prep, err := Prepare(context.Background(), docs.reader, docs.size)
	if vErr != nil || err != nil {
		t.Fatalf("validate %v prepare %v", vErr, err)
	}
	if prep.Completeness != "complete" || prep.Renditions != validated.Renditions || prep.Renditions != 1 {
		t.Fatalf("prep %+v validated %+v", prep, validated)
	}
	if len(prep.Files) != 2 || prep.Files[0].ID != "file-1" || prep.Files[1].ID != "file-2" {
		t.Fatalf("files %+v", prep.Files)
	}
	first := prep.Files[0]
	if !first.Approved || first.CurrentVersion != "ver-2" || first.Matter != (Reference{ID: "matter-1"}) || first.Contact != (Reference{}) || first.Folder != (Reference{Withheld: "outside_scope"}) {
		t.Fatalf("file %+v", first)
	}
	if len(first.Versions) != 2 || first.Versions[0].ID != "ver-1" || first.Versions[1].ID != "ver-2" {
		t.Fatalf("versions %+v", first.Versions)
	}
	if first.Versions[0].Number > first.Versions[1].Number {
		t.Fatalf("version order %+v", first.Versions)
	}
	expectVersion(t, first.Versions[0], originalBody, false)
	expectVersion(t, first.Versions[1], secondBody, false)
	second := prep.Files[1]
	if !second.Approved || len(second.Versions) != 1 || second.Versions[0].ID != "ver-3" || second.CurrentVersion != "ver-3" {
		t.Fatalf("second %+v", second)
	}
	expectVersion(t, second.Versions[0], attachBody, false)
	if len(prep.Links) != 1 || prep.Links[0] != (Link{ID: "link-1", FromFile: "file-2", ToFile: "file-1", Kind: linkAttachment}) {
		t.Fatalf("links %+v", prep.Links)
	}
	if got := readOriginal(t, prep, "ver-1"); !bytes.Equal(got, []byte(originalBody)) {
		t.Fatalf("original %q", got)
	}
	if got := readOriginal(t, prep, "ver-1"); !bytes.Equal(got, []byte(originalBody)) {
		t.Fatalf("second read %q", got)
	}
	if got := readOriginal(t, prep, "ver-2"); !bytes.Equal(got, []byte(secondBody)) {
		t.Fatalf("second version %q", got)
	}
	if got := readOriginal(t, prep, "ver-3"); !bytes.Equal(got, []byte(attachBody)) {
		t.Fatalf("attachment %q", got)
	}
	rc, openErr := prep.OpenOriginal(context.Background(), "rend-1")
	if rc != nil || !errors.Is(openErr, ErrUnprepared) {
		t.Fatalf("rendition open rc=%v err=%v", rc, openErr)
	}
	assertPreparationClean(t, prep, FormatPreparation(prep))
}

func TestPrepareOrdersVersionsBySourceNumber(t *testing.T) {
	body := archiveCase{
		completeness: "complete",
		streams: map[string]string{
			"matters": `{"id":"matter-1"}`,
			"files":   fileLine("file-1", "ver-a"),
			"file_versions": versionLine("ver-a", "file-1", 2, secondBody, false, false) + "\n" +
				versionLine("ver-b", "file-1", 1, originalBody, false, false),
		},
		blobs: map[string]string{
			"documents/file-1/ver-a/original": secondBody,
			"documents/file-1/ver-b/original": originalBody,
		},
	}.build(t)
	prep, err := Prepare(context.Background(), bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	versions := prep.Files[0].Versions
	if len(prep.Files) != 1 || !prep.Files[0].Approved || len(versions) != 2 || versions[0].ID != "ver-b" || versions[1].ID != "ver-a" {
		t.Fatalf("versions %+v", versions)
	}
	if versions[0].Number > versions[1].Number {
		t.Fatalf("numbers %d then %d", versions[0].Number, versions[1].Number)
	}
	if got := readOriginal(t, prep, "ver-b"); !bytes.Equal(got, []byte(originalBody)) {
		t.Fatalf("first source version %q", got)
	}
}

func TestPrepareKeepsVersionGaps(t *testing.T) {
	body := archiveCase{
		completeness: "complete",
		streams: map[string]string{
			"matters": `{"id":"matter-1"}`,
			"files":   fileLine("file-1", "ver-3"),
			"file_versions": versionLine("ver-3", "file-1", 3, secondBody, false, false) + "\n" +
				versionLine("ver-1", "file-1", 1, originalBody, false, false),
		},
		blobs: map[string]string{
			"documents/file-1/ver-1/original": originalBody,
			"documents/file-1/ver-3/original": secondBody,
		},
	}.build(t)
	prep, err := Prepare(context.Background(), bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	versions := prep.Files[0].Versions
	if len(versions) != 2 || versions[0].ID != "ver-1" || versions[1].ID != "ver-3" || !prep.Files[0].Approved {
		t.Fatalf("versions %+v approved %v", versions, prep.Files[0].Approved)
	}
	for _, version := range versions {
		if version.Number == 2 {
			t.Fatalf("invented version %+v", versions)
		}
	}
}

func TestPrepareEmptyOriginal(t *testing.T) {
	body := archiveCase{
		completeness: "complete",
		streams: map[string]string{
			"matters":       `{"id":"matter-1"}`,
			"files":         fileLine("file-1", "ver-0"),
			"file_versions": versionLine("ver-0", "file-1", 1, "", true, false),
		},
		blobs: map[string]string{"documents/file-1/ver-0/original": ""},
	}.build(t)
	prep, err := Prepare(context.Background(), bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if len(prep.Files) != 1 || !prep.Files[0].Approved || len(prep.Files[0].Versions) != 1 {
		t.Fatalf("prep %+v", prep)
	}
	expectVersion(t, prep.Files[0].Versions[0], "", false)
	if got := readOriginal(t, prep, "ver-0"); len(got) != 0 {
		t.Fatalf("empty original %q", got)
	}
	assertPreparationClean(t, prep, FormatPreparation(prep))
}

func TestPrepareEmptyComplete(t *testing.T) {
	body := archiveCase{completeness: "complete"}.build(t)
	prep, err := Prepare(context.Background(), bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if prep.Completeness != "complete" || len(prep.Files) != 0 || len(prep.Links) != 0 || len(prep.Exclusions) != 0 {
		t.Fatalf("prep %+v", prep)
	}
	text := FormatPreparation(prep)
	if !strings.Contains(text, "Approved files: 0.") || !strings.Contains(text, "Verified original versions: 0.") {
		t.Fatalf("summary %s", text)
	}
}

func TestPreparePartialDoesNotApproveAffectedFile(t *testing.T) {
	body := archiveCase{
		completeness: "partial",
		exclusions:   `[{"entity":"file_versions","id":"ver-q","reason":"quarantined"}]`,
		streams: map[string]string{
			"matters": `{"id":"matter-1"}`,
			"files":   fileLine("file-1", "ver-1"),
			"file_versions": versionLine("ver-1", "file-1", 1, originalBody, true, false) + "\n" +
				versionLine("ver-q", "file-1", 2, "", false, true),
		},
		blobs: map[string]string{"documents/file-1/ver-1/original": originalBody},
	}.build(t)
	prep, err := Prepare(context.Background(), bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	file := prep.Files[0]
	if prep.Completeness != "partial" || file.Approved || len(file.Versions) != 2 {
		t.Fatalf("file %+v", file)
	}
	if file.Versions[0].Original != OriginalVerified || file.Versions[1].Original != OriginalExcluded || file.Versions[1].Reason != "quarantined" || !file.Versions[1].Quarantined {
		t.Fatalf("versions %+v", file.Versions)
	}
	if len(prep.Exclusions) != 1 || prep.Exclusions[0] != (Exclusion{Entity: "file_versions", ID: "ver-q", Reason: "quarantined"}) {
		t.Fatalf("exclusions %+v", prep.Exclusions)
	}
	if got := readOriginal(t, prep, "ver-1"); !bytes.Equal(got, []byte(originalBody)) {
		t.Fatalf("included original %q", got)
	}
	rc, openErr := prep.OpenOriginal(context.Background(), "ver-q")
	if rc != nil || !errors.Is(openErr, ErrExcluded) {
		t.Fatalf("excluded open rc=%v err=%v", rc, openErr)
	}
	text := FormatPreparation(prep)
	if !strings.Contains(text, "Approved files: 0.") || !strings.Contains(text, "Excluded original versions: 1.") {
		t.Fatalf("summary %s", text)
	}
	assertPreparationClean(t, prep, text)
}

func TestPrepareApprovesOnlyUnaffectedFiles(t *testing.T) {
	body := archiveCase{
		completeness: "partial",
		exclusions:   `[{"entity":"file_versions","id":"ver-q","reason":"unavailable"}]`,
		streams: map[string]string{
			"matters": `{"id":"matter-1"}`,
			"files":   fileLine("file-1", "ver-1") + "\n" + fileLine("file-2", "ver-2"),
			"file_versions": versionLine("ver-1", "file-1", 1, originalBody, false, false) + "\n" +
				versionLine("ver-2", "file-2", 1, secondBody, false, false) + "\n" +
				versionLine("ver-q", "file-2", 2, "", false, false),
		},
		blobs: map[string]string{
			"documents/file-1/ver-1/original": originalBody,
			"documents/file-2/ver-2/original": secondBody,
		},
	}.build(t)
	prep, err := Prepare(context.Background(), bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if len(prep.Files) != 2 || !prep.Files[0].Approved || prep.Files[0].ID != "file-1" || prep.Files[1].Approved || prep.Files[1].ID != "file-2" {
		t.Fatalf("files %+v", prep.Files)
	}
	if got := readOriginal(t, prep, "ver-1"); !bytes.Equal(got, []byte(originalBody)) {
		t.Fatalf("unaffected original %q", got)
	}
	if got := readOriginal(t, prep, "ver-2"); !bytes.Equal(got, []byte(secondBody)) {
		t.Fatalf("included sibling %q", got)
	}
	rc, openErr := prep.OpenOriginal(context.Background(), "ver-q")
	if rc != nil || !errors.Is(openErr, ErrExcluded) {
		t.Fatalf("excluded sibling rc=%v err=%v", rc, openErr)
	}
	text := FormatPreparation(prep)
	if !strings.Contains(text, "Approved files: 1.") {
		t.Fatalf("summary %s", text)
	}
	assertPreparationClean(t, prep, text)
}

func TestPrepareScopeExclusionWithholdsEveryOriginal(t *testing.T) {
	body := archiveCase{
		completeness: "partial",
		exclusions:   `[{"entity":"documents","id":"","reason":"not_requested"}]`,
		streams: map[string]string{
			"matters":       `{"id":"matter-1"}`,
			"files":         fileLine("file-1", "ver-1"),
			"file_versions": versionLine("ver-1", "file-1", 1, originalBody, false, false),
		},
	}.build(t)
	prep, err := Prepare(context.Background(), bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if prep.Files[0].Approved || prep.Files[0].Versions[0].Original != OriginalExcluded || prep.Files[0].Versions[0].Reason != "not_requested" {
		t.Fatalf("file %+v", prep.Files[0])
	}
	rc, openErr := prep.OpenOriginal(context.Background(), "ver-1")
	if rc != nil || !errors.Is(openErr, ErrExcluded) {
		t.Fatalf("scope open rc=%v err=%v", rc, openErr)
	}
	assertPreparationClean(t, prep, FormatPreparation(prep))
}

func TestPrepareFailuresMatchValidation(t *testing.T) {
	positive := positiveCase()
	cases := []struct {
		name  string
		build archiveCase
		want  string
	}{
		{
			name: "missing original",
			build: mutate(positive, func(c *archiveCase) {
				delete(c.blobs, "documents/file-1/ver-1/original")
			}),
			want: "missing_bytes",
		},
		{
			name: "metadata digest mismatch",
			build: mutate(positive, func(c *archiveCase) {
				c.streams["file_versions"] = strings.Replace(c.streams["file_versions"], digest(originalBody), digest("changed"), 1)
			}),
			want: "contradictory",
		},
		{
			name: "corrupt member",
			build: mutate(positive, func(c *archiveCase) {
				c.badDigest = map[string]string{"documents/file-1/ver-1/original": strings.Repeat("ab", 32)}
			}),
			want: "checksum mismatch",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := tc.build.build(t)
			_, vErr := Validate(context.Background(), bytes.NewReader(body), int64(len(body)))
			prep, err := Prepare(context.Background(), bytes.NewReader(body), int64(len(body)))
			if prep != nil || vErr == nil || err == nil || vErr.Error() != err.Error() || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("validate %v prepare %v prep %v", vErr, err, prep)
			}
			if strings.Contains(err.Error(), sentinel) || strings.Contains(err.Error(), "documents/") {
				t.Fatalf("error retained a path: %v", err)
			}
		})
	}
}

func TestPrepareQuarantinedBytesStayUnread(t *testing.T) {
	docs := positiveCase()
	docs.streams["file_versions"] = strings.Replace(docs.streams["file_versions"], `"quarantined":false,"member":"documents/file-1/ver-1/original"`, `"quarantined":true,"member":"documents/file-1/ver-1/original"`, 1)
	body := docs.build(t)
	offset := headerOffset(t, body, "documents/file-1/ver-1/original")
	verifyHits := countHits(body, offset, func(input io.ReaderAt, size int64) {
		_, _ = Validate(context.Background(), input, size)
	})
	prepareHits := countHits(body, offset, func(input io.ReaderAt, size int64) {
		prep, err := Prepare(context.Background(), input, size)
		if prep != nil || err == nil || !strings.Contains(err.Error(), "contradictory") {
			t.Fatalf("prep %v err %v", prep, err)
		}
	})
	if verifyHits == 0 || prepareHits != verifyHits {
		t.Fatalf("quarantined member reads: validate %d prepare %d", verifyHits, prepareHits)
	}
}

func TestPrepareOpenLeavesRenditionUnread(t *testing.T) {
	body := positiveCase().build(t)
	offset := headerOffset(t, body, "documents/file-1/ver-2/renditions/rend-1")
	reader := &hitReader{r: bytes.NewReader(body), at: offset}
	prep, err := Prepare(context.Background(), reader, int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if reader.hits == 0 {
		t.Fatal("preparation did not check the rendition")
	}
	checked := reader.hits
	for _, id := range []string{"ver-1", "ver-2", "ver-3"} {
		_ = readOriginal(t, prep, id)
	}
	if reader.hits != checked {
		t.Fatalf("original reads touched a rendition: before %d after %d", checked, reader.hits)
	}
}

func TestPrepareCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	empty := bytes.NewReader(nil)
	prep, err := Prepare(ctx, empty, empty.Size())
	if prep != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("prep %v err %v", prep, err)
	}
}

func TestPrepareCanceledWhileReadingOriginal(t *testing.T) {
	body := positiveDocs(t)
	offset := headerOffset(t, body.bytes, "documents/file-1/ver-1/original")
	prelim := countHits(body.bytes, offset, func(input io.ReaderAt, size int64) {
		_, _ = portabledata.VerifyCoreSchemas(context.Background(), input, size)
	})
	if prelim == 0 {
		t.Fatal("validation did not read the original")
	}
	ctx, cancel := context.WithCancel(context.Background())
	reader := &cancelOnHit{r: bytes.NewReader(body.bytes), at: offset, failAt: prelim + 1, cancel: cancel}
	prep, err := Prepare(ctx, reader, int64(len(body.bytes)))
	if prep != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("prep %v err %v", prep, err)
	}
	if strings.Contains(err.Error(), sentinel) {
		t.Fatalf("error retained a filename: %v", err)
	}
}

func TestPrepareOpenCanceled(t *testing.T) {
	body := positiveCase().build(t)
	offset := headerOffset(t, body, "documents/file-1/ver-1/original")
	prelim := countHits(body, offset, func(input io.ReaderAt, size int64) {
		if _, err := Prepare(context.Background(), input, size); err != nil {
			t.Fatal(err)
		}
	})
	if prelim == 0 {
		t.Fatal("preparation did not read the original")
	}
	ctx, cancel := context.WithCancel(context.Background())
	reader := &cancelOnHit{r: bytes.NewReader(body), at: offset, failAt: prelim + 1, cancel: cancel}
	prep, err := Prepare(ctx, reader, int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	rc, err := prep.OpenOriginal(ctx, "ver-1")
	if rc != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("rc %v err %v", rc, err)
	}
}

func TestPrepareOpenRejectsChangedBytes(t *testing.T) {
	body := positiveCase().build(t)
	offset := headerOffset(t, body, "documents/file-1/ver-1/original")
	prelim := countHits(body, offset, func(input io.ReaderAt, size int64) {
		if _, err := Prepare(context.Background(), input, size); err != nil {
			t.Fatal(err)
		}
	})
	if prelim == 0 {
		t.Fatal("preparation did not read the original")
	}
	reader := &flipAfter{r: bytes.NewReader(body), at: offset, after: prelim}
	prep, err := Prepare(context.Background(), reader, int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	rc, err := prep.OpenOriginal(context.Background(), "ver-1")
	if rc != nil || err == nil {
		t.Fatalf("rc %v err %v", rc, err)
	}
	if strings.Contains(err.Error(), sentinel) || strings.Contains(err.Error(), "documents/") || strings.Contains(err.Error(), originalBody) {
		t.Fatalf("error retained archive contents: %v", err)
	}
}

func TestPrepareRejectsDeclaredBytesAboveCeiling(t *testing.T) {
	previous := maxVersionBytes
	maxVersionBytes = 1 << 3
	t.Cleanup(func() { maxVersionBytes = previous })
	body := archiveCase{
		completeness: "complete",
		streams: map[string]string{
			"matters":       `{"id":"matter-1"}`,
			"files":         fileLine("file-1", "ver-1"),
			"file_versions": versionLine("ver-1", "file-1", 1, originalBody, true, false),
		},
		blobs: map[string]string{"documents/file-1/ver-1/original": originalBody},
	}.build(t)
	offset := headerOffset(t, body, "documents/file-1/ver-1/original")
	hits := countHits(body, offset, func(input io.ReaderAt, size int64) {
		prep, err := Prepare(context.Background(), input, size)
		if prep != nil || err == nil || !strings.Contains(err.Error(), "ceiling") {
			t.Fatalf("prep %v err %v", prep, err)
		}
	})
	if hits != 0 {
		t.Fatalf("oversized member reads %d", hits)
	}
}

func TestPreparationScalesByFile(t *testing.T) {
	const files = 1024
	const perFile = 3
	visits := &visitCtx{Context: context.Background()}
	check, result := scalePlan(files, perFile, visits)
	prep, err := check.preparation(result)
	if err != nil {
		t.Fatal(err)
	}
	// One check before grouping, one per version while grouping, one per file,
	// one per version while reading that file's bucket, one before links, one
	// per link while copying, and one after the links are sorted. A scan of
	// every version for every file would be much larger.
	versions := files * perFile
	links := len(check.linkRows)
	wantVisits := 2 + files + 2*versions + links + 1
	if visits.visits != wantVisits {
		t.Fatalf("context checks %d, want %d", visits.visits, wantVisits)
	}
	if prep.Completeness != "partial" || prep.Renditions != 7 || len(prep.Files) != files {
		t.Fatalf("prep files %d renditions %d completeness %s", len(prep.Files), prep.Renditions, prep.Completeness)
	}
	if len(prep.Links) != 2 || prep.Links[0].ID != "link-a" || prep.Links[1].ID != "link-b" || prep.Links[0].Kind != linkConversion || prep.Links[1].Kind != linkAttachment {
		t.Fatalf("links %+v", prep.Links)
	}
	verified := 0
	excluded := 0
	for i, file := range prep.Files {
		wantID := fmt.Sprintf("file-%04d", i)
		if file.ID != wantID || file.CurrentVersion != fmt.Sprintf("ver-%04d-%d", i, 2) || file.Matter.ID != "matter-1" {
			t.Fatalf("file %d %+v", i, file)
		}
		if len(file.Versions) != perFile {
			t.Fatalf("file %s versions %d", file.ID, len(file.Versions))
		}
		for n, version := range file.Versions {
			number := uint64(n + 1)
			wantVersion := fmt.Sprintf("ver-%04d-%d", i, number)
			if version.ID != wantVersion || version.Number != number || version.SHA256 != digest(wantVersion) || version.SizeBytes != number || version.MediaType != "application/pdf" || version.SavedAt != createdAt {
				t.Fatalf("version %+v", version)
			}
			withheld := i%2 == 1 && number == 2
			if withheld {
				excluded++
				if version.Original != OriginalExcluded || version.Reason != "unavailable" || file.Approved {
					t.Fatalf("excluded version %+v approved %v", version, file.Approved)
				}
				if _, openable := prep.originals[version.ID]; openable {
					t.Fatalf("excluded version %s is openable", version.ID)
				}
				continue
			}
			verified++
			if version.Original != OriginalVerified || version.Reason != "" || !file.Approved && i%2 == 0 {
				t.Fatalf("verified version %+v approved %v", version, file.Approved)
			}
			if prep.originals[version.ID].sha != version.SHA256 || prep.originals[version.ID].size != version.SizeBytes {
				t.Fatalf("pinned original %+v", prep.originals[version.ID])
			}
		}
		if i%2 == 0 && !file.Approved {
			t.Fatalf("complete file %s was not approved", file.ID)
		}
	}
	if verified != len(prep.originals) || excluded != len(prep.excluded) || excluded != len(prep.Exclusions) {
		t.Fatalf("verified %d originals %d excluded %d exclusions %d", verified, len(prep.originals), excluded, len(prep.Exclusions))
	}
}

func TestPreparationCancelsDuringWork(t *testing.T) {
	const files = 64
	const perFile = 3
	versions := files * perFile
	const links = 2
	cases := []struct {
		name   string
		failAt int
	}{
		{name: "during grouping", failAt: 2},
		{name: "after the first file", failAt: 1 + versions + 1 + perFile + 1},
		{name: "during link copy", failAt: 2 + files + 2*versions + 1},
		{name: "after link sort", failAt: 2 + files + 2*versions + links + 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			visits := &visitCtx{Context: context.Background(), failAt: tc.failAt}
			check, result := scalePlan(files, perFile, visits)
			prep, err := check.preparation(result)
			if prep != nil || !errors.Is(err, context.Canceled) || visits.visits != tc.failAt {
				t.Fatalf("prep %v err %v visits %d", prep, err, visits.visits)
			}
		})
	}
}

func TestPreparationStopsWhenCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	check := &checker{
		ctx: ctx,
		fileRows: map[string]fileRec{
			"file-1": {id: "file-1", current: "ver-1"},
		},
		versionRows: map[string]versionRec{
			"ver-1": {id: "ver-1", fileID: "file-1", number: 1, usable: true},
		},
		verified: map[string]struct{}{"ver-1": {}},
	}
	prep, err := check.preparation(Result{Completeness: "complete"})
	if prep != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("prep %v err %v", prep, err)
	}
}

func TestPrepareRejectsPlainBytes(t *testing.T) {
	body := []byte("not-a-zip")
	prep, err := Prepare(context.Background(), bytes.NewReader(body), int64(len(body)))
	if prep != nil || err == nil {
		t.Fatalf("prep %v err %v", prep, err)
	}
}

// visitCtx counts context checks. failAt, when set, cancels on that check.
type visitCtx struct {
	context.Context
	visits int
	failAt int
}

func (v *visitCtx) Err() error {
	if err := v.Context.Err(); err != nil {
		return err
	}
	v.visits++
	if v.failAt > 0 && v.visits == v.failAt {
		return context.Canceled
	}
	return nil
}

func scalePlan(files, perFile int, ctx context.Context) (*checker, Result) {
	fileRows := make(map[string]fileRec, files)
	versionRows := make(map[string]versionRec, files*perFile)
	verified := map[string]struct{}{}
	withheld := map[string]string{}
	exclusions := make([]Exclusion, 0, files/2)
	for i := 0; i < files; i++ {
		fileID := fmt.Sprintf("file-%04d", i)
		current := fmt.Sprintf("ver-%04d-%d", i, 2)
		fileRows[fileID] = fileRec{id: fileID, current: current, matter: relation{id: "matter-1"}}
		for n := perFile; n >= 1; n-- {
			number := uint64(n)
			id := fmt.Sprintf("ver-%04d-%d", i, number)
			versionRows[id] = versionRec{
				id: id, fileID: fileID, number: number, media: "application/pdf",
				size: number, sha: digest(id), savedAt: createdAt, usable: true,
			}
			if i%2 == 1 && number == 2 {
				withheld[id] = "unavailable"
				exclusions = append(exclusions, Exclusion{Entity: entityVersions, ID: id, Reason: "unavailable"})
				continue
			}
			verified[id] = struct{}{}
		}
	}
	check := &checker{
		ctx: ctx, fileRows: fileRows, versionRows: versionRows, verified: verified, withheldVersions: withheld,
		linkRows: []linkRec{
			{id: "link-b", from: "file-0001", to: "file-0000", kind: linkAttachment},
			{id: "link-a", from: "file-0000", to: "file-0001", kind: linkConversion},
		},
	}
	return check, Result{Completeness: "partial", Exclusions: exclusions, Renditions: 7}
}

func expectVersion(t *testing.T, version Version, body string, quarantined bool) {
	t.Helper()
	if version.Original != OriginalVerified || version.Reason != "" || version.Quarantined != quarantined {
		t.Fatalf("version %+v", version)
	}
	if version.MediaType != "application/pdf" || version.SavedAt != createdAt || version.SHA256 != digest(body) || version.SizeBytes != uint64(len(body)) {
		t.Fatalf("metadata %+v", version)
	}
}

func readOriginal(t *testing.T, prep *Preparation, id string) []byte {
	t.Helper()
	rc, err := prep.OpenOriginal(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	if err := rc.Close(); err != nil {
		t.Fatal(err)
	}
	return got
}

func assertPreparationClean(t *testing.T, prep *Preparation, extra string) {
	t.Helper()
	encoded, err := json.Marshal(prep)
	if err != nil {
		t.Fatal(err)
	}
	blob := extra + string(encoded)
	if strings.Contains(extra, sentinel) || strings.Contains(extra, "file-1") || strings.Contains(extra, "ver-1") || strings.Contains(extra, digest(originalBody)) {
		t.Fatalf("summary identified a record: %s", extra)
	}
	if strings.Contains(blob, sentinel) || strings.Contains(blob, "documents/") || strings.Contains(blob, "Synthetic document") || bytes.Contains(encoded, []byte{0xff}) {
		t.Fatalf("preparation retained protected contents: %s", blob)
	}
	walkNoBytes(t, reflect.ValueOf(prep.Files))
	walkNoBytes(t, reflect.ValueOf(prep.Links))
	walkNoBytes(t, reflect.ValueOf(prep.Exclusions))
}

type flipAfter struct {
	r     io.ReaderAt
	at    int64
	hits  int
	after int
}

func (f *flipAfter) ReadAt(p []byte, off int64) (int, error) {
	n, err := f.r.ReadAt(p, off)
	if off == f.at && n > 0 {
		f.hits++
		if f.hits > f.after {
			p[0] ^= 0x5a
		}
	}
	return n, err
}
