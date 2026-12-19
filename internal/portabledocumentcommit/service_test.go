package portabledocumentcommit

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestNewRequiresWriterDependencies(t *testing.T) {
	if _, err := New(nil, nil, nil); err == nil {
		t.Fatal("missing dependencies were accepted")
	}
}

// TestCommitWriterHasNoRoute keeps the writer off HTTP and the dashboard.
// The only production callers are the core wiring that builds the service.
func TestCommitWriterHasNoRoute(t *testing.T) {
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
	allowed := map[string]bool{
		filepath.Join("..", "core", "app.go"):                      false,
		filepath.Join("..", "core", "portable_document_commit.go"): false,
	}
	for _, root := range []string{"../core", "../dashboard", "../portabledocumentapproval", "../portableimport", "../portabledocuments", "../files"} {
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
				if pkg != "github.com/CharitonMedia/togavsu/internal/portabledocumentcommit" {
					continue
				}
				clean := filepath.Clean(path)
				if _, ok := allowed[clean]; !ok {
					t.Fatalf("%s imports the document commit writer", path)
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
			t.Fatalf("%s is an allowed integration but does not import the document commit writer", path)
		}
	}
}
