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

func TestVerifyCoreInventory(t *testing.T) {
	const valid = `[{"name":"contacts","count":1},{"name":"matters","count":0}]`
	cases := []struct{ name, entities, want string }{
		{"one record and an empty stream", valid, ""},
		{"incorrect count", strings.Replace(valid, `"count":1`, `"count":2`, 1), "declares 2 records but contains 1"},
		{"missing stream", strings.Replace(valid, "matters", "invoices", 1), "missing record stream"},
		{"undeclared stream", `[{"name":"contacts","count":1}]`, "undeclared core record streams"},
		{"duplicate entity", strings.Replace(valid, "matters", "contacts", 1), "duplicate core entity"},
		{"null count", strings.Replace(valid, `"count":0`, `"count":null`, 1), "requires a nonnegative integer count"},
		{"missing count", strings.Replace(valid, `,"count":0`, "", 1), "requires a nonnegative integer count"},
		{"negative count", strings.Replace(valid, `"count":0`, `"count":-1`, 1), "requires a nonnegative integer count"},
		{"null inventory", "null", "entities must be an array"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			manifest := `{"format":"togavsu-portable-data","format_version":1,"export_id":"synthetic","application_version":"dev","created_at":"2026-12-16T15:30:00Z","completeness":"partial","entities":` + tc.entities + "}"
			members := []struct{ path, body string }{
				{manifestPath, manifest},
				{"README.txt", "Synthetic test archive"},
				{"data/contacts.jsonl", `{"id":"contact-1"}` + "\n"},
				{"data/matters.jsonl", ""},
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
			_, err := VerifyCoreInventory(context.Background(), reader, reader.Size())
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
