package modules

import (
	_ "embed"
	"encoding/json"
	"strings"
	"sync"
)

// The catalog says in plain words what each Chariton Media module does, what it works
// through, what an optional module adds to it, and how its settings read on the module's
// page. A manifest carries a setting's key, type and one label; the words, the grouping
// and the picker for it are here, so a module already installed gets them without a new
// release of it. A module or a setting the catalog doesn't know still shows, from its
// manifest.
//
//go:embed catalog.json
var catalogJSON []byte

// CatalogEntry is what the catalog knows about one module.
type CatalogEntry struct {
	Summary string `json:"summary"`
	// Group is the heading it goes under on the first-time setup page: clients, documents
	// or office. FirstStep is what is left to do once it runs, for the list on the admin page.
	Group     string `json:"group"`
	FirstStep string `json:"first_step"`
	// Option marks a module for an outside phone or texting service that many firms never
	// use. Installing everything leaves it out unless the admin picks it.
	Option bool `json:"option"`
	// WorksThrough are modules this one shows its work in. One of them has to be there;
	// the first is added when none is.
	WorksThrough    []string `json:"works_through"`
	WorksThroughWhy string   `json:"works_through_why"`
	// Extras are options, never requirements.
	Extras     []CatalogExtra `json:"extras"`
	SetupTab   string         `json:"setup_tab"`
	Settings   []catalogGroup `json:"settings"`
	FineTuning []catalogField `json:"fine_tuning"`
}

// CatalogExtra is what a module gains when any one of Modules is there too.
type CatalogExtra struct {
	Modules []string `json:"modules"`
	Adds    string   `json:"adds"`
}

type catalogGroup struct {
	Title  string         `json:"title"`
	Hint   string         `json:"hint"`
	Fields []catalogField `json:"fields"`
}

type catalogField struct {
	Key     string   `json:"key"`
	Label   string   `json:"label"`
	Help    string   `json:"help"`
	Kind    string   `json:"kind"`
	Suffix  string   `json:"suffix"`
	Options []Choice `json:"options"`
}

var catalog = sync.OnceValue(func() map[string]CatalogEntry {
	out := map[string]CatalogEntry{}
	if err := json.Unmarshal(catalogJSON, &out); err != nil {
		panic("modules: catalog.json: " + err.Error())
	}
	return out
})

// CatalogFor is the catalog's entry for a module, empty for one it doesn't know.
func CatalogFor(id string) CatalogEntry { return catalog()[id] }

// Summary is one line on what the module does: the catalog's, or the first sentence of
// the module's own guide.
func (m Manifest) Summary() string {
	if s := CatalogFor(m.ID).Summary; s != "" {
		return s
	}
	for _, pg := range m.Help.Pages {
		for _, line := range strings.Split(pg.Body, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "-") {
				continue
			}
			if first, _, ok := strings.Cut(line, ". "); ok {
				return first + "."
			}
			return line
		}
	}
	return ""
}

// CatalogOrder is the modules' ids in the order the first-time setup page lists them.
func CatalogOrder() []string {
	return []string{"intake", "client-portal", "email", "phone", "documents", "pdf", "lawpay-docuseal", "discovery", "matter-wiki",
		"todays-docket", "workflows", "quick-notes", "mileage-log", "quickbooks", "phone-zoom", "phone-google", "texting", "texting-telnyx"}
}
