package portablemycase

import (
	"archive/zip"
	"context"
	"encoding/csv"
	"errors"
	"io"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	caseExportMember    = "cases.csv"
	caseFoldersMember   = "togavsu-case-folders.csv"
	myCaseBundleMembers = 1 << 16
	maxNativeCaseID     = 255
)

// CaseDocument is an original from one exported case folder. RelativePath is
// the path below that folder and remains stable when the top folder is renamed.
type CaseDocument struct {
	CaseID       string
	RelativePath string
	Body         []byte
}

type CaseRow struct {
	ID           string
	Title        string
	PracticeArea string
}

type CaseBundle struct {
	Cases     []CaseRow
	Documents []CaseDocument
	Unmatched int
}

// ReadCaseBundle reads an export ZIP with optional cases.csv and document
// folders named by MyCase case ID. A case-folder CSV can explicitly name IDs
// for folders exported under case titles. Nothing is extracted to disk.
func ReadCaseBundle(ctx context.Context, input io.ReaderAt, size, maxDecoded int64) (CaseBundle, error) {
	reader, err := zip.NewReader(input, size)
	if err != nil || len(reader.File) > myCaseBundleMembers {
		return CaseBundle{}, errors.New("invalid MyCase ZIP")
	}
	seen := make(map[string]bool, len(reader.File))
	var cases, list []byte
	type original struct {
		name string
		body []byte
	}
	var originals []original
	remaining := maxDecoded
	for _, member := range reader.File {
		if err := ctx.Err(); err != nil {
			return CaseBundle{}, err
		}
		name, directory := strings.CutSuffix(member.Name, "/")
		if !safeCasePath(name) || seen[name] || directory != member.Mode().IsDir() {
			return CaseBundle{}, errors.New("invalid or repeated MyCase ZIP path")
		}
		seen[name] = true
		if directory {
			if member.UncompressedSize64 != uint64(0) {
				return CaseBundle{}, errors.New("MyCase ZIP directory contains data")
			}
			continue
		}
		if !member.Mode().IsRegular() || remaining < int64(0) || member.UncompressedSize64 > uint64(remaining) {
			return CaseBundle{}, errors.New("invalid MyCase ZIP member or decoded size")
		}
		body, err := readCaseMember(member, remaining)
		if err != nil {
			return CaseBundle{}, err
		}
		remaining -= int64(len(body))
		switch name {
		case caseExportMember:
			cases = body
		case caseFoldersMember:
			list = body
		default:
			originals = append(originals, original{name, body})
		}
	}
	var bundle CaseBundle
	if cases != nil {
		bundle.Cases, err = readCaseRows(ctx, cases)
		if err != nil {
			return CaseBundle{}, err
		}
	}
	folders, err := caseFolderIDs(list)
	if err != nil {
		return CaseBundle{}, err
	}
	casesWithPath := make(map[[2]string]bool)
	for _, file := range originals {
		folder, relative, ok := strings.Cut(file.name, "/")
		caseID := folder
		if folders != nil {
			caseID = folders[folder]
		}
		if !ok || !validNativeCaseID(caseID) {
			bundle.Unmatched++
			continue
		}
		key := [2]string{caseID, relative}
		if casesWithPath[key] {
			return CaseBundle{}, errors.New("repeated MyCase document path")
		}
		casesWithPath[key] = true
		bundle.Documents = append(bundle.Documents, CaseDocument{caseID, relative, file.body})
	}
	return bundle, nil
}

func safeCasePath(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.HasPrefix(name, "../") &&
		!strings.HasPrefix(name, "/") && !strings.ContainsAny(name, "\\:") && path.Clean(name) == name &&
		utf8.ValidString(name) && !strings.ContainsFunc(name, unicode.IsControl)
}

func readCaseMember(member *zip.File, limit int64) ([]byte, error) {
	input, err := member.Open()
	if err != nil {
		return nil, err
	}
	defer input.Close()
	body, err := io.ReadAll(io.LimitReader(input, limit+1))
	if err != nil {
		return nil, err
	}
	if uint64(len(body)) != member.UncompressedSize64 {
		return nil, errors.New("incorrect MyCase ZIP member size")
	}
	return body, nil
}

func caseFolderIDs(body []byte) (map[string]string, error) {
	if body == nil {
		return nil, nil
	}
	reader := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(body), "\ufeff")))
	header, err := reader.Read()
	columns := []string{"MyCase ID", "Folder"}
	if err != nil || len(header) != len(columns) || header[0] != columns[0] || header[1] != columns[1] {
		return nil, errors.New("invalid MyCase case folder list")
	}
	out := make(map[string]string)
	for {
		row, err := reader.Read()
		if err == io.EOF {
			return out, nil
		}
		if err != nil || !validNativeCaseID(row[0]) ||
			!safeCasePath(row[1]) || strings.Contains(row[1], "/") || out[row[1]] != "" {
			return nil, errors.New("invalid MyCase case folder list")
		}
		out[row[1]] = row[0]
	}
}

func validNativeCaseID(id string) bool {
	return id != "" && len(id) <= maxNativeCaseID && id == strings.TrimSpace(id) &&
		utf8.ValidString(id) && !strings.ContainsFunc(id, unicode.IsControl)
}

func readCaseRows(ctx context.Context, body []byte) ([]CaseRow, error) {
	if !utf8.Valid(body) {
		return nil, errors.New("MyCase cases.csv must use UTF-8")
	}
	reader := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(body), "\ufeff")))
	headers, err := reader.Read()
	if err != nil {
		return nil, errors.New("invalid MyCase cases.csv")
	}
	idCol := slices.Index(headers, "MyCase ID")
	if idCol < 0 || slices.Contains(headers[idCol+1:], "MyCase ID") {
		return nil, errors.New("cases.csv must have one MyCase ID column")
	}
	titleCol := slices.Index(headers, "Case/Matter Name")
	areaCol := slices.Index(headers, "Practice Area")
	if (titleCol >= 0 && slices.Contains(headers[titleCol+1:], "Case/Matter Name")) ||
		(areaCol >= 0 && slices.Contains(headers[areaCol+1:], "Practice Area")) {
		return nil, errors.New("cases.csv repeats a matter column")
	}
	var out []CaseRow
	seen := make(map[string]bool)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		row, err := reader.Read()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, errors.New("invalid MyCase cases.csv row")
		}
		id := strings.TrimSpace(row[idCol])
		if !validNativeCaseID(id) || seen[id] || len(out) >= myCaseBundleMembers {
			return nil, errors.New("cases.csv contains a missing or repeated MyCase ID")
		}
		seen[id] = true
		c := CaseRow{ID: id}
		if titleCol >= 0 {
			c.Title = strings.TrimSpace(row[titleCol])
		}
		if areaCol >= 0 {
			c.PracticeArea = strings.TrimSpace(row[areaCol])
		}
		out = append(out, c)
	}
}
