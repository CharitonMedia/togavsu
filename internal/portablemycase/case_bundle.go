package portablemycase

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	caseExportMember    = "cases.csv"
	caseFoldersMember   = "togavsu-case-folders.csv"
	casePeopleMember    = "people.csv"
	caseCompaniesMember = "companies.csv"
	myCaseBundleMembers = 1 << 16
	maxNativeCaseID     = 1<<8 - 1 // Maximum case ID length in bytes.

)

// CaseDocument is an original from one exported case folder. RelativePath is
// the path below that folder and remains stable when the top folder is renamed.
type CaseDocument struct {
	CaseID       string
	RelativePath string
	Body         []byte
	// TitleFolder records a title-based match so a saved exact case ID can win.
	TitleFolder string
	// AlternatePath separates two members resolving to the same case path.
	AlternatePath string
}

type CaseRow struct {
	ID           string
	Title        string
	PracticeArea string
	// BillingType is nil when the export has no Billing Type column.
	BillingType *string
	// OpenDate is the native Open Date cell, kept only when the cell already
	// is the YYYY-MM-DD date the normal matter input accepts.
	OpenDate string
	// OpenDateRejected keeps a nonempty Open Date cell that is not that
	// date, so the import reports the cell per case instead of silently
	// dropping it and creating a matter with the import date. An absent
	// cell leaves both fields empty.
	OpenDateRejected string
	// Closed is set only when the Case Closed cell verifies as TRUE in any
	// letter case. An empty or FALSE cell leaves it false, and so does a
	// cell the reader could not verify.
	Closed bool
	// ClosedRejected keeps a nonempty Case Closed cell that is neither TRUE
	// nor FALSE, so the import reports the cell per case instead of guessing
	// the case's lifecycle. An absent or verified cell leaves it empty.
	ClosedRejected string
	// ClosedDate keeps a nonempty Closed Date cell only when the cell
	// already is the YYYY-MM-DD date the reader verifies.
	ClosedDate string
	// ClosedDateRejected keeps a nonempty Closed Date cell that is not that
	// date, so the import reports the cell per case instead of silently
	// dropping it. An absent cell leaves both fields empty.
	ClosedDateRejected string
}

type CaseBundle struct {
	Cases               []CaseRow
	Documents           []CaseDocument
	UnassignedDocuments []CaseDocument
	Unmatched           int
	ClientLinks         map[string][]CaseClient
	InvalidClientLinks  bool
}

type CaseClient struct {
	SourceID, First, Middle, Last, Company string
}

// ReadCaseBundle reads an export ZIP with optional cases.csv. It recognizes
// case ID folders, unique case titles, and the saved MyCase backup's Cases tree.
// An explicit case-folder map takes precedence. Nothing is extracted to disk.
func ReadCaseBundle(ctx context.Context, input io.ReaderAt, size, maxDecoded int64) (CaseBundle, error) {
	if err := ctx.Err(); err != nil {
		return CaseBundle{}, err
	}
	reader, err := zip.NewReader(input, size)
	if err != nil || len(reader.File) > myCaseBundleMembers {
		return CaseBundle{}, errors.New("invalid MyCase ZIP")
	}
	seen := make(map[string]bool, len(reader.File))
	var cases, list, people, companies []byte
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
		metadata := name == caseExportMember || name == caseFoldersMember || name == casePeopleMember || name == caseCompaniesMember
		if !safeCasePath(name) || (seen[name] && (directory || metadata)) || directory != member.Mode().IsDir() {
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
		case casePeopleMember:
			people = body
		case caseCompaniesMember:
			companies = body
		default:
			originals = append(originals, original{name, body})
		}
	}
	var bundle CaseBundle
	bundle.ClientLinks = make(map[string][]CaseClient)
	peopleOK := readCaseClients(ctx, people, false, bundle.ClientLinks)
	companiesOK := readCaseClients(ctx, companies, true, bundle.ClientLinks)
	bundle.InvalidClientLinks = !peopleOK || !companiesOK
	if cases != nil {
		bundle.Cases, err = readCaseRows(ctx, cases)
		if err != nil {
			return CaseBundle{}, err
		}
	}
	folders, err := caseFolderIDs(ctx, list)
	if err != nil {
		return CaseBundle{}, err
	}
	titles := make(map[string]string)
	ids := make(map[string]bool)
	for _, c := range bundle.Cases {
		ids[c.ID] = true
		title := caseFolderTitle(c.Title)
		if title == "" {
			continue
		}
		if _, repeated := titles[title]; repeated {
			titles[title] = ""
		} else {
			titles[title] = c.ID
		}
	}
	slices.SortFunc(originals, func(left, right original) int {
		if order := strings.Compare(left.name, right.name); order != int(0) {
			return order
		}
		return bytes.Compare(left.body, right.body)
	})
	casePaths := make(map[[2]string]bool)
	memberOccurrences := make(map[string]int)
	for _, file := range originals {
		occurrence := memberOccurrences[file.name]
		memberOccurrences[file.name]++
		if strings.HasPrefix(file.name, "Mycase-docs-backup/Firm Documents/") {
			document := CaseDocument{RelativePath: strings.TrimPrefix(file.name, "Mycase-docs-backup/"), Body: file.body}
			if occurrence > 0 {
				document.AlternatePath = strconv.Itoa(occurrence)
			}
			bundle.UnassignedDocuments = append(bundle.UnassignedDocuments, document)
			continue
		}
		member, savedBackup := strings.CutPrefix(file.name, "Mycase-docs-backup/Cases/")
		if !savedBackup {
			member, _ = strings.CutPrefix(file.name, "Cases/")
		}
		folder, relative, ok := strings.Cut(member, "/")
		if savedBackup || (member != file.name && alphabeticCaseBucket(folder) && !ids[folder] && titles[caseFolderTitle(folder)] == "" && folders[folder] == "") {
			folder, relative, ok = strings.Cut(relative, "/")
		}
		caseID := folder
		var titleFolder string
		if mapped, listed := folders[folder]; listed {
			caseID = mapped
		} else if !ids[folder] {
			if mapped, known := titles[caseFolderTitle(folder)]; known {
				caseID = mapped
				titleFolder = folder
			}
		}
		if !ok || !validNativeCaseID(caseID) {
			bundle.Unmatched++
			document := CaseDocument{RelativePath: file.name, Body: file.body}
			if occurrence > 0 {
				document.AlternatePath = strconv.Itoa(occurrence)
			}
			bundle.UnassignedDocuments = append(bundle.UnassignedDocuments, document)
			continue
		}
		key := [2]string{caseID, relative}
		document := CaseDocument{CaseID: caseID, RelativePath: relative, Body: file.body, TitleFolder: titleFolder}
		if casePaths[key] {
			document.AlternatePath = file.name
			if occurrence > 0 {
				document.AlternatePath += "\x00" + strconv.Itoa(occurrence)
			}
		}
		casePaths[key] = true
		bundle.Documents = append(bundle.Documents, document)
	}
	return bundle, nil
}

func caseFolderTitle(value string) string {
	return strings.ToLower(strings.Join(strings.Fields(value), " "))
}

func alphabeticCaseBucket(value string) bool {
	const letterWidth = 1 << 0
	if len(value) != letterWidth {
		return false
	}
	return (value[0] >= 'A' && value[0] <= 'Z') || (value[0] >= 'a' && value[0] <= 'z')
}

// MyCase exports can repeat Case Link IDs. Read both instance and custom case
// links. A billing-only link does not establish a client relationship.
func readCaseClients(ctx context.Context, body []byte, companies bool, links map[string][]CaseClient) bool {
	if body == nil {
		return true
	}
	if err := checkCaseCSVRecords(ctx, body); err != nil || !utf8.Valid(body) {
		return false
	}
	reader := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(body, []byte(utf8BOM))))
	header, err := reader.Read()
	if err != nil {
		return false
	}
	id := slices.Index(header, "MyCase ID")
	if id < int(0) || slices.Contains(header[id+1:], "MyCase ID") {
		return false
	}
	var columns []int
	for i, name := range header {
		if name == "Case Link IDs" {
			columns = append(columns, i)
		}
	}
	if len(columns) == 0 {
		return true
	}
	first, middle, last, company := slices.Index(header, "First Name"), slices.Index(header, "Middle Name"), slices.Index(header, "Last Name"), slices.Index(header, "Company")
	valid := true
	identities := make(map[string]CaseClient)
	conflicts := make(map[string]bool)
	for {
		if ctx.Err() != nil {
			return false
		}
		row, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil || !validNativeCaseID(row[id]) {
			valid = false
			continue
		}
		cell := func(column int) string {
			if column < int(0) {
				return ""
			}
			return strings.TrimSpace(row[column])
		}
		client := CaseClient{SourceID: areaContacts + ":" + row[id], First: cell(first), Middle: cell(middle), Last: cell(last)}
		if companies {
			client = CaseClient{SourceID: areaCompanies + ":" + row[id], Company: cell(company)}
		}
		if first, found := identities[client.SourceID]; found && first != client {
			conflicts[client.SourceID] = true
			valid = false
			continue
		}
		identities[client.SourceID] = client
		seen := make(map[string]bool)
		for _, column := range columns {
			for token := range strings.SplitSeq(row[column], ",") {
				caseID := strings.TrimSpace(token)
				if validNativeCaseID(caseID) && !seen[caseID] {
					links[caseID] = append(links[caseID], client)
					seen[caseID] = true
				}
			}
		}
	}
	if len(conflicts) > int(0) {
		for caseID, clients := range links {
			links[caseID] = slices.DeleteFunc(clients, func(client CaseClient) bool { return conflicts[client.SourceID] })
			if len(links[caseID]) == 0 {
				delete(links, caseID)
			}
		}
	}
	return valid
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

func caseFolderIDs(ctx context.Context, body []byte) (map[string]string, error) {
	if body == nil {
		return nil, nil
	}
	if err := checkCaseCSVRecords(ctx, body); err != nil {
		return nil, err
	}
	reader := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(body, []byte("\ufeff"))))
	header, err := reader.Read()
	if err != nil || !slices.Equal(header, []string{"MyCase ID", "Folder"}) {
		return nil, errors.New("invalid MyCase case folder list")
	}
	out := make(map[string]string)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		row, err := reader.Read()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, errors.New("invalid MyCase case folder list")
		}
		if len(out) >= myCaseBundleMembers {
			return nil, errors.New("MyCase case folder list exceeds row limit")
		}
		// The header is fixed at two columns, so Folder is the row's last field.
		id, folder := row[0], row[len(row)-1]
		if !validNativeCaseID(id) || !safeCasePath(folder) || strings.Contains(folder, "/") || out[folder] != "" {
			return nil, errors.New("invalid MyCase case folder list")
		}
		out[folder] = id
	}
}

func validNativeCaseID(id string) bool {
	return id != "" && len(id) <= maxNativeCaseID && id == strings.TrimSpace(id) &&
		utf8.ValidString(id) && !strings.ContainsFunc(id, unicode.IsControl)
}

func checkCaseCSVRecords(ctx context.Context, body []byte) error {
	reader := &csvRecordReader{ctx: ctx, input: bytes.NewReader(bytes.TrimPrefix(body, []byte(utf8BOM)))}
	_, err := io.Copy(io.Discard, reader)
	return err
}

func readCaseRows(ctx context.Context, body []byte) ([]CaseRow, error) {
	if err := checkCaseCSVRecords(ctx, body); err != nil {
		return nil, err
	}
	if !utf8.Valid(body) {
		return nil, errors.New("MyCase cases.csv must use UTF-8")
	}
	reader := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(body, []byte("\ufeff"))))
	headers, err := reader.Read()
	if err != nil {
		return nil, errors.New("invalid MyCase cases.csv")
	}
	idCol := slices.Index(headers, "MyCase ID")
	if idCol < int(0) || slices.Contains(headers[idCol+1:], "MyCase ID") {
		return nil, errors.New("cases.csv must have one MyCase ID column")
	}
	titleCol := slices.Index(headers, "Case/Matter Name")
	areaCol := slices.Index(headers, "Practice Area")
	openDateCol := slices.Index(headers, "Open Date")
	closedCol := slices.Index(headers, "Case Closed")
	closedDateCol := slices.Index(headers, "Closed Date")
	billingCol := slices.Index(headers, "Billing Type")
	if (titleCol >= int(0) && slices.Contains(headers[titleCol+1:], "Case/Matter Name")) ||
		(areaCol >= int(0) && slices.Contains(headers[areaCol+1:], "Practice Area")) ||
		(openDateCol >= int(0) && slices.Contains(headers[openDateCol+1:], "Open Date")) ||
		(closedCol >= int(0) && slices.Contains(headers[closedCol+1:], "Case Closed")) ||
		(closedDateCol >= int(0) && slices.Contains(headers[closedDateCol+1:], "Closed Date")) ||
		(billingCol >= int(0) && slices.Contains(headers[billingCol+1:], "Billing Type")) {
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
		// The ID is used exactly as written; a padded or spaced ID fails
		// validation instead of being silently repaired.
		id := row[idCol]
		if !validNativeCaseID(id) || seen[id] || len(out) >= myCaseBundleMembers {
			return nil, errors.New("cases.csv contains a missing or repeated MyCase ID")
		}
		seen[id] = true
		c := CaseRow{ID: id}
		if titleCol >= int(0) {
			c.Title = strings.TrimSpace(row[titleCol])
		}
		if areaCol >= int(0) {
			c.PracticeArea = strings.TrimSpace(row[areaCol])
		}
		if billingCol >= int(0) {
			cell := strings.TrimSpace(row[billingCol])
			c.BillingType = &cell
		}
		if openDateCol >= int(0) {
			// The Open Date header is verified but the value encoding is not.
			// Keep the cell only when it already is the YYYY-MM-DD date the
			// normal matter input accepts; keep a rejected nonempty cell
			// separately so the import can report it. Never reformat or guess
			// another form.
			if opened := strings.TrimSpace(row[openDateCol]); opened != "" {
				if _, err := time.Parse("2006-01-02", opened); err == nil {
					c.OpenDate = opened
				} else {
					c.OpenDateRejected = opened
				}
			}
		}
		if closedCol >= int(0) {
			cell := strings.TrimSpace(row[closedCol])
			c.Closed = strings.EqualFold(cell, "true")
			if cell != "" && !c.Closed && !strings.EqualFold(cell, "false") {
				c.ClosedRejected = cell
			}
		}
		if closedDateCol >= int(0) {
			// The Closed Date cell follows the Open Date rule: keep a plain
			// YYYY-MM-DD date, keep a rejected nonempty cell separately, and
			// never reformat or guess another form.
			if closed := strings.TrimSpace(row[closedDateCol]); closed != "" {
				if _, err := time.Parse("2006-01-02", closed); err == nil {
					c.ClosedDate = closed
				} else {
					c.ClosedDateRejected = closed
				}
			}
		}
		out = append(out, c)
	}
}
