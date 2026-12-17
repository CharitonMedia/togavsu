package portabledata

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// VerifyCoreInventory reconciles the manifest's declared core entity counts
// with the verified JSONL streams.
func VerifyCoreInventory(ctx context.Context, input io.ReaderAt, size int64) (ManifestHeader, error) {
	counts := make(map[string]int)
	fields, err := verifiedManifestFields(ctx, input, size, counts)
	if err != nil {
		return ManifestHeader{}, err
	}
	header, err := validateManifestFields(fields)
	if err != nil {
		return ManifestHeader{}, err
	}
	if err := validateCoreInventory(ctx, fields["entities"], counts); err != nil {
		return ManifestHeader{}, err
	}
	return header, nil
}

func validateCoreInventory(ctx context.Context, raw json.RawMessage, counts map[string]int) error {
	var entities []json.RawMessage
	if err := json.Unmarshal(raw, &entities); err != nil || entities == nil {
		return fmt.Errorf("manifest entities must be an array")
	}
	seen := make(map[string]struct{})
	for _, entity := range entities {
		if err := ctx.Err(); err != nil {
			return err
		}
		fields, err := readJSONObject(entity, "entity")
		if err != nil {
			return err
		}
		var name string
		if err := json.Unmarshal(fields["name"], &name); err != nil || !validArchivePath(name) || strings.Contains(name, "/") {
			return fmt.Errorf("invalid core entity name")
		}
		if _, duplicate := seen[name]; duplicate {
			return fmt.Errorf("duplicate core entity %q", name)
		}
		seen[name] = struct{}{}
		var declared *uint64
		if err := json.Unmarshal(fields["count"], &declared); err != nil || declared == nil {
			return fmt.Errorf("core entity %q requires a nonnegative integer count", name)
		}
		actual, exists := counts["data/"+name+".jsonl"]
		if !exists {
			return fmt.Errorf("missing record stream for core entity %q", name)
		}
		if uint64(actual) != *declared {
			return fmt.Errorf("core entity %q declares %d records but contains %d", name, *declared, actual)
		}
	}
	if len(seen) != len(counts) {
		return fmt.Errorf("archive contains undeclared core record streams")
	}
	return nil
}
