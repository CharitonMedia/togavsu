package portabledata

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

func TestStreamAcceptsIDMatchesCoreCeiling(t *testing.T) {
	if !StreamAcceptsID(0, maxStreamIDBytes-1, 1) {
		t.Fatal("last accepted ID byte was rejected")
	}
	if StreamAcceptsID(0, maxStreamIDBytes, 1) {
		t.Fatal("ID past the byte ceiling was accepted")
	}
	if !StreamAcceptsID(maxStreamIDs-1, 0, 1) {
		t.Fatal("last accepted ID count was rejected")
	}
	if StreamAcceptsID(maxStreamIDs, 0, 1) {
		t.Fatal("ID past the count ceiling was accepted")
	}
}

func TestVerifyCoreRecordStreams(t *testing.T) {
	const manifest = `{"format":"togavsu-portable-data","format_version":1,"export_id":"synthetic","application_version":"dev","created_at":"2026-12-16T15:30:00Z","completeness":"partial"}`
	const valid = `{"id":"item-1","minor_units":"9007199254740993"}`
	cases := []struct {
		name, records, want string
	}{
		{"empty stream", "", ""},
		{"one record", valid, ""},
		{"duplicate ID", valid + "\n" + valid, "duplicate record ID"},
		{"duplicate field", `{"id":"item-1","id":"item-2"}`, "duplicate record field"},
		{"numeric ID", `{"id":123}`, "nonempty string"},
		{"missing ID", `{"name":"Synthetic"}`, "nonempty string"},
		{"blank line", valid + "\n\n", "JSON object"},
		{"top-level array", "[" + valid + "]", "JSON object"},
		{"oversized record", valid + strings.Repeat(" ", maxRecordLine), "token too long"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			members := []struct{ path, body string }{
				{manifestPath, manifest},
				{"README.txt", "Synthetic test archive"},
				{"data/contacts.jsonl", tc.records},
				{"data/matters.jsonl", valid},
			}
			var buffer bytes.Buffer
			var checksums strings.Builder
			archive := zip.NewWriter(&buffer)
			for _, member := range members {
				writeArchiveMember(t, archive, member.path, member.body, 0)
				fmt.Fprintf(&checksums, "%x  %s\n", sha256.Sum256([]byte(member.body)), member.path)
			}
			writeArchiveMember(t, archive, checksumPath, checksums.String(), 0)
			if err := archive.Close(); err != nil {
				t.Fatal(err)
			}
			reader := bytes.NewReader(buffer.Bytes())
			_, err := VerifyCoreRecordStreams(context.Background(), reader, reader.Size())
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want error containing %q", err, tc.want)
			}
		})
	}
}
