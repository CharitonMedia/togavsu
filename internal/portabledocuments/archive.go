package portabledocuments

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxManifestBytes = 1 << 20
	maxManifestRead  = maxManifestBytes + 1
	maxRecordLine    = 1 << 20
	maxStreamIDs     = 256 << 10
	maxStreamIDBytes = 16 << 20
	maxChecksumBytes = 16 << 20
)

// ponytail: the second pass refuses a version or rendition above 2 GiB, the
// core's default largest upload. Ceiling: a larger declared object fails
// closed and is not read again. Upgrade trigger: the files upload limit in
// the settings registry moves above 2 GiB.
var maxVersionBytes uint64 = 2 << 30

var errSize = errors.New("document size mismatch")

var tokenPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

type archiveFiles struct {
	members     map[string]*zip.File
	checksums   map[string]string
	checksumRaw []byte
}

type rawExclusion struct {
	entity string
	id     string
	reason string
}

type reference struct {
	entity   string
	id       string
	withheld string
}

type memberClass struct {
	kind        string
	fileID      string
	versionID   string
	renditionID string
}

type cancelReader struct {
	ctx context.Context
	io.Reader
}

func (r cancelReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(buffer)
}

// Main validates one archive and writes the summary to stdout.
func Main(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("verify-portable-documents", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	archive := flags.String("archive", "", "path to the portable ZIP")
	if err := flags.Parse(args); err != nil {
		return err
	}
	var noMore int
	if *archive == "" || flags.NArg() != noMore {
		return errors.New("usage: verify-portable-documents -archive archive.zip")
	}
	result, err := Open(ctx, *archive)
	if err != nil {
		if errors.Is(err, ErrInvalid) {
			_, writeErr := io.WriteString(stdout, formatCodes(result))
			if writeErr != nil {
				return writeErr
			}
			return ErrInvalid
		}
		return err
	}
	_, err = io.WriteString(stdout, FormatResult(result))
	return err
}

func formatCodes(result Result) string {
	seen := map[string]struct{}{}
	var text strings.Builder
	text.WriteString("document validation failed\n")
	for _, finding := range result.Findings {
		if _, ok := seen[finding.Code]; ok {
			continue
		}
		seen[finding.Code] = struct{}{}
		text.WriteString(finding.Code)
		text.WriteString("\n")
	}
	return text.String()
}

func openArchive(input io.ReaderAt, size int64) (*archiveFiles, error) {
	reader, err := zip.NewReader(input, size)
	if err != nil {
		return nil, err
	}
	files := &archiveFiles{members: make(map[string]*zip.File, len(reader.File))}
	for _, member := range reader.File {
		if files.members[member.Name] != nil {
			return nil, errors.New("duplicate archive member")
		}
		files.members[member.Name] = member
	}
	return files, nil
}

func (a *archiveFiles) rejectOversized() error {
	for _, member := range a.members {
		if member.UncompressedSize64 > maxVersionBytes || member.CompressedSize64 > maxVersionBytes {
			return errors.New("archive member exceeds read ceiling")
		}
	}
	return nil
}

func (a *archiveFiles) pinChecksums(ctx context.Context) error {
	body, sums, err := readChecksums(ctx, a.members["checksums.sha256"])
	if err != nil {
		return err
	}
	a.checksumRaw = body
	a.checksums = sums
	return nil
}

func (a *archiveFiles) confirmChecksumPin(ctx context.Context) error {
	body, _, err := readChecksums(ctx, a.members["checksums.sha256"])
	if err != nil {
		return err
	}
	if !bytes.Equal(body, a.checksumRaw) {
		return errors.New("source changed between checks")
	}
	return nil
}

func readChecksums(ctx context.Context, member *zip.File) ([]byte, map[string]string, error) {
	if member == nil {
		return nil, nil, errors.New("missing archive member")
	}
	if member.UncompressedSize64 > maxChecksumBytes {
		return nil, nil, errors.New("checksums exceed read ceiling")
	}
	input, err := member.Open()
	if err != nil {
		return nil, nil, err
	}
	defer input.Close()
	body, err := io.ReadAll(io.LimitReader(cancelReader{ctx, input}, maxChecksumBytes+1))
	if err != nil {
		return nil, nil, err
	}
	var ceiling = maxChecksumBytes
	if len(body) > ceiling {
		return nil, nil, errors.New("checksums exceed read ceiling")
	}
	lines := bufio.NewScanner(bytes.NewReader(body))
	lines.Buffer(nil, math.MaxUint16)
	sums := map[string]string{}
	for lines.Scan() {
		hash, name, ok := strings.Cut(lines.Text(), "  ")
		if !ok || !validDigest(hash) || name == "" {
			return nil, nil, errors.New("invalid checksum")
		}
		if _, exists := sums[name]; exists {
			return nil, nil, errors.New("duplicate checksum")
		}
		sums[name] = hash
	}
	if err := lines.Err(); err != nil {
		return nil, nil, err
	}
	return body, sums, nil
}

func (c *checker) manifest() (map[string]json.RawMessage, error) {
	body, err := c.readVerified("manifest.json", maxManifestRead)
	if err != nil {
		return nil, err
	}
	var limit = maxManifestBytes
	if len(body) > limit {
		return nil, errors.New("manifest exceeds limit")
	}
	fields, err := readObject(body, "manifest")
	if err != nil {
		return nil, err
	}
	completeness, ok := parseString(fields["completeness"])
	if !ok || completeness != c.completeness {
		return nil, errors.New("consumed bytes differ from verified checksum")
	}
	return fields, nil
}

func (c *checker) readVerified(name string, limit int64) ([]byte, error) {
	member := c.archive.members[name]
	if member == nil {
		return nil, errors.New("missing archive member")
	}
	input, err := member.Open()
	if err != nil {
		return nil, err
	}
	defer input.Close()
	sum := sha256.New()
	body, err := io.ReadAll(io.TeeReader(io.LimitReader(cancelReader{c.ctx, input}, limit), sum))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) == limit {
		return nil, errors.New("manifest exceeds limit")
	}
	if hex.EncodeToString(sum.Sum(nil)) != c.archive.checksums[name] {
		return nil, errors.New("consumed bytes differ from verified checksum")
	}
	return body, nil
}

func (c *checker) eachRecord(name string, visit func(map[string]json.RawMessage) error) error {
	member := c.archive.members[name]
	if member == nil {
		return nil
	}
	input, err := member.Open()
	if err != nil {
		return err
	}
	defer input.Close()
	sum := sha256.New()
	lines := bufio.NewScanner(io.TeeReader(cancelReader{c.ctx, input}, sum))
	lines.Buffer(nil, maxRecordLine+len("\r\n"))
	var count int
	var idBytes int
	for lines.Scan() {
		if err := c.ctx.Err(); err != nil {
			return err
		}
		line := bytes.TrimSuffix(lines.Bytes(), []byte{'\r'})
		if len(line) == 0 || len(line) > maxRecordLine {
			return errors.New("invalid record")
		}
		fields, err := readObject(line, "record")
		if err != nil {
			return errors.New("invalid record")
		}
		if id, ok := parseString(fields["id"]); ok {
			idBytes += len(id)
		}
		count++
		if count > maxStreamIDs || idBytes > maxStreamIDBytes {
			return errors.New("record stream exceeds ID limits")
		}
		if err := visit(fields); err != nil {
			return err
		}
		if c.err != nil {
			return c.err
		}
	}
	if err := lines.Err(); err != nil {
		return err
	}
	if hex.EncodeToString(sum.Sum(nil)) != c.archive.checksums[name] {
		return errors.New("consumed bytes differ from verified checksum")
	}
	return nil
}

func (c *checker) remember(entity string, ids map[string]struct{}) {
	if c.idCache == nil {
		c.idCache = map[string]map[string]struct{}{}
	}
	c.idCache[entity] = ids
}

func (c *checker) hasID(entity, id string) (bool, error) {
	if err := c.ensure(entity); err != nil {
		return false, err
	}
	_, ok := c.idCache[entity][id]
	return ok, nil
}

func (c *checker) ensure(entity string) error {
	if c.idCache[entity] != nil {
		return nil
	}
	set := map[string]struct{}{}
	if !safeToken(entity) {
		c.remember(entity, set)
		return nil
	}
	name := "data/" + entity + ".jsonl"
	if c.archive.members[name] == nil {
		c.remember(entity, set)
		return nil
	}
	err := c.eachRecord(name, func(fields map[string]json.RawMessage) error {
		id, ok := parseString(fields["id"])
		if !ok || !safeToken(id) {
			return errors.New("invalid record")
		}
		set[id] = struct{}{}
		return nil
	})
	c.remember(entity, set)
	return err
}

func (c *checker) requiredRef(raw json.RawMessage, entity, owner, id string) (string, bool) {
	return c.lookupRef(raw, entity, owner, id, true)
}

func (c *checker) optionalRef(raw json.RawMessage, entity, owner, id string) (string, bool) {
	return c.lookupRef(raw, entity, owner, id, false)
}

func (c *checker) lookupRef(raw json.RawMessage, entity, owner, id string, required bool) (string, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		if required {
			c.add(codeContradictory, owner, id)
			return "", false
		}
		return "", true
	}
	ref, ok := parseRef(raw)
	if !ok {
		c.add(codeUnresolved, owner, id)
		return "", false
	}
	if ref.withheld != "" {
		if required {
			c.add(codeContradictory, owner, id)
			return "", false
		}
		return "", true
	}
	if ref.entity != entity || !safeToken(ref.id) {
		c.add(codeContradictory, owner, id)
		return "", false
	}
	present, err := c.hasID(ref.entity, ref.id)
	if err != nil {
		c.err = err
		return "", false
	}
	if !present {
		c.add(codeUnresolved, owner, id)
		return "", false
	}
	return ref.id, true
}

func (c *checker) bindExclusions(items []rawExclusion, versions map[string]versionRec, renditions map[string]renditionRec) (bool, map[string]string, map[string]string) {
	withheldVersions := map[string]string{}
	withheldRenditions := map[string]string{}
	seen := map[string]struct{}{}
	var scope bool
	var valid bool
	for _, item := range items {
		key := item.entity + "\x00" + item.id
		if _, exists := seen[key]; exists {
			c.add(codeDuplicate, item.entity, item.id)
			continue
		}
		seen[key] = struct{}{}
		if !reasonToken(item.reason) {
			c.add(codeContradictory, item.entity, item.id)
			continue
		}
		switch item.entity {
		case entityDocuments:
			if item.id != "" {
				c.add(codeContradictory, entityDocuments, "")
				continue
			}
			scope = true
			valid = true
			c.exclusions = append(c.exclusions, Exclusion{Entity: entityDocuments, Reason: item.reason})
		case entityVersions:
			if _, ok := versions[item.id]; !ok {
				c.add(codeUnresolved, entityVersions, item.id)
				continue
			}
			withheldVersions[item.id] = item.reason
			valid = true
			c.exclusions = append(c.exclusions, Exclusion{Entity: entityVersions, ID: item.id, Reason: item.reason})
		case entityRenditions:
			if _, ok := renditions[item.id]; !ok {
				c.add(codeUnresolved, entityRenditions, item.id)
				continue
			}
			withheldRenditions[item.id] = item.reason
			valid = true
			c.exclusions = append(c.exclusions, Exclusion{Entity: entityRenditions, ID: item.id, Reason: item.reason})
		default:
			c.add(codeContradictory, "manifest", "")
		}
	}
	if valid && c.completeness != "partial" {
		c.add(codeContradictory, "manifest", "")
	}
	return scope, withheldVersions, withheldRenditions
}

func exclusionValues(raw json.RawMessage) ([]rawExclusion, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if string(raw) == "null" {
		return nil, errors.New("invalid exclusions")
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil, errors.New("invalid exclusions")
	}
	values := make([]rawExclusion, 0, len(items))
	for _, item := range items {
		fields, err := readObject(item, "exclusion")
		if err != nil {
			return nil, errors.New("invalid exclusions")
		}
		for name := range fields {
			switch name {
			case "entity", "id", "reason":
			default:
				return nil, errors.New("invalid exclusions")
			}
		}
		entity, entityOK := parseString(fields["entity"])
		reason, reasonOK := parseString(fields["reason"])
		id := ""
		if rawID, ok := fields["id"]; ok {
			parsed, idOK := parseString(rawID)
			if !idOK && string(rawID) != `""` {
				return nil, errors.New("invalid exclusions")
			}
			id = parsed
		}
		if !entityOK || !reasonOK {
			return nil, errors.New("invalid exclusions")
		}
		values = append(values, rawExclusion{entity: entity, id: id, reason: reason})
	}
	return values, nil
}

func hashMember(ctx context.Context, member *zip.File, declared uint64) (string, error) {
	input, err := member.Open()
	if err != nil {
		return "", err
	}
	defer input.Close()
	sum := sha256.New()
	reader := cancelReader{ctx, input}
	copied, err := io.Copy(sum, io.LimitReader(reader, int64(declared)))
	if err != nil {
		return "", err
	}
	if uint64(copied) != declared {
		return "", errSize
	}
	var extra [1]byte
	read, err := reader.Read(extra[:])
	var none int
	if read != none {
		return "", errSize
	}
	if err != nil && err != io.EOF {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

func readObject(contents []byte, label string) (map[string]json.RawMessage, error) {
	if !utf8.Valid(contents) {
		return nil, fmt.Errorf("%s must be UTF-8", label)
	}
	decoder := json.NewDecoder(bytes.NewReader(contents))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return nil, fmt.Errorf("%s must be a JSON object", label)
	}
	fields := map[string]json.RawMessage{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, fmt.Errorf("read %s field", label)
		}
		name, ok := token.(string)
		if !ok || !safeToken(name) {
			return nil, fmt.Errorf("invalid %s field name", label)
		}
		if _, exists := fields[name]; exists {
			return nil, fmt.Errorf("duplicate %s field", label)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("read %s field", label)
		}
		fields[name] = value
	}
	if _, err := decoder.Token(); err != nil {
		return nil, fmt.Errorf("close %s object", label)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, fmt.Errorf("unexpected content after %s object", label)
	}
	return fields, nil
}

func parseRef(raw json.RawMessage) (reference, bool) {
	fields, err := readObject(raw, "reference")
	if err != nil {
		return reference{}, false
	}
	for name := range fields {
		switch name {
		case "entity", "id", "withheld":
		default:
			return reference{}, false
		}
	}
	_, hasWithheld := fields["withheld"]
	_, hasEntity := fields["entity"]
	_, hasID := fields["id"]
	if hasWithheld {
		if hasEntity || hasID {
			return reference{}, false
		}
		reason, ok := parseString(fields["withheld"])
		if !ok || !reasonToken(reason) {
			return reference{}, false
		}
		return reference{withheld: reason}, true
	}
	if !hasEntity || !hasID {
		return reference{}, false
	}
	entity, entityOK := parseString(fields["entity"])
	id, idOK := parseString(fields["id"])
	if !entityOK || !idOK {
		return reference{}, false
	}
	return reference{entity: entity, id: id}, true
}

func parseString(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", false
	}
	var value string
	if json.Unmarshal(raw, &value) != nil || strings.TrimSpace(value) == "" {
		return "", false
	}
	return value, true
}

func parseUint(raw json.RawMessage) (uint64, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, false
	}
	var number uint64
	if json.Unmarshal(raw, &number) != nil || bytes.ContainsAny(raw, ".eE+") {
		return 0, false
	}
	return number, true
}

func parseBool(raw json.RawMessage) (bool, bool) {
	if string(raw) != "true" && string(raw) != "false" {
		return false, false
	}
	return string(raw) == "true", true
}

func optionalMember(raw json.RawMessage) (string, bool, bool) {
	if len(raw) == 0 {
		return "", false, true
	}
	value, ok := parseString(raw)
	if !ok {
		return "", false, false
	}
	return value, true, true
}

func validMedia(value string) bool {
	return strings.TrimSpace(value) != "" && !strings.ContainsAny(value, "\r\n")
}

func validDigest(value string) bool {
	width := sha256.Size << 1
	if len(value) != width || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func validStamp(value string) bool {
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil || parsed.IsZero() {
		return false
	}
	return strings.HasSuffix(value, "Z")
}

func validRenditionKind(kind string) bool {
	switch kind {
	case kindMarkdown, kindPreview, kindGrouped:
		return true
	default:
		return false
	}
}

func validLinkKind(kind string) bool {
	switch kind {
	case linkPhotos, linkConversion, linkAttachment:
		return true
	default:
		return false
	}
}

func safeToken(value string) bool {
	if value == "." || value == ".." {
		return false
	}
	return tokenPattern.MatchString(value)
}

func reasonToken(value string) bool {
	if strings.Contains(value, ".") {
		return false
	}
	return safeToken(value)
}

func originalPath(fileID, versionID string) (string, bool) {
	if !safeToken(fileID) || !safeToken(versionID) {
		return "", false
	}
	return "documents/" + fileID + "/" + versionID + "/original", true
}

func renditionPath(fileID, versionID, renditionID string) (string, bool) {
	if !safeToken(fileID) || !safeToken(versionID) || !safeToken(renditionID) {
		return "", false
	}
	return "documents/" + fileID + "/" + versionID + "/renditions/" + renditionID, true
}

func classify(name string) memberClass {
	rest, ok := strings.CutPrefix(name, "documents/")
	if !ok {
		return memberClass{kind: "other"}
	}
	fileID, rest, ok := strings.Cut(rest, "/")
	if !ok {
		return memberClass{kind: "unsafe"}
	}
	versionID, rest, ok := strings.Cut(rest, "/")
	if !ok {
		return memberClass{kind: "unsafe"}
	}
	tail, renditionID, isRendition := strings.Cut(rest, "/")
	if !isRendition && tail == "original" && safeToken(fileID) && safeToken(versionID) {
		return memberClass{kind: "original", fileID: fileID, versionID: versionID}
	}
	if isRendition && tail == "renditions" && !strings.Contains(renditionID, "/") && safeToken(fileID) && safeToken(versionID) && safeToken(renditionID) {
		return memberClass{kind: "rendition", fileID: fileID, versionID: versionID, renditionID: renditionID}
	}
	return memberClass{kind: "unsafe"}
}

func sortFindings(findings []Finding) {
	slices.SortFunc(findings, func(a, b Finding) int {
		return strings.Compare(a.Code+"\x00"+a.Entity+"\x00"+a.ID, b.Code+"\x00"+b.Entity+"\x00"+b.ID)
	})
}

func sortExclusions(exclusions []Exclusion) {
	slices.SortFunc(exclusions, func(a, b Exclusion) int {
		return strings.Compare(a.Entity+"\x00"+a.ID+"\x00"+a.Reason, b.Entity+"\x00"+b.ID+"\x00"+b.Reason)
	})
}

func sanitize(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return errors.New(stripQuotes(err.Error()))
}

func stripQuotes(message string) string {
	var text strings.Builder
	quoted := false
	for _, r := range message {
		if r == '"' {
			quoted = !quoted
			continue
		}
		if !quoted {
			text.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(text.String()), " ")
}
