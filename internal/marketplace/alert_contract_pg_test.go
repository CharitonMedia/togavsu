package marketplace_test

import (
	"encoding/json"
	"os"
	"regexp"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/marketplace"
)

// Read the migrated database constraint so adding a storable kind without
// publishing it fails even if the test's list of Go constants was not updated.
func TestPGModuleAlertKindsMatchPublishedContract(t *testing.T) {
	database := appDB(t)
	var constraint string
	if err := database.QueryRow(`SELECT pg_get_constraintdef(oid) FROM pg_constraint
		WHERE conrelid='module_alerts'::regclass AND conname='module_alerts_kind_check'`).Scan(&constraint); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("../../api/openapi/v1/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct {
					Enum []string
				}
			}
		}
	}
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	published := map[string]bool{}
	for _, kind := range spec.Components.Schemas["ModuleAlert"].Properties["kind"].Enum {
		published[kind] = true
	}
	stored := regexp.MustCompile(`'([^']+)'`).FindAllStringSubmatch(constraint, -1)
	if len(stored) == 0 {
		t.Fatalf("no stored kinds found in %q", constraint)
	}
	for _, match := range stored {
		if !published[match[1]] {
			t.Errorf("database allows alert kind %q missing from published ModuleAlert", match[1])
		}
	}
	for _, kind := range []string{marketplace.KindFlag, marketplace.KindPull, marketplace.KindMalware, marketplace.KindRestore} {
		if !published[kind] {
			t.Errorf("core alert kind %q missing from published ModuleAlert", kind)
		}
	}
}
