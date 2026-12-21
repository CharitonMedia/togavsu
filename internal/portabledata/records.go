package portabledata

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	maxRecordLine    = 1 << 20
	maxStreamIDs     = 256 << 10
	maxStreamIDBytes = 16 << 20
)

// StreamAcceptsID reports whether a canonical JSONL stream can take another ID.
// accepted is how many IDs are already in the stream, idBytes is their total
// length, and nextLen is the next ID's length. Both the reader and the MyCase
// preview use this so the aggregate ceilings stay in one place.
func StreamAcceptsID(accepted, idBytes, nextLen int) bool {
	if accepted >= maxStreamIDs || idBytes > maxStreamIDBytes {
		return false
	}
	return nextLen <= maxStreamIDBytes-idBytes
}

// VerifyCoreRecordStreams checks the manifest header and the structure and ID
// uniqueness of core JSONL streams. It checksums the same bytes it parses.
func VerifyCoreRecordStreams(ctx context.Context, input io.ReaderAt, size int64) (ManifestHeader, error) {
	return verifyManifestHeader(ctx, input, size, &coreInventory{counts: make(map[string]int)})
}

// ErrCoreRecordLimit means that the caller's aggregate record budget was exhausted.
var ErrCoreRecordLimit = errors.New("portable core record limit exceeded")

func checkCoreMember(ctx context.Context, member *zip.File, output io.Writer, remaining *int) (int, error) {
	input, err := member.Open()
	if err != nil {
		return 0, err
	}
	defer input.Close()
	lines := bufio.NewScanner(io.TeeReader(cancelableReader{ctx, input}, output))
	lines.Buffer(nil, maxRecordLine+len("\r\n"))
	seen := make(map[string]struct{})
	var idBytes, none int
	for line := 0; lines.Scan(); line++ {
		if remaining != nil {
			if *remaining <= none {
				return 0, ErrCoreRecordLimit
			}
			*remaining--
		}
		if len(lines.Bytes()) > maxRecordLine {
			return 0, fmt.Errorf("line %d: record exceeds size limit", line+1)
		}
		fields, err := ReadJSONObject(lines.Bytes(), "record")
		if err != nil {
			return 0, fmt.Errorf("line %d: %w", line+1, err)
		}
		var id string
		if err := json.Unmarshal(fields["id"], &id); err != nil || strings.TrimSpace(id) == "" {
			return 0, fmt.Errorf("line %d: record ID must be a nonempty string", line+1)
		}
		if _, exists := seen[id]; exists {
			return 0, fmt.Errorf("line %d: duplicate record ID", line+1)
		}
		if !StreamAcceptsID(len(seen), idBytes, len(id)) {
			return 0, fmt.Errorf("line %d: record stream exceeds ID limits", line+1)
		}
		idBytes += len(id)
		seen[id] = struct{}{}
	}
	return len(seen), lines.Err()
}
