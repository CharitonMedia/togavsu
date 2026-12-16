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

func TestVerifyManifestHeader(t *testing.T) {
	const valid = `{"format":"togavsu-portable-data","format_version":1,"export_id":"synthetic-1","application_version":"dev","created_at":"2026-12-16T15:30:00.125Z","completeness":"partial","entities":[]}`
	cases := []struct {
		name, manifest, want string
		checkOriginalDigest  bool
	}{
		{name: "partial", manifest: valid},
		{name: "unknown version", manifest: strings.Replace(valid, `"format_version":1`, `"format_version":2`, 1), want: "unsupported manifest format version"},
		{name: "quoted version", manifest: strings.Replace(valid, `"format_version":1`, `"format_version":"1"`, 1), want: "unsupported manifest format version"},
		{name: "duplicate field", manifest: strings.Replace(valid, `"entities":[]`, `"completeness":"complete"`, 1), want: "duplicate manifest field"},
		{name: "missing field", manifest: strings.Replace(valid, `"export_id":"synthetic-1",`, "", 1), want: "missing manifest field"},
		{name: "non UTC timestamp", manifest: strings.Replace(valid, ".125Z", ".125-06:00", 1), want: "UTC timestamp"},
		{name: "invalid completeness", manifest: strings.Replace(valid, "partial", "unknown", 1), want: "invalid manifest completeness"},
		{name: "trailing value", manifest: valid + "{}", want: "unexpected content"},
		{name: "too large", manifest: valid + strings.Repeat(" ", maxManifestBytes), want: "manifest exceeds"},
		{name: "invalid UTF-8", manifest: strings.Replace(valid, "synthetic-1", "\xff", 1), want: "UTF-8"},
		{name: "modified after hashing", manifest: strings.Replace(valid, "partial", "complete", 1), want: "checksum mismatch", checkOriginalDigest: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buffer bytes.Buffer
			archive := zip.NewWriter(&buffer)
			const readme = "Synthetic archive"
			checksummedManifest := tc.manifest
			if tc.checkOriginalDigest {
				checksummedManifest = valid
			}
			checksums := fmt.Sprintf("%x  %s\n%x  README.txt\n",
				sha256.Sum256([]byte(checksummedManifest)), manifestPath, sha256.Sum256([]byte(readme)))
			writeArchiveMember(t, archive, manifestPath, tc.manifest, 0)
			writeArchiveMember(t, archive, "README.txt", readme, 0)
			writeArchiveMember(t, archive, checksumPath, checksums, 0)
			if err := archive.Close(); err != nil {
				t.Fatal(err)
			}

			reader := bytes.NewReader(buffer.Bytes())
			header, err := VerifyManifestHeader(context.Background(), reader, reader.Size())
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("got %v, want error containing %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if header.Completeness != "partial" || header.ExportID != "synthetic-1" || header.CreatedAt.Nanosecond() != 125_000_000 {
				t.Fatalf("unexpected header: %+v", header)
			}
		})
	}
}
