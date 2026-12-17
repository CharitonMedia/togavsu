package portabledocuments

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/portabledata"
)

const (
	sentinel      = "protected-name-sentinel.pdf"
	originalBody  = "Synthetic document\x00\xff"
	secondBody    = "Second synthetic version"
	renditionBody = "Synthetic rendition"
	attachBody    = "Synthetic attachment"
	objectSchema  = `{"type":"object","required":["id"],"properties":{"id":{"type":"string"}}}`
	createdAt     = "2026-12-16T15:30:00Z"
)

func TestValidateEmptyComplete(t *testing.T) {
	body := archiveCase{completeness: "complete"}.build(t)
	result, err := Validate(context.Background(), bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if result.Completeness != "complete" || result.Versions != 0 || result.Renditions != 0 {
		t.Fatalf("result %+v", result)
	}
}

func TestValidateIncludedOriginals(t *testing.T) {
	docs := positiveDocs(t)
	result, err := Validate(context.Background(), docs.reader, docs.size)
	if err != nil {
		t.Fatal(err)
	}
	if result.Completeness != "complete" || result.Versions != 3 || result.Renditions != 1 {
		t.Fatalf("result %+v", result)
	}
	if len(result.Findings) != 0 || len(result.Exclusions) != 0 {
		t.Fatalf("result %+v", result)
	}
	assertClean(t, err, result, FormatResult(result))
}

func TestValidateEmptyOriginal(t *testing.T) {
	body := archiveCase{
		completeness: "complete",
		streams: map[string]string{
			"matters":       `{"id":"matter-1"}`,
			"files":         fileLine("file-1", "ver-0"),
			"file_versions": versionLine("ver-0", "file-1", 1, "", true, false),
		},
		blobs: map[string]string{
			"documents/file-1/ver-0/original": "",
		},
	}.build(t)
	result, err := Validate(context.Background(), bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if result.Versions != 1 || result.Renditions != 0 {
		t.Fatalf("result %+v", result)
	}
	assertClean(t, err, result, FormatResult(result))
}

func TestValidatePartialExclusion(t *testing.T) {
	body := archiveCase{
		completeness: "partial",
		exclusions:   `[{"entity":"file_versions","id":"ver-q","reason":"quarantined"}]`,
		streams: map[string]string{
			"matters": `{"id":"matter-1"}`,
			"files":   fileLine("file-1", "ver-1"),
			"file_versions": versionLine("ver-1", "file-1", 1, originalBody, true, false) + "\n" +
				versionLine("ver-q", "file-1", 2, "", false, true),
		},
		blobs: map[string]string{
			"documents/file-1/ver-1/original": originalBody,
		},
	}.build(t)
	result, err := Validate(context.Background(), bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if result.Completeness != "partial" || result.Versions != 1 || len(result.Exclusions) != 1 {
		t.Fatalf("result %+v", result)
	}
	got := result.Exclusions[0]
	if got.Entity != "file_versions" || got.ID != "ver-q" || got.Reason != "quarantined" {
		t.Fatalf("exclusion %+v", got)
	}
	assertClean(t, err, result, FormatResult(result))
}

func TestValidateScopeExclusion(t *testing.T) {
	body := archiveCase{
		completeness: "partial",
		exclusions:   `[{"entity":"documents","id":"","reason":"not_requested"}]`,
		streams: map[string]string{
			"matters":       `{"id":"matter-1"}`,
			"files":         fileLine("file-1", "ver-1"),
			"file_versions": versionLine("ver-1", "file-1", 1, originalBody, false, false),
		},
	}.build(t)
	result, err := Validate(context.Background(), bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if result.Completeness != "partial" || result.Versions != 0 || len(result.Exclusions) != 1 {
		t.Fatalf("result %+v", result)
	}
	if result.Exclusions[0].Entity != "documents" || result.Exclusions[0].Reason != "not_requested" {
		t.Fatalf("exclusion %+v", result.Exclusions[0])
	}
	assertClean(t, err, result, FormatResult(result))
}

func TestValidateFailures(t *testing.T) {
	positive := positiveCase()
	cases := []struct {
		name  string
		build archiveCase
		want  string
	}{
		{
			name: "metadata digest mismatch",
			build: mutate(positive, func(c *archiveCase) {
				c.streams["file_versions"] = strings.Replace(c.streams["file_versions"], digest(originalBody), digest("changed"), 1)
			}),
			want: "contradictory",
		},
		{
			name: "size mismatch",
			build: mutate(positive, func(c *archiveCase) {
				c.streams["file_versions"] = strings.Replace(c.streams["file_versions"], fmt.Sprintf(`"size_bytes":%d`, len(originalBody)), `"size_bytes":1`, 1)
			}),
			want: "contradictory",
		},
		{
			name: "missing original",
			build: mutate(positive, func(c *archiveCase) {
				delete(c.blobs, "documents/file-1/ver-1/original")
			}),
			want: "missing_bytes",
		},
		{
			name: "undeclared original",
			build: archiveCase{
				completeness: "complete",
				blobs:        map[string]string{"documents/file-x/ver-x/original": "Orphan bytes"},
			},
			want: "undeclared_member",
		},
		{
			name: "unsafe document path",
			build: mutate(positive, func(c *archiveCase) {
				c.blobs["documents/"+sentinel] = "not a version"
			}),
			want: "unsafe_path",
		},
		{
			name: "duplicate version number",
			build: mutate(positive, func(c *archiveCase) {
				c.streams["file_versions"] = strings.Replace(c.streams["file_versions"], `"number":2`, `"number":1`, 1)
			}),
			want: "duplicate",
		},
		{
			name: "duplicate record id",
			build: mutate(positive, func(c *archiveCase) {
				line := versionLine("ver-1", "file-1", 1, originalBody, true, false)
				c.streams["file_versions"] = line + "\n" + line
				c.blobs["documents/file-1/ver-1/original"] = originalBody
			}),
			want: "duplicate record ID",
		},
		{
			name: "unresolved file",
			build: mutate(positive, func(c *archiveCase) {
				c.streams["file_versions"] = strings.Replace(c.streams["file_versions"], `"id":"file-1"`, `"id":"file-missing"`, 1)
			}),
			want: "unresolved",
		},
		{
			name: "link by name",
			build: mutate(positive, func(c *archiveCase) {
				c.streams["file_links"] = `{"id":"link-1","from_file":{"name":"` + sentinel + `"},"to_file":{"name":"` + sentinel + `"},"kind":"email_attachment"}`
			}),
			want: "unresolved",
		},
		{
			name: "missing matter",
			build: mutate(positive, func(c *archiveCase) {
				c.streams["files"] = strings.ReplaceAll(c.streams["files"], `"id":"matter-1"`, `"id":"matter-missing"`)
			}),
			want: "unresolved",
		},
		{
			name: "member path contradicts ids",
			build: mutate(positive, func(c *archiveCase) {
				c.streams["file_versions"] = strings.Replace(c.streams["file_versions"], "documents/file-1/ver-1/original", "documents/"+sentinel, 1)
			}),
			want: "contradictory",
		},
		{
			name: "complete archive excludes a version",
			build: mutate(positive, func(c *archiveCase) {
				c.exclusions = `[{"entity":"file_versions","id":"ver-1","reason":"unavailable"}]`
				delete(c.blobs, "documents/file-1/ver-1/original")
			}),
			want: "contradictory",
		},
		{
			name: "quarantined bytes are present",
			build: mutate(positive, func(c *archiveCase) {
				c.streams["file_versions"] = strings.Replace(c.streams["file_versions"], `"id":"ver-1","file":{"entity":"files","id":"file-1"},"number":1,"media_type":"application/pdf","size_bytes":`+fmt.Sprint(len(originalBody))+`,"sha256":"`+digest(originalBody)+`","saved_at":"`+createdAt+`","quarantined":false`, `"id":"ver-1","file":{"entity":"files","id":"file-1"},"number":1,"media_type":"application/pdf","size_bytes":`+fmt.Sprint(len(originalBody))+`,"sha256":"`+digest(originalBody)+`","saved_at":"`+createdAt+`","quarantined":true`, 1)
			}),
			want: "contradictory",
		},
		{
			name: "filename reason",
			build: mutate(positive, func(c *archiveCase) {
				c.completeness = "partial"
				c.exclusions = `[{"entity":"file_versions","id":"ver-1","reason":"` + sentinel + `"}]`
				delete(c.blobs, "documents/file-1/ver-1/original")
			}),
			want: "contradictory",
		},
		{
			name: "scope exclusion still carries bytes",
			build: mutate(positive, func(c *archiveCase) {
				c.completeness = "partial"
				c.exclusions = `[{"entity":"documents","id":"","reason":"not_requested"}]`
			}),
			want: "contradictory",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := tc.build.build(t)
			result, err := Validate(context.Background(), bytes.NewReader(body), int64(len(body)))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want error containing %q", err, tc.want)
			}
			if tc.name == "undeclared original" && result.Versions != 0 {
				t.Fatalf("invented versions: %+v", result)
			}
			assertClean(t, err, result, "")
		})
	}
}

func TestValidateCorruptArchiveOmitsFilename(t *testing.T) {
	docs := positiveCase()
	docs.badDigest = map[string]string{"documents/file-1/ver-1/original": strings.Repeat("ab", sha256.Size)}
	body := docs.build(t)
	_, err := Validate(context.Background(), bytes.NewReader(body), int64(len(body)))
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), sentinel) || strings.Contains(err.Error(), "documents/") {
		t.Fatalf("finding retained a path: %v", err)
	}
}

func TestValidateSymlinkOmitsFilename(t *testing.T) {
	body := archiveCase{
		completeness: "partial",
		blobs:        map[string]string{"documents/" + sentinel: "link"},
		modes:        map[string]fs.FileMode{"documents/" + sentinel: fs.ModeSymlink},
	}.build(t)
	_, err := Validate(context.Background(), bytes.NewReader(body), int64(len(body)))
	if err == nil || !strings.Contains(err.Error(), "invalid archive member") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), sentinel) {
		t.Fatalf("finding retained a filename: %v", err)
	}
}

func TestValidateQuarantinedBytesStayUnread(t *testing.T) {
	docs := positiveCase()
	docs.streams["file_versions"] = strings.Replace(docs.streams["file_versions"], `"quarantined":false,"member":"documents/file-1/ver-1/original"`, `"quarantined":true,"member":"documents/file-1/ver-1/original"`, 1)
	body := docs.build(t)
	offset := headerOffset(t, body, "documents/file-1/ver-1/original")
	verifyHits := countHits(body, offset, func(input io.ReaderAt, size int64) {
		_, _ = portabledata.VerifyCoreSchemas(context.Background(), input, size)
	})
	validateHits := countHits(body, offset, func(input io.ReaderAt, size int64) {
		_, _ = Validate(context.Background(), input, size)
	})
	if verifyHits == 0 || validateHits != verifyHits {
		t.Fatalf("quarantined member reads: verify %d validate %d", verifyHits, validateHits)
	}
}

func TestValidateCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	empty := bytes.NewReader(nil)
	if _, err := Validate(ctx, empty, empty.Size()); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want cancellation", err)
	}
}

func TestValidateCanceledWhileReadingOriginal(t *testing.T) {
	body := positiveDocs(t)
	offset := headerOffset(t, body.bytes, "documents/file-1/ver-1/original")
	prelim := countHits(body.bytes, offset, func(input io.ReaderAt, size int64) {
		_, _ = portabledata.VerifyCoreSchemas(context.Background(), input, size)
	})
	if prelim == 0 {
		t.Fatal("integrity pass did not read the original")
	}
	ctx, cancel := context.WithCancel(context.Background())
	reader := &cancelOnHit{r: bytes.NewReader(body.bytes), at: offset, failAt: prelim + 1, cancel: cancel}
	_, err := Validate(ctx, reader, int64(len(body.bytes)))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want cancellation", err)
	}
	if strings.Contains(err.Error(), sentinel) {
		t.Fatalf("finding retained a filename: %v", err)
	}
}

func TestValidateRejectsDeclaredBytesAboveCeiling(t *testing.T) {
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
	verifyHits := countHits(body, offset, func(input io.ReaderAt, size int64) {
		_, _ = portabledata.VerifyCoreSchemas(context.Background(), input, size)
	})
	validateHits := countHits(body, offset, func(input io.ReaderAt, size int64) {
		_, _ = Validate(context.Background(), input, size)
	})
	_, err := Validate(context.Background(), bytes.NewReader(body), int64(len(body)))
	if err == nil || !strings.Contains(err.Error(), "ceiling") {
		t.Fatalf("got %v", err)
	}
	if verifyHits == 0 || validateHits != 0 {
		t.Fatalf("oversized member reads: verify %d validate %d", verifyHits, validateHits)
	}
}

func TestValidateDetectsSourceChangedBetweenReads(t *testing.T) {
	changed := "Changed synthetic bytes!!"
	first := positiveCase().build(t)
	second := mutate(positiveCase(), func(c *archiveCase) {
		old := versionLine("ver-1", "file-1", 1, originalBody, true, false)
		next := versionLine("ver-1", "file-1", 1, changed, true, false)
		c.streams["file_versions"] = strings.Replace(c.streams["file_versions"], old, next, 1)
		c.blobs["documents/file-1/ver-1/original"] = changed
	}).build(t)
	alone, err := Validate(context.Background(), bytes.NewReader(second), int64(len(second)))
	if err != nil {
		t.Fatal(err)
	}
	if alone.Versions != 3 {
		t.Fatalf("replacement archive %+v", alone)
	}
	ctx := context.Background()
	counter := &countReader{r: bytes.NewReader(first)}
	size := int64(len(first))
	pinned, err := openArchive(counter, size)
	if err != nil {
		t.Fatal(err)
	}
	if err := pinned.rejectOversized(); err != nil {
		t.Fatal(err)
	}
	if err := pinned.pinChecksums(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := portabledata.VerifyCoreSchemas(ctx, counter, size); err != nil {
		t.Fatal(err)
	}
	if counter.n == 0 {
		t.Fatal("prefix did not read the archive")
	}
	flip := &flipAfter{first: first, second: second, after: counter.n}
	result, err := Validate(ctx, flip, size)
	if err == nil {
		t.Fatalf("accepted a source changed between reads: %+v", result)
	}
	if strings.Contains(err.Error(), sentinel) || strings.Contains(err.Error(), changed) {
		t.Fatalf("error retained archive text: %v", err)
	}
}

func TestMainReadsArchiveWithoutWriting(t *testing.T) {
	docs := positiveDocs(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.zip")
	if err := os.WriteFile(path, docs.bytes, 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	if err := Main(context.Background(), []string{"-archive", path}, &stdout); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("validator changed the archive")
	}
	if !strings.Contains(stdout.String(), "complete") || strings.Contains(stdout.String(), sentinel) {
		t.Fatalf("stdout %q", stdout.String())
	}
	if err := Main(context.Background(), []string{"-archive", dir}, &stdout); err == nil {
		t.Fatal("directory was accepted")
	}
	if err := Main(context.Background(), nil, &stdout); err == nil {
		t.Fatal("missing archive was accepted")
	}
}

type built struct {
	bytes  []byte
	reader *bytes.Reader
	size   int64
}

func positiveDocs(t *testing.T) built {
	t.Helper()
	body := positiveCase().build(t)
	reader := bytes.NewReader(body)
	return built{bytes: body, reader: reader, size: reader.Size()}
}

func positiveCase() archiveCase {
	return archiveCase{
		completeness: "complete",
		streams: map[string]string{
			"matters": `{"id":"matter-1"}`,
			"files":   fileLine("file-1", "ver-2") + "\n" + fileLine("file-2", "ver-3"),
			"file_versions": strings.Join([]string{
				versionLine("ver-1", "file-1", 1, originalBody, true, false),
				versionLine("ver-2", "file-1", 2, secondBody, false, false),
				versionLine("ver-3", "file-2", 1, attachBody, true, false),
			}, "\n"),
			"file_renditions": renditionLine("rend-1", "ver-2", "file-1", renditionBody),
			"file_links":      `{"id":"link-1","from_file":{"entity":"files","id":"file-2"},"to_file":{"entity":"files","id":"file-1"},"kind":"email_attachment"}`,
		},
		blobs: map[string]string{
			"documents/file-1/ver-1/original":          originalBody,
			"documents/file-1/ver-2/original":          secondBody,
			"documents/file-1/ver-2/renditions/rend-1": renditionBody,
			"documents/file-2/ver-3/original":          attachBody,
		},
	}
}

func mutate(base archiveCase, change func(*archiveCase)) archiveCase {
	next := archiveCase{
		completeness: base.completeness,
		exclusions:   base.exclusions,
		streams:      map[string]string{},
		blobs:        map[string]string{},
		modes:        map[string]fs.FileMode{},
		badDigest:    map[string]string{},
	}
	for key, value := range base.streams {
		next.streams[key] = value
	}
	for key, value := range base.blobs {
		next.blobs[key] = value
	}
	for key, value := range base.modes {
		next.modes[key] = value
	}
	for key, value := range base.badDigest {
		next.badDigest[key] = value
	}
	change(&next)
	return next
}

type archiveCase struct {
	completeness string
	exclusions   string
	streams      map[string]string
	blobs        map[string]string
	modes        map[string]fs.FileMode
	badDigest    map[string]string
}

func (c archiveCase) build(t *testing.T) []byte {
	t.Helper()
	members := map[string]string{
		"manifest.json": manifest(c.completeness, c.exclusions, c.streams),
		"README.txt":    "Synthetic archive",
	}
	for name, body := range c.streams {
		members["data/"+name+".jsonl"] = body
		members["schemas/"+name+".schema.json"] = objectSchema
	}
	for name, body := range c.blobs {
		members[name] = body
	}
	var buffer bytes.Buffer
	var checksums strings.Builder
	archive := zip.NewWriter(&buffer)
	for name, body := range members {
		mode := c.modes[name]
		writeMember(t, archive, name, body, mode)
		sum := digest(body)
		if replacement, ok := c.badDigest[name]; ok {
			sum = replacement
		}
		fmt.Fprintf(&checksums, "%s  %s\n", sum, name)
	}
	writeMember(t, archive, "checksums.sha256", checksums.String(), 0)
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func writeMember(t *testing.T, archive *zip.Writer, name, value string, mode fs.FileMode) {
	t.Helper()
	header := &zip.FileHeader{Name: name, Method: zip.Deflate}
	header.SetMode(mode | 0o600)
	writer, err := archive.CreateHeader(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(writer, value); err != nil {
		t.Fatal(err)
	}
}

func manifest(completeness, exclusions string, streams map[string]string) string {
	names := make([]string, 0, len(streams))
	for name := range streams {
		names = append(names, name)
	}
	slices.Sort(names)
	entities := make([]string, 0, len(names))
	for _, name := range names {
		entities = append(entities, fmt.Sprintf(`{"name":%q,"count":%d,"schema":"schemas/%s.schema.json"}`, name, recordCount(streams[name]), name))
	}
	extra := ""
	if exclusions != "" {
		extra = `,"exclusions":` + exclusions
	}
	return fmt.Sprintf(`{"format":"togavsu-portable-data","format_version":1,"export_id":"synthetic","application_version":"dev","created_at":%q,"completeness":%q,"entities":[%s]%s}`, createdAt, completeness, strings.Join(entities, ","), extra)
}

func recordCount(body string) int {
	if body == "" {
		return 0
	}
	return strings.Count(body, "\n") + 1
}

func fileLine(id, current string) string {
	return fmt.Sprintf(`{"id":%q,"name":%q,"arrived_name":%q,"matter":{"entity":"matters","id":"matter-1"},"contact":null,"folder":{"withheld":"outside_scope"},"current_version":{"entity":"file_versions","id":%q}}`, id, sentinel, sentinel, current)
}

func versionLine(id, fileID string, number int, body string, withMember, quarantined bool) string {
	member := ""
	if withMember {
		member = fmt.Sprintf(`,"member":"documents/%s/%s/original"`, fileID, id)
	}
	return fmt.Sprintf(`{"id":%q,"file":{"entity":"files","id":%q},"number":%d,"media_type":"application/pdf","size_bytes":%d,"sha256":%q,"saved_at":%q,"quarantined":%t%s}`, id, fileID, number, len(body), digest(body), createdAt, quarantined, member)
}

func renditionLine(id, versionID, fileID, body string) string {
	return fmt.Sprintf(`{"id":%q,"file_version":{"entity":"file_versions","id":%q},"kind":"pdf_preview","number":1,"media_type":"application/pdf","size_bytes":%d,"sha256":%q,"made_at":%q,"member":"documents/%s/%s/renditions/%s"}`, id, versionID, len(body), digest(body), createdAt, fileID, versionID, id)
}

func digest(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

func assertClean(t *testing.T, err error, result Result, extra string) {
	t.Helper()
	encoded, encErr := json.Marshal(result)
	if encErr != nil {
		t.Fatal(encErr)
	}
	blob := extra + string(encoded) + fmt.Sprint(err)
	if strings.Contains(blob, sentinel) {
		t.Fatalf("protected filename retained: %s", blob)
	}
	if strings.Contains(string(encoded), "Synthetic document") || bytes.Contains(encoded, []byte{0xff}) {
		t.Fatalf("archive payload retained: %s", encoded)
	}
	walkNoBytes(t, reflect.ValueOf(result))
}

func walkNoBytes(t *testing.T, value reflect.Value) {
	t.Helper()
	if !value.IsValid() {
		return
	}
	switch value.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !value.IsNil() {
			walkNoBytes(t, value.Elem())
		}
	case reflect.Slice:
		if value.Type().Elem().Kind() == reflect.Uint8 {
			t.Fatal("result retains a byte slice")
		}
		for i := 0; i < value.Len(); i++ {
			walkNoBytes(t, value.Index(i))
		}
	case reflect.Struct:
		for i := 0; i < value.NumField(); i++ {
			walkNoBytes(t, value.Field(i))
		}
	}
}

func headerOffset(t *testing.T, archive []byte, name string) int64 {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range reader.File {
		if member.Name != name {
			continue
		}
		field := reflect.ValueOf(member).Elem().FieldByName("headerOffset")
		if !field.IsValid() {
			t.Fatal("zip member offset is unavailable")
		}
		return field.Int()
	}
	t.Fatalf("member %s missing", name)
	return 0
}

type hitReader struct {
	r    io.ReaderAt
	at   int64
	hits int
}

func (r *hitReader) ReadAt(p []byte, off int64) (int, error) {
	if off == r.at {
		r.hits++
	}
	return r.r.ReadAt(p, off)
}

func countHits(archive []byte, at int64, run func(io.ReaderAt, int64)) int {
	reader := &hitReader{r: bytes.NewReader(archive), at: at}
	run(reader, int64(len(archive)))
	return reader.hits
}

type countReader struct {
	r io.ReaderAt
	n int
}

func (r *countReader) ReadAt(p []byte, off int64) (int, error) {
	r.n++
	return r.r.ReadAt(p, off)
}

type flipAfter struct {
	first  []byte
	second []byte
	after  int
	reads  int
}

func (f *flipAfter) ReadAt(p []byte, off int64) (int, error) {
	f.reads++
	src := f.first
	if f.reads > f.after {
		src = f.second
	}
	return bytes.NewReader(src).ReadAt(p, off)
}

type cancelOnHit struct {
	r      io.ReaderAt
	at     int64
	hits   int
	failAt int
	cancel context.CancelFunc
}

func (r *cancelOnHit) ReadAt(p []byte, off int64) (int, error) {
	if off == r.at {
		r.hits++
		if r.hits == r.failAt {
			r.cancel()
			return 0, context.Canceled
		}
	}
	return r.r.ReadAt(p, off)
}
