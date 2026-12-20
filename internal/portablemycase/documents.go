package portablemycase

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"path"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/portabledata"
	"github.com/CharitonMedia/togavsu/internal/portabledocuments"
	"golang.org/x/text/unicode/norm"
)

// The MyCase documents bundle.
//
// MyCase's "Migrating out of MyCase" article says the full backup lists
// documents without their bytes. Originals come from separate downloads, per
// case or through MyCase Drive, and MyCase publishes no layout for them. This
// bundle is Togavsu's own contract for those downloads. It is not a native
// MyCase format:
//
//   - one ZIP with one top folder per case. Files may sit at any depth below
//     it: <case folder>/<file name> or <case folder>/<folders>/<file name>;
//   - by default each top folder is named with the case's MyCase ID exactly as
//     the cases export's MyCase ID column carries it;
//   - when the downloaded folders are named by case title instead, the bundle
//     adds one list at its root, togavsu-case-folders.csv, prepared once, with
//     the header "MyCase ID,Folder" and one row per top folder. Then only the
//     listed folders have a case, and the folder name is matched exactly
//     after Unicode NFC normalization, so a ZIP tool that stores names
//     decomposed still matches the list;
//   - a case's files belong to the canonical matter matters:<MyCase ID>, the
//     id a cases upload stages and the stored matter mapping keys on. No
//     matter is matched by title;
//   - the bundle may also carry MyCase's own cases export, unchanged, at its
//     root as cases.csv. Its rows are read exactly as a cases upload reads
//     them, so each case is staged with its Case/Matter Name and Practice Area
//     and its files join it by MyCase ID in the same upload. A case with files
//     but no row is staged by MyCase ID only. Without cases.csv, a case gets
//     its name and practice area from a cases upload of the same dataset;
//   - the last path segment is the file name and becomes the display name, in
//     Unicode NFC.
//     Folders below the case folder are not recreated: the file is filed at
//     the root of the matter its case maps to;
//   - a file outside any usable case folder stays in the archive with its
//     matter marked unknown, so the file step reports it and files the rest.
//     A path that is absolute, climbs with "..", uses a backslash, has an
//     empty or control-character segment, or names the same source file as
//     another member, an invalid folder list, or an unreadable member refuses
//     the whole bundle.
//
// Bytes are copied unchanged, stored uncompressed, and hashed. The bundle has
// no MyCase document id, version history, media type, or save time, and none
// is invented. A file's canonical id is "doc-" and the SHA-256 of its source
// identity: the resolved MyCase case ID and the file's path below that case's
// folder, in Unicode NFC. The case folder's own name is not part of it, so a
// case downloaded once into a folder named by MyCase ID and once into a
// folder named by title, or split across bundles, names each file the same
// way and a later upload replays it; the same relative path under two
// different cases names two files. A file with no usable case is keyed by its
// whole path in a separate namespace. Two members of one bundle with the same
// identity refuse the bundle. Its one version is "ver-" and the same digest. media_type
// follows the extension rule the file service uses for an ordinary upload.
// saved_at is the archive's created_at, the conversion time, not a MyCase
// save time.
const (
	gapBundleLayout    = "bundle_layout_invalid"
	gapBundleDuplicate = "bundle_path_repeated"
	gapBundleList      = "bundle_case_folders_invalid"
	gapBundleUnknown   = "bundle_case_unknown"
	bundleFolderList   = "togavsu-case-folders.csv"
	bundleCasesExport  = "cases.csv"
	bundleFilePrefix   = "doc-"
	bundleVersionPref  = "ver-"
	maxBundleMembers   = 1 << 16
	maxBundleName      = 1<<8 - 1
	bundleFilesSchema  = "schemas/files.schema.json"
	bundleFiles        = "data/files.jsonl"
	bundleVerSchema    = "schemas/file_versions.schema.json"
	bundleVersions     = "data/file_versions.jsonl"
)

var errBundleLimit = errors.New("mycase documents bundle exceeds decoded size limit")

type bundleRef struct {
	Entity string `json:"entity"`
	ID     string `json:"id"`
}

type bundleWithheld struct {
	Withheld string `json:"withheld"`
}

type bundleFile struct {
	ID      string    `json:"id"`
	Name    string    `json:"name,omitempty"`
	Current bundleRef `json:"current_version"`
	Matter  any       `json:"matter"`
	Contact *struct{} `json:"contact"`
	Folder  *struct{} `json:"folder"`
}

type bundleVersion struct {
	ID          string    `json:"id"`
	File        bundleRef `json:"file"`
	Number      int       `json:"number"`
	MediaType   string    `json:"media_type"`
	SizeBytes   int       `json:"size_bytes"`
	SHA256      string    `json:"sha256"`
	SavedAt     string    `json:"saved_at"`
	Quarantined bool      `json:"quarantined"`
}

// bundleEntry is one file. caseID is empty when its folder has no usable case.
type bundleEntry struct {
	fileID, versionID, caseID, name, media, sum string
	body                                        []byte
}

// PreviewDocumentsBundle reads a MyCase documents bundle and builds a partial
// canonical archive: one matter per case ID and one single-version file per
// member, with the member's bytes. limit caps the decoded bytes read from the
// bundle. A refused bundle is reported on the Report with no archive, and the
// caller refuses the upload. A file with no usable case is kept and counted
// on the Report. The archive passes the canonical schema check and the
// document validator before it is returned. Nothing is written.
func PreviewDocumentsBundle(ctx context.Context, input io.ReaderAt, size, limit int64, meta PreviewMeta) ([]byte, Report, error) {
	if err := ctx.Err(); err != nil {
		return nil, Report{}, err
	}
	if err := meta.validate(); err != nil {
		return nil, Report{}, err
	}
	reader, err := zip.NewReader(input, size)
	if err != nil {
		return nil, Report{}, fmt.Errorf("open mycase documents bundle: %w", err)
	}
	if len(reader.File) > maxBundleMembers {
		return nil, Report{}, errors.New("mycase documents bundle exceeds member limit")
	}
	report := Report{Records: []RecordRef{}, Gaps: []Gap{}, Findings: []Finding{}, Unresolved: []Unresolved{}}
	remaining := limit
	folders, listed, err := readFolderList(reader, &remaining)
	if err != nil {
		return nil, Report{}, err
	}
	if listed && folders == nil {
		report.Gaps = append(report.Gaps, Gap{Code: gapBundleList, Area: areaDocuments})
		return nil, report, nil
	}
	caseRows, joined, err := readBundleCases(ctx, reader, &remaining)
	if err != nil {
		return nil, Report{}, err
	}
	report.Findings = append(report.Findings, caseRows.Findings...)
	report.Unresolved = append(report.Unresolved, caseRows.Unresolved...)
	entries := make([]bundleEntry, 0, len(reader.File))
	seen := make(map[string]struct{}, len(reader.File))
	cases := map[string]int{}
	for i, member := range reader.File {
		if err := ctx.Err(); err != nil {
			return nil, Report{}, err
		}
		row := i + one
		if member.Mode().IsDir() {
			name, slash := strings.CutSuffix(member.Name, "/")
			if _, safe := bundleSegments(name); !slash || !safe || member.UncompressedSize64 != uint64(0) {
				report.Gaps = append(report.Gaps, Gap{Code: gapBundleLayout, Area: areaDocuments, Row: row})
			}
			continue
		}
		if listed && member.Name == bundleFolderList {
			continue
		}
		if joined && member.Name == bundleCasesExport {
			continue
		}
		segments, ok := bundleSegments(member.Name)
		if !ok || !member.Mode().IsRegular() {
			report.Gaps = append(report.Gaps, Gap{Code: gapBundleLayout, Area: areaDocuments, Row: row})
			continue
		}
		caseID := bundleCase(segments, folders, listed)
		key := bundleDocumentKey(caseID, segments)
		if _, dup := seen[key]; dup {
			report.Gaps = append(report.Gaps, Gap{Code: gapBundleDuplicate, Area: areaDocuments, Row: row})
			continue
		}
		seen[key] = struct{}{}
		name := norm.NFC.String(segments[len(segments)-one])
		if strings.TrimSpace(name) == "" || len(name) > maxBundleName {
			name = ""
		}
		body, err := readBundleMember(member, remaining)
		if err != nil {
			return nil, Report{}, err
		}
		remaining -= int64(len(body))
		bodySum := sha256.Sum256(body)
		entries = append(entries, bundleEntry{
			fileID: bundleFilePrefix + key, versionID: bundleVersionPref + key, caseID: caseID, name: name,
			media: bundleMedia(name), sum: hex.EncodeToString(bodySum[:]), body: body,
		})
		if caseID == "" {
			report.Gaps = append(report.Gaps, Gap{Code: gapBundleUnknown, Area: areaDocuments, Row: row})
			continue
		}
		if _, known := cases[caseID]; !known {
			cases[caseID] = row
		}
	}
	if refusedBundle(report.Gaps) {
		sortGaps(report.Gaps)
		return nil, report, nil
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].fileID < entries[j].fileID })
	rows := append([]Matter(nil), caseRows.Matters...)
	listedCase := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		listedCase[row.SourceID] = struct{}{}
	}
	caseIDs := make([]string, 0, len(cases))
	for id := range cases {
		if _, ok := listedCase[id]; !ok {
			caseIDs = append(caseIDs, id)
		}
	}
	sort.Strings(caseIDs)
	for _, id := range caseIDs {
		rows = append(rows, Matter{SourceID: id, Row: cases[id]})
	}
	matterLines, matterRefs, matterGaps, err := selectMatters(draftMatters(rows))
	if err != nil {
		return nil, Report{}, err
	}
	var matters, filesBody, versions bytes.Buffer
	for _, line := range matterLines {
		matters.Write(line)
	}
	report.Records = append(report.Records, matterRefs...)
	report.Gaps = append(report.Gaps, matterGaps...)
	savedAt := meta.CreatedAt.UTC().Format(time.RFC3339Nano)
	blobs := make(map[string][]byte, len(entries))
	for _, entry := range entries {
		var matter any = bundleWithheld{Withheld: portabledocuments.WithheldSourceUnknown}
		if entry.caseID != "" {
			matter = bundleRef{Entity: areaMatters, ID: canonicalID(areaMatters, entry.caseID)}
		}
		fileLine, err := encodeJSONLine(bundleFile{
			ID: entry.fileID, Name: entry.name, Matter: matter,
			Current: bundleRef{Entity: "file_versions", ID: entry.versionID},
		})
		if err != nil {
			return nil, Report{}, err
		}
		versionLine, err := encodeJSONLine(bundleVersion{
			ID: entry.versionID, File: bundleRef{Entity: "files", ID: entry.fileID}, Number: one,
			MediaType: entry.media, SizeBytes: len(entry.body), SHA256: entry.sum, SavedAt: savedAt,
		})
		if err != nil {
			return nil, Report{}, err
		}
		filesBody.Write(fileLine)
		versions.Write(versionLine)
		blobs["documents/"+entry.fileID+"/"+entry.versionID+"/original"] = entry.body
		report.Records = append(report.Records, RecordRef{
			CanonicalID: entry.fileID, Area: areaDocuments, SourceID: entry.caseID, Kind: "document",
		})
	}
	sortGaps(report.Gaps)
	archive, err := writeBundleArchive(meta, matters.Bytes(), filesBody.Bytes(), versions.Bytes(), blobs, bundleWarnings(report))
	if err != nil {
		return nil, Report{}, err
	}
	if _, err := portabledata.VerifyCoreSchemas(ctx, bytes.NewReader(archive), int64(len(archive))); err != nil {
		return nil, Report{}, err
	}
	if _, err := portabledocuments.Validate(ctx, bytes.NewReader(archive), int64(len(archive))); err != nil {
		return nil, Report{}, err
	}
	return archive, report, nil
}

// readBundleCases reads cases.csv at the bundle root, MyCase's own cases
// export, with the cases upload's reader. joined is false when the bundle has
// none. A second root cases.csv refuses the bundle.
func readBundleCases(ctx context.Context, reader *zip.Reader, remaining *int64) (Result, bool, error) {
	var export *zip.File
	for _, member := range reader.File {
		if member.Name == bundleCasesExport {
			if export != nil {
				return Result{}, false, errors.New("mycase documents bundle repeats cases.csv")
			}
			export = member
		}
	}
	if export == nil {
		return newResult(), false, nil
	}
	body, err := readBundleMember(export, *remaining)
	if err != nil {
		return Result{}, false, err
	}
	*remaining -= int64(len(body))
	result := newResult()
	var decoded int64
	if err := readArea(ctx, &result, memberSpec{area: areaMatters, kind: kindCase}, bytes.NewReader(body), &decoded); err != nil {
		return Result{}, false, err
	}
	sortResult(&result)
	return result, true, nil
}

// refusedBundle reports a gap that refuses the whole bundle. An unknown case
// folder is not one: that file is kept and reported by the file step.
func refusedBundle(gaps []Gap) bool {
	for _, gap := range gaps {
		switch gap.Code {
		case gapBundleLayout, gapBundleDuplicate, gapBundleList:
			return true
		}
	}
	return false
}

// bundleSegments splits a member path. It refuses an absolute path, "." or
// ".." segments, an empty segment, a backslash, text that is not UTF-8, and
// control characters, so no path can climb out of its case folder.
func bundleSegments(name string) ([]string, bool) {
	if name == "" || !utf8.ValidString(name) || strings.ContainsAny(name, "\\") || strings.HasPrefix(name, "/") {
		return nil, false
	}
	segments := strings.Split(name, "/")
	for _, segment := range segments {
		if segment == "" || segment == "." || segment == ".." || strings.ContainsFunc(segment, unicode.IsControl) {
			return nil, false
		}
	}
	return segments, true
}

// bundleDocumentKey is the hex SHA-256 of one file's source identity. A file
// in a case is keyed by its MyCase case ID and its path below the case
// folder; the case folder's name is not part of the key, so a folder named by
// title and one named by ID give the same key for the same case. A file with
// no case is keyed by its whole path. The path is in Unicode NFC, and the
// parts are joined with NUL, which no member path or case ID carries, under
// different prefixes so the two kinds of key never meet.
func bundleDocumentKey(caseID string, segments []string) string {
	identity := "unfiled\x00" + norm.NFC.String(strings.Join(segments, "/"))
	if caseID != "" {
		identity = "case\x00" + caseID + "\x00" + norm.NFC.String(strings.Join(segments[one:], "/"))
	}
	sum := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(sum[:])
}

// bundleCase returns the MyCase ID for a file's top folder, or "" when the
// file has no usable case: it sits at the bundle root, its folder is not on
// the folder list, or, without a list, the folder name is not a usable ID.
// A listed folder is matched in Unicode NFC.
func bundleCase(segments []string, folders map[string]string, listed bool) string {
	if len(segments) < one+one {
		return ""
	}
	if listed {
		return folders[norm.NFC.String(segments[0])]
	}
	if bundleCaseID(segments[0]) {
		return segments[0]
	}
	return ""
}

// bundleCaseID accepts a MyCase ID the cases upload can stage and the stored
// matter mapping can keep: no whitespace and a canonical id within the
// mapping's length limit.
func bundleCaseID(id string) bool {
	if !stageableSourceID(areaMatters, id) || strings.ContainsFunc(id, unicode.IsSpace) {
		return false
	}
	return len(canonicalID(areaMatters, id)) <= maxBundleName
}

// readFolderList reads togavsu-case-folders.csv from the bundle root. listed
// is false when the bundle has no list. A list that is unreadable, lacks the
// exact header, names a folder twice, or has a row without one usable MyCase
// ID and one folder name returns listed with a nil map.
func readFolderList(reader *zip.Reader, remaining *int64) (map[string]string, bool, error) {
	var list *zip.File
	for _, member := range reader.File {
		if member.Name == bundleFolderList {
			if list != nil {
				return nil, true, nil
			}
			list = member
		}
	}
	if list == nil {
		return nil, false, nil
	}
	body, err := readBundleMember(list, *remaining)
	if err != nil {
		return nil, false, err
	}
	*remaining -= int64(len(body))
	if !utf8.Valid(body) {
		return nil, true, nil
	}
	rows, err := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(body, []byte(utf8BOM)))).ReadAll()
	if err != nil || len(rows) == 0 || len(rows[0]) != one+one || rows[0][0] != "MyCase ID" || rows[0][one] != "Folder" {
		return nil, true, nil
	}
	folders := make(map[string]string, len(rows)-one)
	for _, row := range rows[one:] {
		if len(row) != one+one {
			return nil, true, nil
		}
		id, folder := row[0], norm.NFC.String(row[one])
		if _, dup := folders[folder]; dup || !bundleCaseID(id) {
			return nil, true, nil
		}
		if segments, ok := bundleSegments(folder); !ok || len(segments) != one {
			return nil, true, nil
		}
		folders[folder] = id
	}
	return folders, true, nil
}

func readBundleMember(member *zip.File, remaining int64) ([]byte, error) {
	if remaining < int64(0) || member.UncompressedSize64 > uint64(remaining) {
		return nil, errBundleLimit
	}
	opened, err := member.Open()
	if err != nil {
		return nil, fmt.Errorf("open mycase documents bundle member: %w", err)
	}
	defer opened.Close()
	// Reading to EOF lets archive/zip check the member's CRC.
	body, err := io.ReadAll(io.LimitReader(opened, remaining+1))
	if err != nil {
		return nil, fmt.Errorf("read mycase documents bundle member: %w", err)
	}
	if int64(len(body)) > remaining {
		return nil, errBundleLimit
	}
	if uint64(len(body)) != member.UncompressedSize64 {
		return nil, errors.New("mycase documents bundle member size mismatch")
	}
	return body, nil
}

// bundleMedia is the file service's ordinary-upload rule: the extension's
// registered type, or application/octet-stream.
func bundleMedia(name string) string {
	if media := mime.TypeByExtension(path.Ext(name)); media != "" {
		return media
	}
	return "application/octet-stream"
}

func bundleWarnings(report Report) []previewWarning {
	warnings := previewWarnings(report)
	for i := range warnings {
		if warnings[i].Code == "mycase_partial" {
			warnings[i].Detail = "Togavsu MyCase documents bundle. Each original is filed under its MyCase case ID. A case in the bundle's cases.csv is staged with its Case/Matter Name and Practice Area; any other case is staged by MyCase ID only. Folders, document IDs, version history, and save times are not in the bundle."
		}
	}
	return warnings
}

func writeBundleArchive(meta PreviewMeta, matters, filesBody, versions []byte, blobs map[string][]byte, warnings []previewWarning) ([]byte, error) {
	streams := []struct {
		name, schema, data string
		body               []byte
		schemaBody         string
	}{
		{"contacts", previewSchema, previewContacts, nil, contactsPreviewSchema},
		{"file_versions", bundleVerSchema, bundleVersions, versions, fileVersionsBundleSchema},
		{"files", bundleFilesSchema, bundleFiles, filesBody, filesBundleSchema},
		{"matters", previewMatterSchema, previewMatters, matters, mattersPreviewSchema},
	}
	members := map[string][]byte{"README.txt": []byte(bundleReadme)}
	entities := make([]map[string]any, 0, len(streams))
	for _, stream := range streams {
		body := stream.body
		if body == nil {
			body = []byte{}
		}
		members[stream.data] = body
		members[stream.schema] = []byte(stream.schemaBody)
		entities = append(entities, map[string]any{
			"name": stream.name, "count": bytes.Count(body, []byte("\n")), "schema": stream.schema,
		})
	}
	for name, body := range blobs {
		members[name] = body
	}
	manifest, err := manifestWith(meta, entities, warnings)
	if err != nil {
		return nil, err
	}
	members["manifest.json"] = manifest
	names := make([]string, 0, len(members))
	for name := range members {
		names = append(names, name)
	}
	sort.Strings(names)
	var buffer bytes.Buffer
	var checksums strings.Builder
	archive := zip.NewWriter(&buffer)
	for _, name := range names {
		if err := writePreviewMember(archive, meta.CreatedAt, name, members[name]); err != nil {
			return nil, err
		}
		fmt.Fprintf(&checksums, "%x  %s\n", sha256.Sum256(members[name]), name)
	}
	if err := writePreviewMember(archive, meta.CreatedAt, "checksums.sha256", []byte(checksums.String())); err != nil {
		return nil, err
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

const bundleReadme = `Partial archive from a Togavsu MyCase documents bundle.
The archive format identifier is togavsu-portable-data. It is not a claim that the source system is Togavsu.
The bundle is Togavsu's layout for MyCase document downloads, not a native MyCase format: each file is <MyCase case ID>/<file name>, and folders between them are not kept.
A canonical matter id is matters, a colon, and the MyCase ID. When the bundle carries MyCase's cases export as cases.csv at its root, a case's title is its Case/Matter Name and its practice_area is its Practice Area text, a source label. Other cases carry only the id. The client reference is withheld with reason source_client_unavailable, and no party is staged.
Each file has one version with the bundle member's exact bytes. The file id is doc- and the SHA-256 of its MyCase case ID and its path below the case folder, so the folder's own name does not change it; a file with no case is keyed by its whole path. No MyCase document id, version history, or save time is in the bundle; saved_at is when this archive was made. media_type follows the file extension.
Source system and dataset fields in manifest.json are caller-supplied claims and are not verified.
Completeness is partial. This archive does not post or approve domain records.
`

const filesBundleSchema = `{"type":"object","required":["id","name","current_version","matter"],"properties":{"id":{"type":"string","minLength":1},"name":{"type":"string","minLength":1},"current_version":{"type":"object"},"matter":{"type":"object"},"contact":{"type":"null"},"folder":{"type":"null"}},"additionalProperties":false}`

const fileVersionsBundleSchema = `{"type":"object","required":["id","file","number","media_type","size_bytes","sha256","saved_at","quarantined"],"properties":{"id":{"type":"string","minLength":1},"file":{"type":"object"},"number":{"type":"integer"},"media_type":{"type":"string"},"size_bytes":{"type":"integer"},"sha256":{"type":"string"},"saved_at":{"type":"string"},"quarantined":{"type":"boolean"}},"additionalProperties":false}`
