package modules

import (
	"slices"
	"strings"
)

// Access is a module's permissions in plain words, for the page that asks for a yes. It
// covers every permission it is given: one without words of its own shows its reason.
type Access struct {
	See, Change, Also, Sites []string
	// AnyAddress is true when the module may reach any public internet address.
	AnyAddress bool
}

// accessNouns name what a permission's records are. Both contacts:read and
// contacts:write use the word for contacts.
var accessNouns = map[string]string{
	"books": "the firm's books", "calendar": "calendar", "client_access": "who can sign in to the client portal", "conflicts": "conflict checks",
	"contacts": "contacts", "deadlines": "deadlines", "doc_tender": "Doc Tender's labels", "expenses": "expenses", "files": "files",
	"firm": "firm details", "invoices": "invoices", "matters": "matters", "module_settings": "its own settings",
	"modules": "which modules you have", "notes": "matter notes", "payments": "payments", "profile": "the signed-in person's profile",
	"settings": "firm settings", "trust": "trust balances", "users": "staff names",
}

// accessPhrases are the permissions that read better as what the module does.
var accessPhrases = map[string]string{
	"ai:use":                 "Uses your AI connection",
	"contracts:call":         "Uses your other modules when you connect them",
	"contracts:provide":      "Lets your other modules use it when you connect them",
	"editor:run":             "Uses the built-in editor to make PDFs",
	"events:read":            "Notices when records change",
	"events:write":           "Adds lines to a matter's timeline",
	"files:share":            "Shares files with clients",
	"layouts:read":           "Remembers how each person arranges its screens",
	"layouts:write":          "Remembers how each person arranges its screens",
	"mail:send":              "Sends email from your firm",
	"mail:system":            "Sends account email, such as password resets",
	"module_secrets:write":   "Keeps passwords and ID numbers in locked storage",
	"notifications:write":    "Sends notices to staff",
	"public_pages:serve":     "Has web pages anyone can open without signing in",
	"webhooks:authorization": "Receives updates from an outside service",
}

// AccessOf puts perms in plain words, each said once.
func AccessOf(perms []PermissionView) Access {
	var a Access
	add := func(list *[]string, s string) {
		if s != "" && !slices.Contains(*list, s) {
			*list = append(*list, s)
		}
	}
	for _, pv := range perms {
		resource, verb, _ := strings.Cut(pv.Scope, ":")
		noun, known := accessNouns[resource]
		switch phrase := accessPhrases[pv.Scope]; {
		case pv.Network != nil:
			switch host := pv.Network.Host; {
			case pv.Network.HostSetting != "":
				add(&a.Sites, "the server you enter in its settings")
			case host == "*":
				a.AnyAddress = true
			default:
				add(&a.Sites, strings.TrimPrefix(host, "*."))
			}
		case phrase != "":
			add(&a.Also, phrase)
		case strings.HasPrefix(pv.Scope, "views:"):
			add(&a.See, "another module's lists")
		case known && (verb == "read" || verb == "directory"):
			add(&a.See, noun)
		case known && verb == "write":
			add(&a.Change, noun)
		default:
			add(&a.Also, strings.TrimSuffix(pv.Reason, "."))
		}
	}
	return a
}
