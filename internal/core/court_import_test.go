package core

import (
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestCourtImportUsesMultipartCSRF(t *testing.T) {
	if !courtImportFormPath("/calendar/court-proposals/import") {
		t.Fatal("calendar drop is not a multipart CSRF form")
	}
	if !courtImportFormPath("/matters/01a1c38b-0000-7000-8000-000000000001/court-proposals/import") {
		t.Fatal("matter drop is not a multipart CSRF form")
	}
	if courtImportFormPath("/calendar/court-proposals") || courtImportFormPath("/matters/x/files") {
		t.Fatal("unrelated paths were treated as court uploads")
	}
}

func TestCourtReadersDoNotInventAnAttorneyRole(t *testing.T) {
	staff := domain.ID("019b6968-4600-7003-8000-0000000000aa")
	missing := domain.ID("019b6968-4600-7003-8000-0000000000bb")
	got := courtNoticeReaders([]person{{ID: staff, Roles: []domain.Role{domain.RoleStaff}}})
	if len(got) != 1 || got[0].UserID != staff || got[0].HasRole(domain.RoleAttorney) {
		t.Fatalf("readers: %+v", got)
	}
	for _, person := range got {
		if person.UserID == missing {
			t.Fatal("a responsible attorney missing from the lookup was added")
		}
	}
}
