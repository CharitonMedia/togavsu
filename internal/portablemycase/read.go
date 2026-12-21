package portablemycase

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	completenessPartial = "partial"
	utf8BOM             = "\uFEFF"

	areaContacts        = "contacts"
	areaMatters         = "matters"
	areaCompanies       = "companies"
	areaDocuments       = "documents"
	areaAccountActivity = "account_activity"
	areaTrustActivity   = "trust_activity"

	kindMalformed       = "malformed"
	kindMissing         = "missing"
	kindUnsupported     = "unsupported"
	kindNoHeader        = "no_header"
	kindHeaderBlank     = "header_blank"
	kindHeaderNotUTF8   = "header_not_utf8"
	kindHeaderAmbiguous = "header_ambiguous"
	kindHeaderRepeated  = "header_repeated"
	kindIDColumnMissing = "id_column_missing"
	kindIDMissing       = "id_missing"
	kindIDRepeated      = "id_repeated"
	kindUnsupportedCol  = "column_unsupported"
	kindUnresolvedCol   = "column_unresolved"
	kindRelationship    = "relationship_unresolved"
	kindCellNotUTF8     = "cell_not_utf8"
	kindRowWidth        = "row_width"
	kindParseStopped    = "parse_stopped"
	kindFormulaPrefix   = "formula_prefix"
	kindMemberUnknown   = "member_unrecognized"
	kindMemberNotCSV    = "member_not_csv"
	kindAreaAbsent      = "area_absent"
	kindBytesAbsent     = "bytes_absent"
	kindLedgerUnposted  = "ledger_not_posted"
	kindScopeUnknown    = "scope_unknown"
	kindBackupExcludes  = "backup_excludes_bytes"
	kindWritesNone      = "writes_none"

	fieldSourceID   = "source_id"
	fieldGivenName  = "given_name"
	fieldMiddleName = "middle_name"
	fieldFamilyName = "family_name"
	fieldWorkPhone  = "work_phone"
	fieldHomePhone  = "home_phone"
	fieldMobile     = "mobile_phone"
	fieldArchived   = "archived"
	fieldName       = "name"
)

// Safety ceilings for one read. The shifts and the product are fixed
// calculations, not firm settings.
var (
	maxMemberBytes int64 = 32 << 20
	maxRows              = 100 * 1000
	maxMembers           = 1 << 7
	// maxRetained bounds mapped rows, unresolved cells, and diagnostics
	// together. A per-member cap does not. maxDecoded bounds the bytes
	// decoded across every member.
	maxRetained       = 1 << 20
	maxDecoded  int64 = 64 << 20
	one               = len([1]struct{}{})
)

var (
	errMemberTooLarge = errors.New("mycase export member exceeds size limit")
	errTooManyRows    = errors.New("mycase export member exceeds row limit")
	errUnreadable     = errors.New("mycase backup member unreadable")
	errRetainedLimit  = errors.New("mycase export exceeds retained result limit")
	errDecodedLimit   = errors.New("mycase export exceeds decoded input limit")
)

// Finding is one diagnostic. Kind is a reason code. Area is a known area
// code. Field is a recognized field name. Row and Column are positions. The raw header, member name, and cell
// value are not included.
type Finding struct {
	Kind   string `json:"kind"`
	Area   string `json:"area,omitempty"`
	Field  string `json:"field,omitempty"`
	Row    int    `json:"row,omitempty"`
	Column int    `json:"column,omitempty"`
}

// Unresolved records where a cell was left unmapped. The raw cell is not kept.
type Unresolved struct {
	Area   string `json:"area"`
	Row    int    `json:"row"`
	Column int    `json:"column"`
	Reason string `json:"reason"`
}

// Contact is a person row with a unique MyCase ID. Empty strings are source
// text. A nil field was not a single mapped column.
type Contact struct {
	SourceID    string  `json:"source_id"`
	GivenName   *string `json:"given_name,omitempty"`
	MiddleName  *string `json:"middle_name,omitempty"`
	FamilyName  *string `json:"family_name,omitempty"`
	WorkPhone   *string `json:"work_phone,omitempty"`
	HomePhone   *string `json:"home_phone,omitempty"`
	MobilePhone *string `json:"mobile_phone,omitempty"`
	Archived    *string `json:"archived,omitempty"`
	Row         int     `json:"row"`

	archivedUnmapped bool
	phonesUnmapped   bool
}

// Company is a company row with a unique MyCase ID.
type Company struct {
	SourceID string  `json:"source_id"`
	Name     *string `json:"name,omitempty"`
	Archived *string `json:"archived,omitempty"`
	Row      int     `json:"row"`

	archivedUnmapped bool
	phonesUnmapped   bool
}

// Matter is a case row with a unique MyCase ID. No other case column is mapped.
type Matter struct {
	SourceID string `json:"source_id"`
	Row      int    `json:"row"`
}

// Result is a partial reading. It is not a domain write.
type Result struct {
	Completeness string       `json:"completeness"`
	Contacts     []Contact    `json:"contacts"`
	Matters      []Matter     `json:"matters"`
	Companies    []Company    `json:"companies"`
	Unresolved   []Unresolved `json:"unresolved"`
	Findings     []Finding    `json:"findings"`
}

type areaKind string

const (
	kindPeople   areaKind = "people"
	kindCompany  areaKind = "company"
	kindCase     areaKind = "case"
	kindDocument areaKind = "document"
	kindLedger   areaKind = "ledger"
	kindPlain    areaKind = "plain"
)

type memberSpec struct {
	area string
	kind areaKind
}

// KnownArea reports whether the backup reader recognizes the source area.
func KnownArea(area string) bool {
	for _, member := range backupMembers {
		if member.spec.area == area {
			return true
		}
	}
	return false
}

// ReviewDiagnostic maps source diagnostics to fixed review messages.
func ReviewDiagnostic(kind, field string) string {
	if kind == kindCellNotUTF8 && field == fieldSourceID {
		return "native_identity_invalid"
	}
	switch kind {
	case kindNoHeader, kindMalformed, kindRowWidth, kindParseStopped, kindHeaderNotUTF8, kindMemberNotCSV:
		return "unreadable_csv"
	case kindAreaAbsent:
		return "native_area_absent"
	case kindFormulaPrefix:
		return "native_formula_prefix"
	case kindIDColumnMissing:
		return "native_identity_column_missing"
	case kindIDMissing, gapUnusable:
		return "native_identity_missing"
	case kindIDRepeated, gapCollision:
		return "native_identity_duplicate"
	case gapMalformed:
		return "native_identity_invalid"
	case gapTitle, gapClient, gapParty, kindBytesAbsent, kindLedgerUnposted, kindMemberUnknown:
		return kind
	default:
		return ""
	}
}

type columnMode int

const (
	modeMap columnMode = iota
	modeUnresolved
	modeRelationship
)

type headerField struct {
	field string
	mode  columnMode
}

type plannedColumn struct {
	column int
	field  headerField
	reason string
	mapped bool
}

// backupMembers are the article's areas plus the native people.csv name for
// the contacts area. Keys are normalized stems.
var backupMembers = []struct {
	key  string
	spec memberSpec
}{
	{key: "account activity", spec: memberSpec{area: areaAccountActivity, kind: kindLedger}},
	{key: "appointments", spec: memberSpec{area: "appointments", kind: kindPlain}},
	{key: "cases", spec: memberSpec{area: areaMatters, kind: kindCase}},
	{key: "clients", spec: memberSpec{area: areaContacts, kind: kindPeople}},
	{key: "people", spec: memberSpec{area: areaContacts, kind: kindPeople}},
	{key: "companies", spec: memberSpec{area: areaCompanies, kind: kindCompany}},
	{key: "documents", spec: memberSpec{area: areaDocuments, kind: kindDocument}},
	{key: "emails", spec: memberSpec{area: "emails", kind: kindPlain}},
	{key: "expenses", spec: memberSpec{area: "expenses", kind: kindPlain}},
	{key: "flat fees", spec: memberSpec{area: "flat_fees", kind: kindPlain}},
	{key: "invoice discounts", spec: memberSpec{area: "invoice_discounts", kind: kindPlain}},
	{key: "invoices", spec: memberSpec{area: "invoices", kind: kindPlain}},
	{key: "locations", spec: memberSpec{area: "locations", kind: kindPlain}},
	{key: "messages", spec: memberSpec{area: "messages", kind: kindPlain}},
	{key: "tasks", spec: memberSpec{area: "tasks", kind: kindPlain}},
	{key: "text messages", spec: memberSpec{area: "text_messages", kind: kindPlain}},
	{key: "time entries", spec: memberSpec{area: "time_entries", kind: kindPlain}},
	{key: "trust activity", spec: memberSpec{area: areaTrustActivity, kind: kindLedger}},
}

var membersByKey = func() map[string]memberSpec {
	out := make(map[string]memberSpec, len(backupMembers))
	for _, member := range backupMembers {
		out[member.key] = member.spec
	}
	return out
}()

var peopleFields = map[string]headerField{
	"MyCase ID":    {field: fieldSourceID, mode: modeMap},
	"First Name":   {field: fieldGivenName, mode: modeMap},
	"Middle Name":  {field: fieldMiddleName, mode: modeMap},
	"Last Name":    {field: fieldFamilyName, mode: modeMap},
	"Company":      {field: "company", mode: modeRelationship},
	"Phone":        {field: fieldWorkPhone, mode: modeUnresolved},
	"Work Phone":   {field: fieldWorkPhone, mode: modeMap},
	"Home Phone":   {field: fieldHomePhone, mode: modeMap},
	"Mobile Phone": {field: fieldMobile, mode: modeMap},
	"Archived":     {field: fieldArchived, mode: modeMap},
}

var companyFields = map[string]headerField{
	"MyCase ID":    {field: fieldSourceID, mode: modeMap},
	"Company":      {field: fieldName, mode: modeMap},
	"Archived":     {field: fieldArchived, mode: modeMap},
	"Phone":        {field: fieldWorkPhone, mode: modeUnresolved},
	"Work Phone":   {field: fieldWorkPhone, mode: modeUnresolved},
	"Home Phone":   {field: fieldHomePhone, mode: modeUnresolved},
	"Mobile Phone": {field: fieldMobile, mode: modeUnresolved},
}

var caseFields = map[string]headerField{
	"MyCase ID":            {field: fieldSourceID, mode: modeMap},
	"Open Date":            {field: "open_date", mode: modeUnresolved},
	"Practice Area":        {field: "practice_area", mode: modeUnresolved},
	"Lead Attorney":        {field: "lead_attorney", mode: modeRelationship},
	"Originating Attorney": {field: "originating_attorney", mode: modeRelationship},
}

// ReadContactsExport reads the Settings → Import/Export → Contacts CSV.
func ReadContactsExport(ctx context.Context, input io.Reader) (Result, error) {
	return readSingleCSV(ctx, input, memberSpec{area: areaContacts, kind: kindPeople})
}

// ReadCasesExport reads the Settings → Import/Export → Cases CSV.
func ReadCasesExport(ctx context.Context, input io.Reader) (Result, error) {
	return readSingleCSV(ctx, input, memberSpec{area: areaMatters, kind: kindCase})
}

// ReadBackup reads a full-backup ZIP of CSV areas.
func ReadBackup(ctx context.Context, input io.ReaderAt, size int64) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	archive, err := zip.NewReader(input, size)
	if err != nil {
		return Result{}, fmt.Errorf("open mycase backup: %w", err)
	}
	if len(archive.File) > maxMembers {
		return Result{}, fmt.Errorf("mycase backup exceeds member limit")
	}
	files, err := backupFiles(ctx, archive)
	if err != nil {
		return Result{}, err
	}
	result := newResult()
	var decoded int64
	present := make(map[string]bool)
	for index := range files {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		member := files[index]
		spec, recognized, csvFile := classifyMember(member.Name)
		position := index + 1
		if !recognized {
			if err := addFinding(ctx, &result, Finding{Kind: kindMemberUnknown, Column: position}); err != nil {
				return Result{}, err
			}
			continue
		}
		present[spec.area] = true
		if !csvFile {
			if err := addFinding(ctx, &result, Finding{Kind: kindMemberNotCSV, Area: spec.area, Column: position}); err != nil {
				return Result{}, err
			}
			continue
		}
		body, err := member.Open()
		if err != nil {
			return Result{}, errUnreadable
		}
		readErr := readArea(ctx, &result, spec, body, &decoded)
		closeErr := body.Close()
		if readErr != nil {
			return Result{}, readErr
		}
		if closeErr != nil {
			return Result{}, errUnreadable
		}
		if spec.kind == kindDocument || spec.kind == kindLedger {
			kind := kindBytesAbsent
			if spec.kind == kindLedger {
				kind = kindLedgerUnposted
			}
			if err := addFinding(ctx, &result, Finding{Kind: kind, Area: spec.area}); err != nil {
				return Result{}, err
			}
		}
	}
	var trailing []Finding
	for _, area := range documentedAreas() {
		if !present[area] {
			trailing = append(trailing, Finding{Kind: kindAreaAbsent, Area: area})
		}
	}
	trailing = append(trailing, backupCoverageFindings()...)
	if err := addFindings(ctx, &result, trailing); err != nil {
		return Result{}, err
	}
	sortResult(&result)
	return result, nil
}

func backupFiles(ctx context.Context, archive *zip.Reader) ([]*zip.File, error) {
	files := make([]*zip.File, 0, len(archive.File))
	seenPath := make(map[string]struct{}, len(archive.File))
	seenArea := make(map[string]struct{})
	for _, member := range archive.File {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := member.Name
		if strings.HasSuffix(name, "/") && member.FileInfo().IsDir() {
			continue
		}
		if !safeMemberName(name) || !member.Mode().IsRegular() {
			return nil, errors.New("invalid mycase backup member")
		}
		if _, exists := seenPath[name]; exists {
			return nil, errors.New("duplicate mycase backup member")
		}
		seenPath[name] = struct{}{}
		spec, recognized, _ := classifyMember(name)
		if recognized {
			if _, exists := seenArea[spec.area]; exists {
				return nil, fmt.Errorf("duplicate mycase backup area %s", spec.area)
			}
			seenArea[spec.area] = struct{}{}
		}
		files = append(files, member)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	return files, nil
}

func readSingleCSV(ctx context.Context, input io.Reader, spec memberSpec) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	result := newResult()
	var decoded int64
	if err := readArea(ctx, &result, spec, input, &decoded); err != nil {
		return Result{}, err
	}
	if err := addFindings(ctx, &result, []Finding{{Kind: kindScopeUnknown}, {Kind: kindWritesNone}}); err != nil {
		return Result{}, err
	}
	sortResult(&result)
	return result, nil
}

func newResult() Result {
	return Result{Completeness: completenessPartial}
}

func readArea(ctx context.Context, result *Result, spec memberSpec, input io.Reader, decoded *int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	limited := &byteCap{r: input, max: maxMemberBytes, decoded: decoded, decodedMax: maxDecoded}
	buffered := bufio.NewReader(limited)
	prefix, err := buffered.Peek(len(utf8BOM))
	if errors.Is(err, errDecodedLimit) || errors.Is(err, errMemberTooLarge) {
		return err
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return errUnreadable
	}
	if bytes.Equal(prefix, []byte(utf8BOM)) {
		if _, err := buffered.Discard(len(utf8BOM)); err != nil && !errors.Is(err, io.EOF) {
			if errors.Is(err, errDecodedLimit) || errors.Is(err, errMemberTooLarge) {
				return err
			}
			return errUnreadable
		}
	}
	bounded := &csvRecordReader{ctx: ctx, input: buffered}
	reader := csv.NewReader(bounded)
	reader.ReuseRecord = true
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if hard, ok := hardRead(err); ok {
		return hard
	}
	if errors.Is(err, io.EOF) {
		if fault := limited.consume(); fault != nil {
			return fault
		}
		if err := verifyMember(ctx, bounded); err != nil {
			return err
		}
		return addFinding(ctx, result, Finding{Kind: kindNoHeader, Area: spec.area})
	}
	if err != nil {
		if fault := limited.consume(); fault != nil {
			return fault
		}
		if err := verifyMember(ctx, bounded); err != nil {
			return err
		}
		return addFinding(ctx, result, Finding{Kind: kindMalformed, Area: spec.area})
	}
	columns, err := planColumns(ctx, result, spec, header)
	if err != nil {
		return err
	}
	reader.FieldsPerRecord = len(header)
	contactFrom := len(result.Contacts)
	companyFrom := len(result.Companies)
	matterFrom := len(result.Matters)
	var rowNumber int
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		raw, err := reader.Read()
		if errors.Is(err, io.EOF) {
			if fault := limited.consume(); fault != nil {
				return fault
			}
			break
		}
		if hard, ok := hardRead(err); ok {
			return hard
		}
		rowNumber++
		if rowNumber > maxRows {
			return fmt.Errorf("%w", errTooManyRows)
		}
		if err != nil {
			if fault := limited.consume(); fault != nil {
				return fault
			}
			kind := kindParseStopped
			if errors.Is(err, csv.ErrFieldCount) {
				kind = kindRowWidth
			}
			if err := addFinding(ctx, result, Finding{Kind: kind, Area: spec.area, Row: rowNumber}); err != nil {
				return err
			}
			if kind == kindParseStopped {
				if err := verifyMember(ctx, bounded); err != nil {
					return err
				}
				break
			}
			continue
		}
		if err := applyRow(ctx, result, spec, rowNumber, columns, raw); err != nil {
			return err
		}
	}
	if fault := limited.consume(); fault != nil {
		return fault
	}
	return finishIDs(ctx, result, spec.kind, contactFrom, companyFrom, matterFrom)
}

func finishIDs(ctx context.Context, result *Result, kind areaKind, contactFrom, companyFrom, matterFrom int) error {
	switch kind {
	case kindPeople:
		rows, findings := uniqueContacts(result.Contacts[contactFrom:])
		result.Contacts = append(result.Contacts[:contactFrom], rows...)
		return addFindings(ctx, result, findings)
	case kindCompany:
		rows, findings := uniqueCompanies(result.Companies[companyFrom:])
		result.Companies = append(result.Companies[:companyFrom], rows...)
		return addFindings(ctx, result, findings)
	case kindCase:
		rows, findings := uniqueMatters(result.Matters[matterFrom:])
		result.Matters = append(result.Matters[:matterFrom], rows...)
		return addFindings(ctx, result, findings)
	default:
		return nil
	}
}

func hardRead(err error) (error, bool) {
	if err == nil || errors.Is(err, io.EOF) {
		return nil, false
	}
	if errors.Is(err, errDecodedLimit) || errors.Is(err, errMemberTooLarge) ||
		errors.Is(err, errCSVRecordSize) || errors.Is(err, errCSVFieldCount) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err, true
	}
	if errors.Is(err, zip.ErrChecksum) || errors.Is(err, zip.ErrFormat) || errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("%w: %w", errUnreadable, err), true
	}
	if csvSyntax(err) {
		return nil, false
	}
	return errUnreadable, true
}

func csvSyntax(err error) bool {
	var parse *csv.ParseError
	if !errors.As(err, &parse) || parse == nil {
		return false
	}
	switch {
	case errors.Is(parse.Err, csv.ErrFieldCount), errors.Is(parse.Err, csv.ErrBareQuote), errors.Is(parse.Err, csv.ErrQuote):
		return !errors.Is(parse.Err, zip.ErrChecksum) && !errors.Is(parse.Err, zip.ErrFormat) && !errors.Is(parse.Err, io.ErrUnexpectedEOF)
	default:
		return false
	}
}

func verifyMember(ctx context.Context, r io.Reader) error {
	var scratch [1 << 12]byte
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		_, err := r.Read(scratch[:])
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			if hard, ok := hardRead(err); ok {
				return hard
			}
			return errUnreadable
		}
	}
}

func addFinding(ctx context.Context, result *Result, finding Finding) error {
	if err := reserve(ctx, result, one); err != nil {
		return err
	}
	result.Findings = append(result.Findings, finding)
	return nil
}

func addFindings(ctx context.Context, result *Result, findings []Finding) error {
	for _, finding := range findings {
		if err := addFinding(ctx, result, finding); err != nil {
			return err
		}
	}
	return nil
}

func addUnresolved(ctx context.Context, result *Result, item Unresolved) error {
	if err := reserve(ctx, result, one); err != nil {
		return err
	}
	result.Unresolved = append(result.Unresolved, item)
	return nil
}

func reserve(ctx context.Context, result *Result, extra int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if retained(result)+extra > maxRetained {
		return errRetainedLimit
	}
	return nil
}

func retained(result *Result) int {
	return len(result.Contacts) + len(result.Companies) + len(result.Matters) + len(result.Unresolved) + len(result.Findings)
}

func backupCoverageFindings() []Finding {
	return []Finding{
		{Kind: kindScopeUnknown},
		{Kind: kindBackupExcludes},
		{Kind: kindWritesNone},
	}
}

func documentedAreas() []string {
	seen := make(map[string]struct{})
	var areas []string
	for _, member := range backupMembers {
		if _, exists := seen[member.spec.area]; exists {
			continue
		}
		seen[member.spec.area] = struct{}{}
		areas = append(areas, member.spec.area)
	}
	return areas
}

func classifyMember(name string) (memberSpec, bool, bool) {
	extension := path.Ext(name)
	stem := name
	if extension != "" {
		stem = strings.TrimSuffix(name, extension)
	}
	spec, recognized := membersByKey[memberKey(stem)]
	return spec, recognized, strings.EqualFold(extension, ".csv")
}

func memberKey(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	name = strings.NewReplacer("_", " ", "-", " ").Replace(name)
	return strings.Join(strings.Fields(name), " ")
}

func safeMemberName(name string) bool {
	if name == "" || path.Base(name) != name || name == "." || name == ".." {
		return false
	}
	if strings.Contains(name, "\x00") || strings.ContainsAny(name, `/\`) {
		return false
	}
	return utf8.ValidString(name)
}

func mappedHeaderBudget(known map[string]headerField) int {
	var spare int
	for _, field := range known {
		if field.mode == modeMap {
			spare++
		}
	}
	return spare
}

func fieldsFor(kind areaKind) map[string]headerField {
	switch kind {
	case kindPeople:
		return peopleFields
	case kindCompany:
		return companyFields
	case kindCase:
		return caseFields
	default:
		return nil
	}
}

const phoneLabelQualifier = `(work|office|home|business|company|contact|personal|day|daytime|evening|main|primary|secondary|alternate|alternative|other|preferred|direct|numbers?|nos?|extensions?|exts?|mobiles?|cells?|cellular|fax(es)?)`

var phoneLabel = regexp.MustCompile(`^` + phoneLabelQualifier + `*(phones?|telephones?|tels?|mobiles?|cells?|cellular|fax(es)?)` + phoneLabelQualifier + `*$`)
var archiveLabel = regexp.MustCompile(`^(is|was|contact|company|record|date)*(archive|archived|archival)(status|state|flag|indicator|date|yn|yesno|truefalse|boolean)?$`)

func unresolvedContactHeader(key string) (headerField, bool) {
	words := strings.FieldsFunc(key, func(r rune) bool { return !unicode.IsLetter(r) })
	label := strings.Join(words, "")
	if archiveLabel.MatchString(label) {
		return headerField{field: fieldArchived, mode: modeUnresolved}, true
	}
	for _, word := range words {
		// A standalone archive term can be followed by arbitrary value hints.
		if word == "archive" || word == "archival" || strings.Contains(word, "archived") {
			return headerField{field: fieldArchived, mode: modeUnresolved}, true
		}
	}
	for _, word := range words {
		if phoneLabel.MatchString(word) {
			return headerField{field: fieldWorkPhone, mode: modeUnresolved}, true
		}
	}
	if phoneLabel.MatchString(label) {
		return headerField{field: fieldWorkPhone, mode: modeUnresolved}, true
	}
	return headerField{}, false
}

func planColumns(ctx context.Context, result *Result, spec memberSpec, header []string) ([]plannedColumn, error) {
	known := fieldsFor(spec.kind)
	spare := mappedHeaderBudget(known)
	if len(header) > spare && retained(result)+len(header)-spare > maxRetained {
		return nil, errRetainedLimit
	}
	canonicalNames := make(map[string]string, len(known))
	for name := range known {
		canonicalNames[memberKey(name)] = name
	}
	seen := make(map[string]struct{})
	repeated := make(map[string]bool)
	keys := make([]string, len(header))
	for i, column := range header {
		if !utf8.ValidString(column) {
			continue
		}
		key := memberKey(column)
		keys[i] = key
		if key == "" {
			continue
		}
		if _, exists := seen[key]; exists {
			repeated[key] = true
			continue
		}
		seen[key] = struct{}{}
	}
	columns := make([]plannedColumn, 0)
	sawID := false
	for i, column := range header {
		planned := plannedColumn{column: i + 1}
		key := keys[i]
		if key == "" {
			planned.reason = kindHeaderBlank
			if !utf8.ValidString(column) {
				planned.reason = kindHeaderNotUTF8
			}
			if err := addFinding(ctx, result, Finding{Kind: planned.reason, Area: spec.area, Column: planned.column}); err != nil {
				return nil, err
			}
			columns = append(columns, planned)
			continue
		}
		canonical := canonicalNames[key]
		field, ok := known[canonical]
		if !ok && (spec.area == areaContacts || spec.area == areaCompanies) {
			field, ok = unresolvedContactHeader(key)
		}
		if ok && !repeated[key] && canonical != column {
			// Keep variant status and phone headers as unresolved evidence.
			switch field.field {
			case fieldArchived, fieldWorkPhone, fieldHomePhone, fieldMobile:
				field.mode = modeUnresolved
			}
		}
		planned.field = field
		switch {
		case ok && field.mode == modeMap && repeated[key]:
			planned.reason = kindHeaderAmbiguous
		case repeated[key]:
			planned.reason = kindHeaderRepeated
		case ok && field.mode == modeRelationship:
			planned.reason = kindRelationship
		case ok && field.mode == modeUnresolved:
			planned.reason = kindUnresolvedCol
		case ok && field.mode == modeMap:
			planned.mapped = true
			if field.field == fieldSourceID {
				sawID = true
			}
		default:
			planned.reason = kindUnsupportedCol
		}
		if planned.reason != "" {
			if err := addFinding(ctx, result, Finding{Kind: planned.reason, Area: spec.area, Field: field.field, Column: planned.column}); err != nil {
				return nil, err
			}
		}
		columns = append(columns, planned)
	}
	if known != nil && !sawID {
		if err := addFinding(ctx, result, Finding{Kind: kindIDColumnMissing, Area: spec.area}); err != nil {
			return nil, err
		}
	}
	return columns, nil
}

func applyRow(ctx context.Context, result *Result, spec memberSpec, row int, columns []plannedColumn, raw []string) error {
	var contact Contact
	var company Company
	var matter Matter
	var sawContact, sawCompany, sawMatter bool
	for i, value := range raw {
		column := columns[i]
		validText := utf8.ValidString(value)
		if !column.mapped || !validText {
			if strings.TrimSpace(value) != "" {
				switch column.field.field {
				case fieldArchived:
					contact.archivedUnmapped = true
					company.archivedUnmapped = true
				case fieldWorkPhone, fieldHomePhone, fieldMobile:
					contact.phonesUnmapped = true
					company.phonesUnmapped = true
				}
			}
		}
		if !validText {
			if err := addFinding(ctx, result, Finding{Kind: kindCellNotUTF8, Area: spec.area, Field: column.field.field, Row: row, Column: column.column}); err != nil {
				return err
			}
			continue
		}
		if formulaLike(value) {
			if err := addFinding(ctx, result, Finding{Kind: kindFormulaPrefix, Area: spec.area, Row: row, Column: column.column}); err != nil {
				return err
			}
		}
		if column.mapped {
			switch spec.area {
			case areaContacts:
				assignContact(&contact, column.field.field, value)
				sawContact = true
			case areaCompanies:
				assignCompany(&company, column.field.field, value)
				sawCompany = true
			case areaMatters:
				if column.field.field == fieldSourceID {
					matter.SourceID = value
					sawMatter = true
				}
			}
			continue
		}
		if strings.TrimSpace(value) == "" {
			continue
		}
		reason := column.reason
		if reason == "" {
			reason = kindUnsupportedCol
		}
		if err := addUnresolved(ctx, result, Unresolved{Area: spec.area, Row: row, Column: column.column, Reason: reason}); err != nil {
			return err
		}
	}
	if sawContact {
		contact.Row = row
		if err := reserve(ctx, result, one); err != nil {
			return err
		}
		result.Contacts = append(result.Contacts, contact)
	}
	if sawCompany {
		company.Row = row
		if err := reserve(ctx, result, one); err != nil {
			return err
		}
		result.Companies = append(result.Companies, company)
	}
	if sawMatter {
		matter.Row = row
		if err := reserve(ctx, result, one); err != nil {
			return err
		}
		result.Matters = append(result.Matters, matter)
	}
	return nil
}

func assignContact(contact *Contact, field, value string) {
	switch field {
	case fieldSourceID:
		contact.SourceID = value
	case fieldGivenName:
		contact.GivenName = textPtr(value)
	case fieldMiddleName:
		contact.MiddleName = textPtr(value)
	case fieldFamilyName:
		contact.FamilyName = textPtr(value)
	case fieldWorkPhone:
		contact.WorkPhone = textPtr(value)
	case fieldHomePhone:
		contact.HomePhone = textPtr(value)
	case fieldMobile:
		contact.MobilePhone = textPtr(value)
	case fieldArchived:
		contact.Archived = textPtr(value)
	}
}

func assignCompany(company *Company, field, value string) {
	switch field {
	case fieldSourceID:
		company.SourceID = value
	case fieldName:
		company.Name = textPtr(value)
	case fieldArchived:
		company.Archived = textPtr(value)
	}
}

func textPtr(value string) *string {
	return &value
}

func uniqueContacts(rows []Contact) ([]Contact, []Finding) {
	repeated := repeatedIDs(contactIDs(rows))
	var out []Contact
	var findings []Finding
	for _, row := range rows {
		if row.SourceID == "" {
			findings = append(findings, Finding{Kind: kindIDMissing, Area: areaContacts, Row: row.Row})
			continue
		}
		if repeated[row.SourceID] {
			findings = append(findings, Finding{Kind: kindIDRepeated, Area: areaContacts, Row: row.Row})
			continue
		}
		out = append(out, row)
	}
	return out, findings
}

func uniqueCompanies(rows []Company) ([]Company, []Finding) {
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.SourceID
	}
	repeated := repeatedIDs(ids)
	var out []Company
	var findings []Finding
	for _, row := range rows {
		if row.SourceID == "" {
			findings = append(findings, Finding{Kind: kindIDMissing, Area: areaCompanies, Row: row.Row})
			continue
		}
		if repeated[row.SourceID] {
			findings = append(findings, Finding{Kind: kindIDRepeated, Area: areaCompanies, Row: row.Row})
			continue
		}
		out = append(out, row)
	}
	return out, findings
}

func uniqueMatters(rows []Matter) ([]Matter, []Finding) {
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.SourceID
	}
	repeated := repeatedIDs(ids)
	var out []Matter
	var findings []Finding
	for _, row := range rows {
		if row.SourceID == "" {
			findings = append(findings, Finding{Kind: kindIDMissing, Area: areaMatters, Row: row.Row})
			continue
		}
		if repeated[row.SourceID] {
			findings = append(findings, Finding{Kind: kindIDRepeated, Area: areaMatters, Row: row.Row})
			continue
		}
		out = append(out, row)
	}
	return out, findings
}

func contactIDs(rows []Contact) []string {
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.SourceID
	}
	return ids
}

func repeatedIDs(ids []string) map[string]bool {
	seen := make(map[string]struct{}, len(ids))
	repeated := make(map[string]bool)
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, exists := seen[id]; exists {
			repeated[id] = true
			continue
		}
		seen[id] = struct{}{}
	}
	return repeated
}

func formulaLike(value string) bool {
	if value == "" {
		return false
	}
	switch value[0] {
	case '=', '+', '@', '\t', '\r':
		return true
	case '-':
		rest := value[len("-"):]
		if rest == "" {
			return true
		}
		return rest[0] < '0' || rest[0] > '9'
	default:
		return false
	}
}

type byteCap struct {
	r          io.Reader
	n          int64
	max        int64
	decoded    *int64
	decodedMax int64
	fail       error
}

func (b *byteCap) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.note(err)
	b.n += int64(n)
	if b.n > b.max {
		return n, errMemberTooLarge
	}
	if b.decoded != nil {
		*b.decoded += int64(n)
		if *b.decoded > b.decodedMax {
			b.note(errDecodedLimit)
			return n, errDecodedLimit
		}
	}
	return n, err
}

func (b *byteCap) note(err error) {
	if b == nil || b.fail != nil || err == nil || errors.Is(err, io.EOF) {
		return
	}
	b.fail = err
}

func (b *byteCap) consume() error {
	if b == nil || b.fail == nil || errors.Is(b.fail, io.EOF) {
		return nil
	}
	if hard, ok := hardRead(b.fail); ok {
		return hard
	}
	return errUnreadable
}

func sortResult(result *Result) {
	sort.Slice(result.Contacts, func(i, j int) bool { return result.Contacts[i].Row < result.Contacts[j].Row })
	sort.Slice(result.Companies, func(i, j int) bool { return result.Companies[i].Row < result.Companies[j].Row })
	sort.Slice(result.Matters, func(i, j int) bool { return result.Matters[i].Row < result.Matters[j].Row })
	sort.Slice(result.Unresolved, func(i, j int) bool {
		if result.Unresolved[i].Area != result.Unresolved[j].Area {
			return result.Unresolved[i].Area < result.Unresolved[j].Area
		}
		if result.Unresolved[i].Row != result.Unresolved[j].Row {
			return result.Unresolved[i].Row < result.Unresolved[j].Row
		}
		return result.Unresolved[i].Column < result.Unresolved[j].Column
	})
	sort.Slice(result.Findings, func(i, j int) bool {
		a, b := result.Findings[i], result.Findings[j]
		if a.Area != b.Area {
			return a.Area < b.Area
		}
		if a.Row != b.Row {
			return a.Row < b.Row
		}
		if a.Column != b.Column {
			return a.Column < b.Column
		}
		return a.Kind < b.Kind
	})
}
