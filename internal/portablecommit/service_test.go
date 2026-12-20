package portablecommit

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestNewRequiresTransactionDependencies(t *testing.T) {
	if _, err := New(nil, nil, nil, nil, nil, nil); err == nil {
		t.Fatal("missing dependencies were accepted")
	}
}

func TestProjectionRefusesUnsupportedFields(t *testing.T) {
	ok := []byte(`{"id":"c1","kind":"person","full_name":"Ada","archived":false}`)
	if _, err := decodeProjection("c1", ok); err != nil {
		t.Fatal(err)
	}
	emptyMetadata := []byte(`{"id":"c1","kind":"person","full_name":"Ada","created_by":"","created_module_id":"","created_workflow_id":"","custom_fields":[]}`)
	if _, err := decodeProjection("c1", emptyMetadata); err != nil {
		t.Fatalf("empty export metadata: %v", err)
	}
	for _, raw := range []string{
		`{"id":"c1","kind":"person","full_name":"Ada","custom_fields":[{"definition_id":"field-1","value":"x"}]}`,
		`{"id":"c1","kind":"person","full_name":"Ada","created_by":"user-1"}`,
		`{"id":"c1","kind":"person","full_name":"Ada","created_module_id":"mod"}`,
		`{"id":"c1","kind":"person","full_name":"Ada","created_workflow_id":"wf"}`,
		`{"id":"c1","kind":"person","full_name":"Ada","history":{"reason":"unavailable_source"}}`,
		`{"id":"c1","kind":"person","full_name":"Ada","display_name":"Ada"}`,
		`{"id":"c1","kind":"person","full_name":"Ada","emails":[{"id":"e1","email":"a@example.test","effective_to":"2026-02-01"}]}`,
		`{"id":"c1","kind":"person","full_name":"Ada","emails":[{"id":"e1","email":"a@example.test","primary":true},{"id":"e2","email":"b@example.test","primary":true}]}`,
	} {
		if _, err := decodeProjection("c1", []byte(raw)); err != ErrUnsupported {
			t.Fatalf("accepted %s: %v", raw, err)
		}
	}
	if _, err := decodeProjection("c1", []byte(`{"id":"other","kind":"person","full_name":"Ada"}`)); err != ErrConflict {
		t.Fatalf("id mismatch: %v", err)
	}
}

// TestCommitWriterAllowsOnlyAdminCoreIntegration keeps the commit package off
// HTTP, the dashboard, and Core. The only production callers are the admin
// review wiring in Core.
func TestCommitWriterAllowsOnlyAdminCoreIntegration(t *testing.T) {
	set := token.NewFileSet()
	err := filepath.WalkDir(".", func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(set, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range file.Imports {
			pkg, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return err
			}
			switch pkg {
			case "net/http", "github.com/CharitonMedia/togavsu/internal/dashboard", "github.com/CharitonMedia/togavsu/internal/core":
				t.Fatalf("%s imports %s", path, pkg)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// These two files are the admin-only integration. Every other production
	// file under the walked trees still cannot import the writer.
	allowed := map[string]bool{
		filepath.Join("..", "core", "app.go"):             false,
		filepath.Join("..", "core", "portable_commit.go"): false,
	}
	for _, root := range []string{"../core", "../dashboard", "../portableapproval", "../portableimport"} {
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			file, err := parser.ParseFile(set, path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, imp := range file.Imports {
				pkg, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					return err
				}
				if pkg != "github.com/CharitonMedia/togavsu/internal/portablecommit" {
					continue
				}
				clean := filepath.Clean(path)
				if _, ok := allowed[clean]; !ok {
					t.Fatalf("%s imports the commit writer", path)
				}
				allowed[clean] = true
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for path, seen := range allowed {
		if !seen {
			t.Fatalf("%s is an allowed admin integration but does not import the commit writer", path)
		}
	}
}
