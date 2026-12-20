package files_test

import (
	"context"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
)

func TestAuthorizePortableDestinationChecksAccessWithoutWriting(t *testing.T) {
	e := files.OpenTestEnv(t)
	ctx := context.Background()
	before := countRows(t, e, `SELECT count(*) FROM files`)
	if err := e.Service().AuthorizePortableDestination(ctx, e.Admin(), e.SecondMatter(), ""); err != nil {
		t.Fatal(err)
	}
	if err := e.Service().AuthorizePortableDestination(ctx, e.SecondStaff(), e.SecondMatter(), ""); err != nil {
		t.Fatalf("second staff on an existing matter: %v", err)
	}
	if err := e.Service().AuthorizePortableDestination(ctx, e.Staff(), e.OpenMatter(), ""); err != nil {
		t.Fatal(err)
	}
	if err := e.Service().AuthorizePortableDestination(ctx, e.Client(), e.SecondMatter(), ""); !isCode(err, domain.CodeForbidden) {
		t.Fatalf("client destination: %v", err)
	}
	folder, err := e.Service().CreateFolder(ctx, e.Staff(), e.OpenMatter(), "Reviewed", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Service().AuthorizePortableDestination(ctx, e.Admin(), e.OpenMatter(), folder.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.Service().AuthorizePortableDestination(ctx, e.Admin(), e.SecondMatter(), folder.ID); !isCode(err, domain.CodeValidation) {
		t.Fatalf("folder on another matter: %v", err)
	}
	if countRows(t, e, `SELECT count(*) FROM files`) != before {
		t.Fatal("destination check wrote a file")
	}
}
