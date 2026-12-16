package portabledata

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"testing"
)

func TestVerifyIntegrity(t *testing.T) {
	const document = "documents/file-1/version-1/original"
	const original = "Synthetic document\x00\xff"
	manifest := `{"format":"togavsu-portable-data","format_version":1,"completeness":"partial"}`
	readme := "Synthetic archive"
	baseline := fmt.Sprintf("%x  manifest.json\n%x  README.txt\n",
		sha256.Sum256([]byte(manifest)), sha256.Sum256([]byte(readme)))
	digest := fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(original)), document)

	cases := []struct {
		name    string
		path    string
		body    string
		mode    fs.FileMode
		digests string
		want    string
	}{
		{name: "partial archive with original bytes", path: document, body: original, digests: digest},
		{name: "changed bytes", path: document, body: original + "!", digests: digest, want: "checksum mismatch"},
		{name: "member missing from checksums", path: document, body: original, want: "lack checksums"},
		{name: "checksum for absent member", digests: digest, want: "unknown or repeated member"},
		{name: "duplicate checksum", path: document, body: original, digests: digest + digest, want: "unknown or repeated member"},
		{name: "duplicate ZIP member", path: "README.txt", body: readme, want: "duplicate archive member"},
		{name: "unsupported path", path: "documents/file name", body: original, want: "invalid archive member"},
		{name: "noncanonical path", path: "documents/./original", body: original, want: "invalid archive member"},
		{name: "symbolic link", path: document, body: original, mode: fs.ModeSymlink, want: "invalid archive member"},
		{name: "uppercase checksum", path: document, body: original, digests: strings.ToUpper(digest[:64]) + digest[64:], want: "invalid checksum"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buffer bytes.Buffer
			archive := zip.NewWriter(&buffer)
			writeArchiveMember(t, archive, manifestPath, manifest, 0)
			writeArchiveMember(t, archive, "README.txt", readme, 0)
			if tc.path != "" {
				writeArchiveMember(t, archive, tc.path, tc.body, tc.mode)
			}
			writeArchiveMember(t, archive, checksumPath, baseline+tc.digests, 0)
			if err := archive.Close(); err != nil {
				t.Fatal(err)
			}
			reader := bytes.NewReader(buffer.Bytes())
			err := VerifyIntegrity(context.Background(), reader, reader.Size())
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

func writeArchiveMember(t *testing.T, archive *zip.Writer, name, value string, mode fs.FileMode) {
	t.Helper()
	header := &zip.FileHeader{Name: name, Method: zip.Deflate}
	header.SetMode(mode | 0o600)
	writer, err := archive.CreateHeader(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(writer, value); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyIntegrityCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	empty := bytes.NewReader(nil)
	if err := VerifyIntegrity(ctx, empty, empty.Size()); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want cancellation", err)
	}
}
