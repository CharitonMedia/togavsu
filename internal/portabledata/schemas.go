package portabledata

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
)

const maxCoreSchemaBytes = 1 << 20

// VerifyCoreSchemas checks the core inventory and each bundled schema's
// required string ID declaration. It does not evaluate schema keyword rules.
func VerifyCoreSchemas(ctx context.Context, input io.ReaderAt, size int64) (ManifestHeader, error) {
	return verifyCoreInventory(ctx, input, size, &coreInventory{
		counts:  make(map[string]int),
		schemas: make(map[string]struct{}),
	})
}

func checkCoreSchema(ctx context.Context, member *zip.File, output io.Writer) error {
	if member.UncompressedSize64 > maxCoreSchemaBytes {
		return fmt.Errorf("schema exceeds %d bytes", maxCoreSchemaBytes)
	}
	var contents bytes.Buffer
	if err := copyMember(ctx, member, io.MultiWriter(output, &contents)); err != nil {
		return err
	}
	fields, err := readJSONObject(contents.Bytes(), "schema")
	if err != nil {
		return err
	}
	var objectType string
	if err := json.Unmarshal(fields["type"], &objectType); err != nil || objectType != "object" {
		return fmt.Errorf("schema must declare object type")
	}
	var required []string
	if err := json.Unmarshal(fields["required"], &required); err != nil || !slices.Contains(required, "id") {
		return fmt.Errorf("schema must require id")
	}
	properties, err := readJSONObject(fields["properties"], "schema properties")
	if err != nil {
		return err
	}
	id, err := readJSONObject(properties["id"], "schema ID")
	if err != nil {
		return err
	}
	var idType string
	if err := json.Unmarshal(id["type"], &idType); err != nil || idType != "string" {
		return fmt.Errorf("schema id must declare string type")
	}
	return nil
}
