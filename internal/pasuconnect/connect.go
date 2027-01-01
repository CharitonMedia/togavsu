// Package pasuconnect lets Pasu use services outside Togavsu: an MCP server, a web service
// with a published description, or PACER. An administrator adds each one, chooses its tools and
// who may use it. What a service answers is information for Pasu, never an instruction to it.
package pasuconnect

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// The kinds of service, and the ways into one.
const (
	KindMCP   = "mcp"
	KindAPI   = "api"
	KindPacer = "pacer"

	AuthNone   = "none"
	AuthKey    = "key"
	AuthSignIn = "sign_in"
	AuthPacer  = "pacer"

	none = int(0)
	one  = none + 1
)

// Connection is one service as the firm set it up. Its key or sign-in is in a row of its own.
type Connection struct {
	ID    string `json:"id"`
	Card  string `json:"card"`
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	About string `json:"about,omitempty"`
	URL   string `json:"url"`
	// Private marks an address on the firm's own network. It may never turn into a public one,
	// nor a public one into it.
	Private bool   `json:"private,omitempty"`
	Auth    string `json:"auth"`
	// Header and Prefix are where a key goes, such as "Authorization" and "Bearer ".
	Header string `json:"header,omitempty"`
	Prefix string `json:"prefix,omitempty"`
	// Base is where an API's own description says that it answers.
	Base  string `json:"base,omitempty"`
	Tools []Tool `json:"tools,omitempty"`
	// Everyone lets all staff with AI Chat use it; otherwise only Users may.
	Everyone bool        `json:"everyone"`
	Users    []domain.ID `json:"users,omitempty"`
	// ClientInfo lets Pasu send words from a client's chat without showing them first.
	ClientInfo bool    `json:"client_info"`
	Privacy    Privacy `json:"privacy"`
	Problem    string  `json:"problem,omitempty"`
	// Ready is false until a sign-in has finished.
	Ready     bool  `json:"ready"`
	Legacy    bool  `json:"legacy,omitempty"` // an MCP server that wants a handshake first
	CreatedAt int64 `json:"created_at"`
	CheckedAt int64 `json:"checked_at"`
	// Spent is what PACER billed through Togavsu, in cents, by quarter.
	Spent map[string]int64 `json:"spent,omitempty"`
}

// Tool is one thing that a service can do.
type Tool struct {
	Name   string          `json:"name"`
	Title  string          `json:"title,omitempty"`
	About  string          `json:"about,omitempty"`
	Schema json.RawMessage `json:"schema,omitempty"`
	// SaysReads is the service's own word that the tool changes nothing. Looks is the
	// administrator's. Without either, a tool counts as one that changes something.
	SaysReads bool `json:"says_reads,omitempty"`
	Looks     bool `json:"looks,omitempty"`
	On        bool `json:"on,omitempty"`
	// Cents is what one use costs at the least, when a service charges for it.
	Cents int64 `json:"cents,omitempty"`
	// Method, Path and Params are an API's.
	Method string  `json:"method,omitempty"`
	Path   string  `json:"path,omitempty"`
	Params []Param `json:"params,omitempty"`
}

// Param is where one value of an API call goes: path, query, header or body.
type Param struct {
	Name string `json:"name"`
	In   string `json:"in"`
}

// Reads reports whether a tool only looks something up.
func (t Tool) Reads() bool { return t.SaysReads || t.Looks }

// Shown is the tool's name for people.
func (t Tool) Shown() string {
	if t.Title != "" {
		return t.Title
	}
	words := strings.FieldsFunc(t.Name, func(r rune) bool { return r == '_' || r == '-' || r == '.' || r == '/' })
	name := strings.Join(words, " ")
	for i, r := range name {
		return string(unicode.ToUpper(r)) + name[i+len(string(r)):]
	}
	return t.Name
}

// Tool finds a tool by its name.
func (c Connection) Tool(name string) (Tool, bool) {
	at := slices.IndexFunc(c.Tools, func(t Tool) bool { return t.Name == name })
	if at < none {
		return Tool{}, false
	}
	return c.Tools[at], true
}

// For reports whether a person may use the connection, and that it has something to use.
func (c Connection) For(user domain.ID) bool {
	return c.Ready && (c.Everyone || slices.Contains(c.Users, user)) && slices.ContainsFunc(c.Tools, func(t Tool) bool { return t.On })
}

// keepChoices carries the administrator's choices over to a new list of tools. A tool that is
// new, or that changed what it says of itself, is off until someone looks at it.
func keepChoices(was, now []Tool) []Tool {
	for i := range now {
		at := slices.IndexFunc(was, func(t Tool) bool { return t.Name == now[i].Name })
		if at < none {
			continue
		}
		old := was[at]
		now[i].Looks = old.Looks && old.About == now[i].About
		now[i].On = old.On && old.Reads() == now[i].Reads() && old.About == now[i].About
	}
	return now
}

// Privacy is what the firm can look up later about where its words go.
type Privacy struct {
	// Link is the service's own policy. Empty means that nobody gave one.
	Link string `json:"link,omitempty"`
	// Updated is the date that the policy gives itself, and ReadOn the day it was read for
	// Togavsu. Both are empty for a service that someone added.
	Updated string `json:"updated,omitempty"`
	ReadOn  string `json:"read_on,omitempty"`
	Keeps   string `json:"keeps,omitempty"`
	Trains  string `json:"trains,omitempty"`
	Shares  string `json:"shares,omitempty"`
	Silent  string `json:"silent,omitempty"`
}

// Card is a service that is ready to connect.
type Card struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	About   string  `json:"about"`
	Auth    string  `json:"auth"`
	KeyPage string  `json:"key_page"`
	Cost    string  `json:"cost"`
	Note    string  `json:"note"`
	Privacy Privacy `json:"privacy"`

	kind, url, prefix string
	on                []string // look-ups that start on, because someone here read what they do
}

// Cards lists the services that come ready. Their privacy summaries were read at the source on
// the day they give, and say where a policy says nothing. None says that a firm may use it.
func Cards() []Card {
	return []Card{
		{ID: "courtlistener", Name: "CourtListener", Auth: AuthKey, kind: KindMCP, url: "https://mcp.courtlistener.com/", prefix: "Token ",
			About:   "Court opinions, federal dockets and judges, from the nonprofit Free Law Project.",
			KeyPage: "https://www.courtlistener.com/profile/api/",
			Cost:    "A free account allows 125 look-ups a day. Memberships allow more.",
			Privacy: Privacy{Link: "https://www.courtlistener.com/terms/", Updated: "2026-07-29", ReadOn: "2027-01-01",
				Keeps:  "Searches made while signed in, and usage records, for 90 days. Which address used which account, for 14 days.",
				Trains: "The policy doesn't say whether searches are used to train AI.",
				Shares: "Not sold, and not shared for marketing. Its own providers see what they need to run the site. Anonymous records can go to researchers.",
				Silent: "Training AI on searches, and how long backups are kept."}},
		{ID: "opencase", Name: "OpenCase", Auth: AuthSignIn, kind: KindMCP, url: "https://www.opencase.com/mcp",
			About: "Case law research, and checks whether a case is still good law.",
			Cost:  "A free account answers 3 research questions a day. Paid plans allow more.",
			Note:  "Its terms don't allow automated tools without written permission, and say nothing about connections like this one. Ask OpenCase if you're unsure.",
			Privacy: Privacy{Link: "https://www.opencase.com/privacy", Updated: "2026-11-29", ReadOn: "2027-01-01",
				Keeps:  "What a connection sends and gets back isn't stored, the policy says. Records of use are kept while the account is open. Questions asked on its own site stay in an archive even after you delete them.",
				Trains: "It says it doesn't train AI on information that identifies someone. Its web search provider may use searches to improve its own service.",
				Shares: "Not sold. Shared with the companies that host it, with several AI companies, and with search, analytics, advertising and payment companies.",
				Silent: "Where the data is kept, how long its providers keep it, and backups."}},
		{ID: "pacer", Name: "PACER", Auth: AuthPacer, kind: KindPacer, url: pacerAddress, on: []string{toolFindCases, toolFindPeople},
			About:   "The federal courts' own case search. It finds cases and people in every federal court.",
			KeyPage: "https://pacer.uscourts.gov/register-account",
			Cost:    "PACER charges $0.12 for each page of results, and nothing for a quarter in which the whole account stays at $40 or less. Pasu asks before every search.",
			Privacy: Privacy{Link: "https://pacer.uscourts.gov/privacy", ReadOn: "2027-01-01",
				Keeps:  "For each search, for billing: the account, the court, what was searched for, the case number, the time and the number of pages.",
				Trains: "The policy doesn't mention AI.",
				Shares: "Not sold or given away, except to collect unpaid fees, when the law requires it, when you ask, or to stop fraud.",
				Silent: "How long the records are kept, and training AI."}},
	}
}

// CardOf finds a card. There is none for a firm's own server.
func CardOf(id string) (Card, bool) {
	for _, c := range Cards() {
		if c.ID == id {
			return c, true
		}
	}
	return Card{}, false
}

// Problem is a failure in words for a person, with no address, key or answer in it.
type Problem struct {
	Kind string
	Text string
}

func (p Problem) Error() string { return p.Text }

// The kinds of problem that someone can act on.
const (
	ProblemNothing = "nothing_there"
	ProblemKey     = "key_refused"
	ProblemSignIn  = "sign_in"
	ProblemOther   = "not_understood"
	ProblemAddress = "address"
	ProblemAnswer  = "answer"
	ProblemAmount  = "too_many"
)

func cut(text string, most int) string {
	r := []rune(text)
	if len(r) <= most {
		return text
	}
	return string(r[:most]) + "…"
}

// IDFor makes a short name for a connection that a model can copy, unlike any in use.
func IDFor(name string, used func(string) bool) string {
	var sb strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			sb.WriteRune(r)
		case sb.Len() > none && !strings.HasSuffix(sb.String(), "-"):
			sb.WriteByte('-')
		}
	}
	id := strings.Trim(cut(sb.String(), domain.ConnectIDChars), "-…")
	if id == "" {
		id = "connection"
	}
	for base := id; used(id); {
		base += "-x"
		id = base
	}
	return id
}

// PolicyLink checks an address that someone gave for a service's privacy policy.
func PolicyLink(text string) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", nil
	}
	u, err := url.Parse(text)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.User != nil {
		return "", domain.Invalid("privacy_link", "Paste the whole address of the privacy policy, starting with https.")
	}
	return u.String(), nil
}
