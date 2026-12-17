package portabledata

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

const (
	maxRecordLine    = 1 << 20
	maxStreamIDs     = 256 << 10
	maxStreamIDBytes = 16 << 20
)

// VerifyCoreRecordStreams checks the manifest header and the structure and ID
// uniqueness of core JSONL streams. It checksums the same bytes it parses.
func VerifyCoreRecordStreams(ctx context.Context, input io.ReaderAt, size int64) (ManifestHeader, error) {
	return verifyManifestHeader(ctx, input, size, true)
}

func checkCoreMember(ctx context.Context, member *zip.File, output io.Writer) error {
	input, err := member.Open()
	if err != nil {
		return err
	}
	defer input.Close()
	lines := bufio.NewScanner(io.TeeReader(cancelableReader{ctx, input}, output))
	lines.Buffer(nil, maxRecordLine+len("\r\n"))
	seen := make(map[string]struct{})
	var idBytes int
	for line := 0; lines.Scan(); line++ {
		if len(lines.Bytes()) > maxRecordLine {
			return fmt.Errorf("line %d: record exceeds size limit", line+1)
		}
		fields, err := readJSONObject(lines.Bytes(), "record")
		if err != nil {
			return fmt.Errorf("line %d: %w", line+1, err)
		}
		var id string
		if err := json.Unmarshal(fields["id"], &id); err != nil || strings.TrimSpace(id) == "" {
			return fmt.Errorf("line %d: record ID must be a nonempty string", line+1)
		}
		if _, exists := seen[id]; exists {
			return fmt.Errorf("line %d: duplicate record ID", line+1)
		}
		idBytes += len(id)
		if len(seen) >= maxStreamIDs || idBytes > maxStreamIDBytes {
			return fmt.Errorf("line %d: record stream exceeds ID limits", line+1)
		}
		seen[id] = struct{}{}
	}
	return lines.Err()
}
