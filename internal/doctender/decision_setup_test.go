package doctender

import (
	"bytes"
	"io/fs"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/web"
)

func TestDecisionSetupUsesOnlyActiveKeys(t *testing.T) {
	dir, err := fs.Sub(web.DocTender, "templates/doctender")
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(nil, nil, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	data := pageData{Cats: []Category{{Key: "letter", Active: true}, {Key: "old"}}}
	if err := h.Templates.ExecuteTemplate(&out, "dtp-admin-categories", data); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "data-active-key=") != 1 || !strings.Contains(out.String(), `data-active-key="letter"`) {
		t.Fatal("expected only the active letter key in setup")
	}
}
