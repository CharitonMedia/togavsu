package core

import "testing"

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
