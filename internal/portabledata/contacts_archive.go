package portabledata

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxProjectionBytes bounds the normalized records and their export IDs in one archive.
const MaxProjectionBytes = 32 << 20

// ErrProjectionLimit reports an export that exceeds the importer's projection budget.
var ErrProjectionLimit = errors.New("portable contact projection exceeds the import limit")

const contactsSchemaPath = "schemas/contacts.schema.json"

// ValidContactText reports whether a value can be staged as portable contact text.
func ValidContactText(value string) bool {
	return !strings.ContainsAny(value, "\r\n\x00") && !strings.Contains(value, "enc:v1:")
}

// ValidContactName reports whether a portable contact has a usable full name.
func ValidContactName(value string) bool {
	return value != "" && strings.TrimSpace(value) == value && utf8.ValidString(value) && ValidContactText(value)
}

const contactsSchema = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "required": ["id", "kind", "full_name", "archived"],
  "properties": {
    "id": {"type": "string", "minLength": 1},
    "kind": {"type": "string"},
    "full_name": {"type": "string"},
    "archived": {"type": "boolean"}
  },
  "additionalProperties": false
}`

// ContactsImportContract identifies the contacts schema this process writes
// into a portable archive. The hash covers the schema document bytes. It is
// not a mapping from a source contact onto an existing destination row.
func ContactsImportContract() (formatVersion, schemaSHA256 string) {
	sum := sha256.Sum256([]byte(contactsSchema))
	return versionV1, hex.EncodeToString(sum[:])
}

// ContactRecord is the basic contact projection of a portable archive.
// Callers supply records from an authorized contact query.
type ContactRecord struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	FullName string `json:"full_name"`
	Archived bool   `json:"archived"`
}

// ContactsArchiveSource identifies the dataset across repeated downloads.
type ContactsArchiveSource struct {
	System    string `json:"source_system,omitempty"`
	DatasetID string `json:"source_dataset_id,omitempty"`
}

// WriteContactsArchive writes a partial archive of basic contact records.
// On error, the caller must discard the output and preserve any previous archive.
func WriteContactsArchive(ctx context.Context, output io.Writer, exportID, appVersion string, created time.Time, source ContactsArchiveSource, contacts []ContactRecord) error {
	header := ManifestHeader{
		Format: formatIdentifier, FormatVersion: versionV1, ExportID: exportID,
		ApplicationVersion: appVersion, CreatedAt: created.UTC(), Completeness: "partial",
	}
	if err := checkManifestHeader(header); err != nil {
		return err
	}
	type entity struct {
		Name   string `json:"name"`
		Count  int    `json:"count"`
		Schema string `json:"schema"`
	}
	manifest, err := json.Marshal(struct {
		ManifestHeader
		ContactsArchiveSource
		Scope    string   `json:"scope"`
		Warnings []string `json:"warnings"`
		Entities []entity `json:"entities"`
	}{
		ManifestHeader:        header,
		ContactsArchiveSource: source,
		Scope:                 "contacts",
		Warnings:              []string{"Only basic contact records are included. Related records and document bytes are omitted."},
		Entities:              []entity{{Name: "contacts", Count: len(contacts), Schema: contactsSchemaPath}},
	})
	if err != nil {
		return err
	}
	if len(manifest) > maxManifestBytes {
		return fmt.Errorf("manifest exceeds %d bytes", maxManifestBytes)
	}
	if len(contacts) > maxStreamIDs {
		return fmt.Errorf("contact stream exceeds ID limits")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	archive := zip.NewWriter(output)
	var checksums strings.Builder
	for _, member := range []struct{ name, contents string }{
		{manifestPath, string(manifest)},
		{"README.txt", "Partial Togavsu contacts export. See manifest.json for coverage and checksums.sha256 for member digests.\n"},
		{contactsSchemaPath, contactsSchema},
	} {
		if err := writeVerifiedMember(archive, &checksums, member.name, func(out io.Writer) error {
			_, err := io.WriteString(out, member.contents)
			return err
		}); err != nil {
			return err
		}
	}
	if err := writeVerifiedMember(archive, &checksums, "data/contacts.jsonl", func(out io.Writer) error {
		seen := make(map[string]struct{}, len(contacts))
		encodedExportID, err := json.Marshal(exportID)
		if err != nil {
			return err
		}
		var idBytes, projectionBytes int
		for _, contact := range contacts {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !utf8.ValidString(contact.ID) || !utf8.ValidString(contact.Kind) {
				return fmt.Errorf("contact record must be UTF-8")
			}
			if !ValidContactName(contact.FullName) {
				return fmt.Errorf("contact full name is invalid")
			}
			if _, exists := seen[contact.ID]; exists || strings.TrimSpace(contact.ID) == "" {
				return fmt.Errorf("contact has an empty or repeated ID")
			}
			idBytes += len(contact.ID)
			if idBytes > maxStreamIDBytes {
				return fmt.Errorf("contact stream exceeds ID limits")
			}
			seen[contact.ID] = struct{}{}
			line, err := json.Marshal(contact)
			if err != nil {
				return err
			}
			if len(line) > maxRecordLine {
				return fmt.Errorf("contact record exceeds line limit")
			}
			// Basic contact records project the same fields, plus the export ID
			// that the importer stores alongside every record.
			projectionBytes += len(line) + len(encodedExportID)
			if projectionBytes > MaxProjectionBytes {
				return ErrProjectionLimit
			}
			if _, err := out.Write(append(line, '\n')); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	index, err := archive.Create(checksumPath)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(index, checksums.String()); err != nil {
		return err
	}
	return archive.Close()
}

func writeVerifiedMember(archive *zip.Writer, checksums *strings.Builder, name string, write func(io.Writer) error) error {
	member, err := archive.Create(name)
	if err != nil {
		return err
	}
	hash := sha256.New()
	if err := write(io.MultiWriter(member, hash)); err != nil {
		return fmt.Errorf("write archive member %q: %w", name, err)
	}
	fmt.Fprintf(checksums, "%x  %s\n", hash.Sum(nil), name)
	return nil
}
