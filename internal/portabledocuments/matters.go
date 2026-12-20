package portabledocuments

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sort"
	"strings"
	"unicode"

	"github.com/CharitonMedia/togavsu/internal/portabledata"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
)

const mattersStream = "data/matters.jsonl"

// StagedMatter is one record of the archive's matters stream, as the source
// staged it. Title and PracticeArea are source text and empty when the record
// carries none. PracticeArea is a source label, never a Togavsu id. A client
// or party reference is never used to create a link.
type StagedMatter struct {
	SourceID           string
	Title              string
	PracticeArea       string
	ClientUnavailable  bool
	MyCaseTitleMissing bool
	Rejected           bool
}

// StagedMatters reads the matters stream of one immutable archive. The core
// schemas and the checksum of every byte read are verified first, as the file
// step verifies them; an archive with no matters stream returns none. Records
// are returned once each, ordered by source id. A record whose id is not a
// valid staging reference refuses the archive. The caller must consult the
// published staging disposition before creating a matter.
func StagedMatters(ctx context.Context, input io.ReaderAt, size int64) ([]StagedMatter, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if input == nil || size < none {
		return nil, ErrRejected
	}
	archive, err := openArchive(input, size)
	if err != nil {
		return nil, sanitize(err)
	}
	if err := archive.rejectOversized(); err != nil {
		return nil, err
	}
	header, err := portabledata.VerifyCoreSchemas(ctx, input, size)
	if err != nil {
		return nil, sanitize(err)
	}
	if err := archive.loadChecksums(ctx); err != nil {
		return nil, sanitize(err)
	}
	check := &checker{ctx: ctx, archive: archive, completeness: header.Completeness}
	if _, err := check.manifest(); err != nil {
		return nil, sanitize(err)
	}
	out := []StagedMatter{}
	seen := map[string]struct{}{}
	err = check.eachRecord(mattersStream, func(fields map[string]json.RawMessage) error {
		id, ok := parseString(fields["id"])
		if !ok || !referenceToken("matters", id) {
			return errors.New("invalid record")
		}
		if _, dup := seen[id]; dup {
			return errors.New("invalid record")
		}
		seen[id] = struct{}{}
		row := StagedMatter{SourceID: id}
		row.Title, _ = parseString(fields["title"])
		row.PracticeArea, _ = parseString(fields["practice_area"])
		client, err := readObject(fields["client"], "matter client")
		kind, _ := parseString(client["entity"])
		reason, _ := parseString(client["reason"])
		withheld, _ := parseBool(client["withheld"])
		row.ClientUnavailable = err == nil && kind == "contacts" && withheld && reason == portableimport.MyCaseClientUnavailable
		// A native case with a missing title carries only id, client, and
		// optionally a valid practice area. Reject any other source shape.
		area, hasArea := fields["practice_area"]
		fieldCount := len([2]struct{}{})
		validArea := !hasArea
		if hasArea {
			fieldCount++
			label, ok := parseString(area)
			validArea = ok && portableimport.ValidMatterRecordID(label) && !strings.ContainsFunc(label, unicode.IsControl) &&
				!strings.Contains(label, "enc:v1:")
		}
		row.MyCaseTitleMissing = row.ClientUnavailable && strings.HasPrefix(id, "matters:") &&
			fields["title"] == nil && validArea && len(fields) == fieldCount && len(client) == len([3]struct{}{})
		out = append(out, row)
		return nil
	})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, sanitize(err)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SourceID < out[j].SourceID })
	return out, nil
}
