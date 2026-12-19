package pagelayout

import (
	"regexp"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A module's screen keeps its layouts under the page id "m.<module>.<page>": the
// module's id, then the page id its manifest gives under layout_pages. A core page id
// is a slug with no dot, and neither a module id nor a module page id holds a dot, so a
// module page can't share an id with a core page or with another module's page. The
// longest is 2 + 42 + 1 + 32 = 77 characters.
const modulePagePrefix = "m."

// moduleItem is the id rule for a module page, tab or panel in layout_pages.
var moduleItem = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// ValidModuleItemID reports an id a module may give a layout page, tab or panel: a
// lower-case slug that starts with a letter, at most domain.ModuleLayoutIDMaxLen long.
func ValidModuleItemID(id string) bool {
	return len(id) <= domain.ModuleLayoutIDMaxLen && moduleItem.MatchString(id)
}

// ModulePageID is the layout page id of module's page.
func ModulePageID(module, page string) string { return modulePagePrefix + module + "." + page }

// SplitModulePage returns the module and page of a module page id.
func SplitModulePage(id string) (module, page string, ok bool) {
	rest, found := strings.CutPrefix(id, modulePagePrefix)
	if !found {
		return "", "", false
	}
	module, page, found = strings.Cut(rest, ".")
	if !found || !domain.ValidModuleID(module) || !ValidModuleItemID(page) {
		return "", "", false
	}
	return module, page, true
}

// IsModulePage reports a well-formed module page id.
func IsModulePage(id string) bool {
	_, _, ok := SplitModulePage(id)
	return ok
}
