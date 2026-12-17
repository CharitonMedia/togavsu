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

func TestVerifyCoreSchemas(t *testing.T) {
	const local = "schemas/contacts.schema.json"
	const valid = `{"type":"object","required":["id"],"properties":{"id":{"type":"string"}}}`
	cases := []struct{ name, declared, member, schema, want string }{
		{"valid", local, local, valid, ""},
		{"missing", local, "", "", "missing schema"},
		{"wrong declaration", "schemas/matters.schema.json", local, valid, "requires schema"},
		{"without required ID", local, local, strings.Replace(valid, `["id"]`, "[]", 1), "must require id"},
		{"wrong ID type", local, local, strings.Replace(valid, `"string"`, `"number"`, 1), "must declare string type"},
		{"oversized", local, local, valid + strings.Repeat(" ", maxCoreSchemaBytes), "schema exceeds"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buffer bytes.Buffer
			var checksums strings.Builder
			archive := zip.NewWriter(&buffer)
			manifest := fmt.Sprintf(`{"format":"togavsu-portable-data","format_version":1,"export_id":"synthetic","application_version":"dev","created_at":"2026-12-16T15:30:00Z","completeness":"partial","entities":[{"name":"contacts","count":0,"schema":%q}]}`, tc.declared)
			members := []struct{ name, body string }{
				{manifestPath, manifest},
				{"README.txt", "Synthetic test archive"},
				{"data/contacts.jsonl", ""},
				{tc.member, tc.schema},
			}
			for _, member := range members {
				if member.name == "" {
					continue
				}
				writeArchiveMember(t, archive, member.name, member.body, 0)
				fmt.Fprintf(&checksums, "%x  %s\n", sha256.Sum256([]byte(member.body)), member.name)
			}
			writeArchiveMember(t, archive, checksumPath, checksums.String(), 0)
			if err := archive.Close(); err != nil {
				t.Fatal(err)
			}
			reader := bytes.NewReader(buffer.Bytes())
			_, err := VerifyCoreSchemas(context.Background(), reader, reader.Size())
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
