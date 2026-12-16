package portabledata

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	formatIdentifier = "togavsu-portable-data"
	versionV1        = "1"
	maxManifestBytes = 1 << 20
)

// ManifestHeader identifies an archive and records its reported coverage.
// It does not establish that the archive contains everything it declares.
type ManifestHeader struct {
	Format             string      `json:"format"`
	FormatVersion      json.Number `json:"format_version"`
	ExportID           string      `json:"export_id"`
	ApplicationVersion string      `json:"application_version"`
	CreatedAt          time.Time   `json:"created_at"`
	Completeness       string      `json:"completeness"`
}

// VerifyManifestHeader verifies member integrity, then validates the manifest
// header from the same bytes used to calculate its checksum.
func VerifyManifestHeader(ctx context.Context, input io.ReaderAt, size int64) (ManifestHeader, error) {
	var contents bytes.Buffer
	if err := verifyIntegrity(ctx, input, size, &contents); err != nil {
		return ManifestHeader{}, err
	}
	if err := ctx.Err(); err != nil {
		return ManifestHeader{}, err
	}
	return parseManifestHeader(contents.Bytes())
}

func parseManifestHeader(contents []byte) (ManifestHeader, error) {
	if !utf8.Valid(contents) {
		return ManifestHeader{}, fmt.Errorf("manifest must be UTF-8")
	}
	decoder := json.NewDecoder(bytes.NewReader(contents))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return ManifestHeader{}, fmt.Errorf("manifest must be a JSON object")
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return ManifestHeader{}, fmt.Errorf("read manifest field: %w", err)
		}
		name, ok := token.(string)
		if !ok {
			return ManifestHeader{}, fmt.Errorf("invalid manifest field name")
		}
		if _, exists := fields[name]; exists {
			return ManifestHeader{}, fmt.Errorf("duplicate manifest field %q", name)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return ManifestHeader{}, fmt.Errorf("read manifest field %q: %w", name, err)
		}
		fields[name] = value
	}
	if _, err := decoder.Token(); err != nil {
		return ManifestHeader{}, fmt.Errorf("close manifest object: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return ManifestHeader{}, fmt.Errorf("unexpected content after manifest object")
	}
	if string(fields["format_version"]) != versionV1 {
		return ManifestHeader{}, fmt.Errorf("unsupported manifest format version")
	}
	var header ManifestHeader
	// Decode the required fields by their exact wire names.
	for _, field := range []struct {
		name string
		dest any
	}{
		{"format", &header.Format},
		{"format_version", &header.FormatVersion},
		{"export_id", &header.ExportID},
		{"application_version", &header.ApplicationVersion},
		{"created_at", &header.CreatedAt},
		{"completeness", &header.Completeness},
	} {
		raw, exists := fields[field.name]
		if !exists || string(raw) == "null" {
			return ManifestHeader{}, fmt.Errorf("missing manifest field %q", field.name)
		}
		if err := json.Unmarshal(raw, field.dest); err != nil {
			return ManifestHeader{}, fmt.Errorf("invalid manifest field %q: %w", field.name, err)
		}
	}
	if header.Format != formatIdentifier {
		return ManifestHeader{}, fmt.Errorf("unsupported manifest format")
	}
	if strings.TrimSpace(header.ExportID) == "" || strings.TrimSpace(header.ApplicationVersion) == "" {
		return ManifestHeader{}, fmt.Errorf("manifest export ID and application version must be nonempty")
	}
	if header.CreatedAt.IsZero() || !strings.HasSuffix(header.CreatedAt.Format(time.RFC3339Nano), "Z") {
		return ManifestHeader{}, fmt.Errorf("manifest creation time must be a UTC timestamp")
	}
	switch header.Completeness {
	case "complete", "partial":
		return header, nil
	default:
		return ManifestHeader{}, fmt.Errorf("invalid manifest completeness")
	}
}
