package portabledocuments

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sort"

	"github.com/CharitonMedia/togavsu/internal/portabledata"
)

const mattersStream = "data/matters.jsonl"

// StagedMatter is one record of the archive's matters stream, as the source
// staged it. Title and PracticeArea are source text and empty when the record
// carries none. PracticeArea is a source label, never a Togavsu id. A client
// or party reference is not read: a migration does not link one.
type StagedMatter struct {
	SourceID     string
	Title        string
	PracticeArea string
}

// StagedMatters reads the matters stream of one immutable archive. The core
// schemas and the checksum of every byte read are verified first, as the file
// step verifies them; an archive with no matters stream returns none. Records
// are returned once each, ordered by source id. A record whose id is not a
// usable reference token, or whose title or practice_area is not a string,
// refuses the archive. Nothing is written.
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
		for name, dest := range map[string]*string{"title": &row.Title, "practice_area": &row.PracticeArea} {
			raw, present := fields[name]
			if !present {
				continue
			}
			text, ok := parseString(raw)
			if !ok {
				return errors.New("invalid record")
			}
			*dest = text
		}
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
