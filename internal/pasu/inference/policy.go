// Package inference holds Pasu's named-route policy. A configured connection is
// not permission: each attempted dispatch checks the live registry and grants.
package inference

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/netpolicy"
)

type Provider string

const (
	OpenAI     Provider = "openai"
	Anthropic  Provider = "anthropic"
	Compatible Provider = "openai_compatible"
	Local      Provider = "local"
	// Harness is an account signed in on the provider's website through one of the
	// programs in internal/harness. EndpointID names the program and the account's provider.
	Harness Provider = "harness"
)

type Operation string

const (
	Chat     Operation = "chat"
	BotStage Operation = "bot_stage"
	// Automation is work that no person is waiting on in a chat: Doc Tender, court
	// notices, speech and modules.
	Automation Operation = "automation"
)

// AnyModel in an approval covers every model of the connection. The administrator gives it
// with one choice on the connection. It is never a model that a request can name.
const AnyModel = "*"

const (
	noRevision        = uint64(0)
	initialRevision   = domain.PasuEmptyRegistryRevision
	maxClientRevision = uint64(1<<53 - 1)
)

func validRevision(rev uint64) bool { return rev > noRevision && rev <= maxClientRevision }

func nextRevision(before, after uint64) bool {
	return validRevision(after) && (before == noRevision && after == initialRevision || validRevision(before) && after == before+initialRevision)
}

type DataClass string

const (
	General   DataClass = "general"
	Protected DataClass = "protected"
)

type Marker string

const (
	Unknown    Marker = "unknown"
	Private    Marker = "local_private"
	ZDR        Marker = "zdr_verified"
	NoTraining Marker = "no_training_retention_applies"
	OtherTerms Marker = "other_approved_terms"
)

var (
	ErrConfig   = errors.New("invalid inference registry")
	ErrDenied   = errors.New("inference route is not approved for this request")
	ErrProvider = errors.New("approved inference provider did not return a usable answer")
	// ErrDeclined and ErrNoCredit come with ErrProvider when the provider said that much.
	ErrDeclined = errors.New("the provider declined this request")
	ErrNoCredit = errors.New("the provider's account has no quota or billing for this model")
)

// Connection stores no secrets; the server resolves CredentialRef in existing
// sealed storage. A revision binds an approval to unchanged connection settings.
type Connection struct {
	ID               string
	Revision         uint64
	Provider         Provider
	EndpointID       string
	BaseURL          string
	AllowPrivateHTTP bool `json:",omitempty"`
	AccountID        string
	CredentialRef    string
	Mode             string // "api_key", "local" or "sign_in".
	Enabled          bool
}

// Key is the canonical selected model/operation on a named connection. It is
// never inferred from a vendor name or a display label.
type Key struct {
	ConnectionID       string    `json:"connection_id"`
	ConnectionRevision uint64    `json:"connection_revision"`
	Model              string    `json:"model"`
	Operation          Operation `json:"operation"`
}

// Conditions are paired with a verified exact-route attestation. Unknown
// training and retention are distinct from claims of no training and zero.
type Conditions struct {
	PrivateProcessing bool   `json:"private_processing"`
	Training          string `json:"training"`  // "allowed", "not_allowed", or "unknown".
	Retention         string `json:"retention"` // "zero", "limited", "applies", or "unknown".
	RetentionDays     uint   `json:"retention_days"`
	Exclusion         bool   `json:"exclusion"` // The selected operation has a feature-specific exception.
}

// UnmarshalJSON rejects omitted and null decisions rather than treating
// a missing exception or private-processing attestation as false.
func (c *Conditions) UnmarshalJSON(raw []byte) error {
	var v struct {
		Private   *bool   `json:"private_processing"`
		Training  *string `json:"training"`
		Retention *string `json:"retention"`
		Days      *uint   `json:"retention_days"`
		Exclusion *bool   `json:"exclusion"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&v); err != nil || v.Private == nil || v.Training == nil || v.Retention == nil || v.Days == nil || v.Exclusion == nil {
		return ErrConfig
	}
	*c = Conditions{PrivateProcessing: *v.Private, Training: *v.Training, Retention: *v.Retention, RetentionDays: *v.Days, Exclusion: *v.Exclusion}
	return nil
}

type Evidence struct {
	Route       Key        `json:"route"`
	EndpointID  string     `json:"endpoint_id"`
	AccountID   string     `json:"account_id"`
	Revision    uint64     `json:"revision"`
	Source      string     `json:"source"` // "admin"; reporting evidence does not grant access.
	Verifier    domain.ID  `json:"verifier"`
	ReferenceID string     `json:"reference_id"` // Opaque local reference, never contract text or URL.
	CheckedAt   time.Time  `json:"checked_at"`
	EffectiveAt time.Time  `json:"effective_at"`
	ExpiresAt   time.Time  `json:"expires_at"`
	Conditions  Conditions `json:"conditions"`
}

// Equal compares evidence by instant rather than time zone representation.
func (e *Evidence) Equal(other *Evidence) bool {
	if e == nil || other == nil {
		return e == other
	}
	a, b := *e, *other
	a.CheckedAt, a.EffectiveAt, a.ExpiresAt = a.CheckedAt.UTC(), a.EffectiveAt.UTC(), a.ExpiresAt.UTC()
	b.CheckedAt, b.EffectiveAt, b.ExpiresAt = b.CheckedAt.UTC(), b.EffectiveAt.UTC(), b.ExpiresAt.UTC()
	return a == b
}

func (e Evidence) validShape() bool {
	training := e.Conditions.Training
	retention := e.Conditions.Retention
	return opaque(e.Route.ConnectionID) && validRevision(e.Route.ConnectionRevision) && ValidModelID(e.Route.Model) && knownOperation(e.Route.Operation) &&
		validRevision(e.Revision) && opaque(e.EndpointID) && opaque(e.AccountID) && opaque(e.ReferenceID) &&
		!e.EffectiveAt.IsZero() && !e.ExpiresAt.IsZero() && e.ExpiresAt.After(e.EffectiveAt) &&
		(training == "allowed" || training == "not_allowed" || training == "unknown") &&
		(retention == "zero" || retention == "limited" || retention == "applies" || retention == "unknown") &&
		(retention == "limited") == (e.Conditions.RetentionDays > uint(noRevision))
}

type Approval struct {
	Route          Key       `json:"route"`
	Revision       uint64    `json:"revision"`
	Approved       bool      `json:"approved"`
	AllowGeneral   bool      `json:"allow_general"`
	AllowProtected bool      `json:"allow_protected"`
	Evidence       *Evidence `json:"evidence,omitempty"`
}

// UnmarshalJSON distinguishes explicit denied grants from omitted/null
// fields in the admin and backup registry.
func (a *Approval) UnmarshalJSON(raw []byte) error {
	var v struct {
		Route          Key             `json:"route"`
		Revision       uint64          `json:"revision"`
		Approved       *bool           `json:"approved"`
		AllowGeneral   *bool           `json:"allow_general"`
		AllowProtected *bool           `json:"allow_protected"`
		Evidence       json.RawMessage `json:"evidence"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&v); err != nil || v.Approved == nil || v.AllowGeneral == nil || v.AllowProtected == nil {
		return ErrConfig
	}
	var evidence *Evidence
	if len(v.Evidence) != 0 {
		val := json.NewDecoder(bytes.NewReader(v.Evidence))
		val.DisallowUnknownFields()
		if err := val.Decode(&evidence); err != nil || evidence == nil {
			return ErrConfig
		}
	}
	*a = Approval{Route: v.Route, Revision: v.Revision, Approved: *v.Approved, AllowGeneral: *v.AllowGeneral, AllowProtected: *v.AllowProtected, Evidence: evidence}
	return nil
}

// Registry is a fully validated read snapshot. Reload from authoritative
// storage before each attempted dispatch instead of caching policy decisions.
type Registry struct {
	Revision    uint64
	Connections []Connection
	Approvals   []Approval
	// Names are the connections' names on screen. A new name changes no route.
	Names map[string]string `json:",omitempty"`
	// Jobs says which connection and model does which job. An empty Job waits for a new
	// choice: the connection that did it was removed.
	Jobs map[string]Job `json:",omitempty"`
}

// Job is the administrator's choice for one job. It names no revision: a new key or a new
// sign-in on the same connection keeps its jobs.
type Job struct {
	ConnectionID string `json:"connection_id"`
	Model        string `json:"model"`
	Effort       string `json:"effort"`
}

// Receipt contains only server-defined routing metadata, never the URL,
// credential reference, prompt, response or raw provider failure.
type Receipt struct {
	ConnectionID       string    `json:"connection_id"`
	EndpointID         string    `json:"endpoint_id"`
	AccountID          string    `json:"account_id"`
	Model              string    `json:"model"`
	Operation          Operation `json:"operation"`
	Provider           Provider  `json:"provider"`
	PolicyRevision     uint64    `json:"policy_revision"`
	ConnectionRevision uint64    `json:"connection_revision"`
	ApprovalRevision   uint64    `json:"approval_revision"`
	Marker             Marker    `json:"marker"`
	EvidenceRevision   uint64    `json:"evidence_revision,omitzero"`
	EvidenceRef        string    `json:"evidence_ref,omitzero"`
	EvidenceSource     string    `json:"evidence_source,omitzero"`
	EvidenceCheckedAt  time.Time `json:"evidence_checked_at,omitzero"`
	EvidenceExpiresAt  time.Time `json:"evidence_expires_at,omitzero"`
	RetentionDays      uint      `json:"retention_days,omitzero"`
	// AnyModel marks a route that the administrator opened for the whole connection.
	AnyModel bool `json:"any_model,omitzero"`
}

func opaque(s string) bool {
	if s == "" || len(s) > domain.PasuInferenceReferenceMaxBytes {
		return false
	}
	for _, ch := range s {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || strings.ContainsRune("-_.", ch)) {
			return false
		}
	}
	return s != "." && s != ".."
}

func ValidModelID(s string) bool {
	return s != "" && len(s) <= domain.PasuInferenceModelMaxBytes && strings.IndexFunc(s, func(ch rune) bool {
		return unicode.IsControl(ch) || unicode.IsSpace(ch)
	}) == -1
}

func knownOperation(op Operation) bool {
	return op == Chat || op == BotStage || op == Automation
}

var privateTailnet = netip.MustParsePrefix("100.64.0.0/10")
var privateTailnetV6 = netip.MustParsePrefix("fd7a:115c:a1e0::/48")

// LocalIP checks a numeric private endpoint address. Link-local and metadata
// ranges are never valid even if an administrator entered them.
func LocalIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsValid() && (ip.IsLoopback() || ip.IsPrivate() || LocalTailnetIP(ip))
}

// LocalDNSName accepts a private Tailscale node's certificate hostname.
// Its resolved peers still need to be verified and pinned by transport.
func LocalDNSName(name string) bool {
	name = strings.ToLower(name)
	prefix, ok := strings.CutSuffix(name, ".ts.net")
	node, tailnet, split := strings.Cut(prefix, ".")
	return ok && split && node != "" && tailnet != "" && !strings.Contains(tailnet, ".") &&
		opaque(node) && opaque(tailnet) && !strings.ContainsAny(prefix, "_")
}

func LocalTailnetIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return privateTailnet.Contains(ip) || privateTailnetV6.Contains(ip)
}

// AllowsLocalHTTP is limited to loopback or an explicitly approved private network.
// The transport must also vet every resolved address before dialing.
func (c Connection) AllowsLocalHTTP(u *url.URL) bool {
	if c.Provider != Local || u.Scheme != "http" {
		return false
	}
	if strings.EqualFold(u.Hostname(), "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil {
		return c.AllowPrivateHTTP && LocalDNSName(u.Hostname())
	}
	return ip.Zone() == "" && LocalIP(ip) && (ip.Unmap().IsLoopback() || c.AllowPrivateHTTP)
}

// LocalAddress reports whether BaseURL is a server on the firm's own network.
func (c Connection) LocalAddress() bool {
	c.ID, c.AccountID, c.EndpointID, c.Revision, c.CredentialRef = "new", "new", "new", initialRevision, ""
	return c.Provider == Local && c.valid()
}

func (c Connection) valid() bool {
	if !opaque(c.ID) || len(c.ID) > domain.PasuConnectionNameMaxBytes || !validRevision(c.Revision) || !opaque(c.EndpointID) || !opaque(c.AccountID) {
		return false
	}
	if c.Provider == Harness {
		return c.Mode == "sign_in" && c.BaseURL == "" && c.CredentialRef == "" && !c.AllowPrivateHTTP
	}
	u, err := url.Parse(c.BaseURL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" {
		return false
	}
	ip, addrErr := netip.ParseAddr(u.Hostname())
	if c.Provider == Local {
		hostOK := addrErr == nil && ip.Zone() == "" && LocalIP(ip) || addrErr != nil && LocalDNSName(u.Hostname())
		return c.Mode == "local" && (hostOK || strings.EqualFold(u.Hostname(), "localhost")) && strings.TrimSuffix(u.Path, "/") == "/v1" &&
			(u.Scheme == "https" || c.AllowsLocalHTTP(u)) && (c.CredentialRef == "" || opaque(c.CredentialRef))
	}
	if addrErr == nil && (ip.Zone() != "" || !netpolicy.PublicIP(net.IP(ip.AsSlice()))) {
		return false
	}
	if c.Mode != "api_key" || u.Scheme != "https" || c.Enabled && !opaque(c.CredentialRef) || !c.Enabled && c.CredentialRef != "" {
		return false
	}
	switch c.Provider {
	case OpenAI:
		return u.Host == "api.openai.com" && u.Path == "/v1"
	case Anthropic:
		return u.Host == "api.anthropic.com" && u.Path == "/v1"
	case Compatible:
		return true
	default:
		return false
	}
}

// Validate rejects a malformed registry or duplicate identity. Old/mismatched
// evidence is not valid permission; Evaluate converts it to Unknown.
func (r Registry) Validate() error {
	if !validRevision(r.Revision) {
		return ErrConfig
	}
	connections := make(map[string]Connection, len(r.Connections))
	for _, c := range r.Connections {
		if !c.valid() || connections[c.ID].ID != "" {
			return ErrConfig
		}
		connections[c.ID] = c
	}
	routes := make(map[Key]struct{}, len(r.Approvals))
	for _, a := range r.Approvals {
		k := a.Route
		connection := connections[k.ConnectionID]
		retired := connection.Revision > k.ConnectionRevision && !a.Approved && !a.AllowGeneral && !a.AllowProtected &&
			a.Evidence != nil && a.Evidence.Route == k
		if (connection.Revision != k.ConnectionRevision && !retired) || k.ConnectionRevision == noRevision ||
			!validRevision(a.Revision) || !ValidModelID(k.Model) || !knownOperation(k.Operation) || a.Evidence != nil && !a.Evidence.validShape() {
			return ErrConfig
		}
		if _, exists := routes[k]; exists {
			return ErrConfig
		}
		routes[k] = struct{}{}
	}
	for id, name := range r.Names {
		if connections[id].ID == "" || !ValidName(name) {
			return ErrConfig
		}
	}
	for job, v := range r.Jobs {
		if v == (Job{}) && opaque(job) {
			continue
		}
		if !opaque(job) || connections[v.ConnectionID].ID == "" || !ValidModelID(v.Model) || v.Model == AnyModel || v.Effort != "" && !ValidEffort(v.Effort) {
			return ErrConfig
		}
	}
	return nil
}

// ValidName checks a connection's name on screen.
func ValidName(s string) bool {
	return s != "" && s == strings.TrimSpace(s) && len(s) <= domain.PasuConnectionNameMaxBytes && strings.IndexFunc(s, unicode.IsControl) == -1
}

// Name is what a person sees for a connection.
func (r Registry) Name(id string) string {
	if name := r.Names[id]; name != "" {
		return name
	}
	return id
}

// ClientFiles reports whether anything on a connection may read client files: the whole
// connection, or a single model that was approved for it before.
func (r Registry) ClientFiles(c Connection) bool {
	return slices.ContainsFunc(r.Approvals, func(a Approval) bool {
		return a.Route.ConnectionID == c.ID && a.Route.ConnectionRevision == c.Revision && a.Approved && a.AllowProtected
	})
}

func (e *Evidence) marker(now time.Time, k Key, c Connection) Marker {
	if e == nil || e.Route != k || e.EndpointID != c.EndpointID || e.AccountID != c.AccountID ||
		e.Revision == noRevision || e.Source != "admin" || e.Verifier.IsZero() || !opaque(e.ReferenceID) ||
		now.IsZero() || e.CheckedAt.IsZero() || e.EffectiveAt.IsZero() || e.ExpiresAt.IsZero() ||
		e.CheckedAt.After(now) || now.Before(e.EffectiveAt) || !now.Before(e.ExpiresAt) || e.Conditions.Exclusion {
		return Unknown
	}
	v := e.Conditions
	if v.Training != "allowed" && v.Training != "not_allowed" && v.Training != "unknown" {
		return Unknown
	}
	if v.Retention != "zero" && v.Retention != "limited" && v.Retention != "applies" && v.Retention != "unknown" ||
		(v.Retention == "limited") != (v.RetentionDays > uint(noRevision)) {
		return Unknown
	}
	// Explicitly contradictory retained/used training data cannot attest zero.
	if v.Retention == "zero" && v.Training == "allowed" {
		return Unknown
	}
	if v.PrivateProcessing {
		// Only the numeric Local adapter can assert private infrastructure;
		// an Internet endpoint does not become private via its provider label.
		if c.Provider != Local {
			return Unknown
		}
		return Private
	}
	if v.Retention == "zero" && v.Training == "not_allowed" {
		return ZDR
	}
	if v.Training == "not_allowed" && (v.Retention == "limited" || v.Retention == "applies") {
		return NoTraining
	}
	if v.Training != "unknown" || v.Retention != "unknown" {
		return OtherTerms
	}
	return Unknown
}

// Evaluate matches an exact named route. General traffic still needs explicit
// approval; protected traffic also requires current private or verified ZDR
// processing. Role and scope access are checked by the caller's current grant.
func (r Registry) Evaluate(k Key, class DataClass, now time.Time) (Connection, Receipt, error) {
	if (class != General && class != Protected) || k.Model == AnyModel || r.Validate() != nil {
		return Connection{}, Receipt{}, ErrDenied
	}
	whole := k
	whole.Model = AnyModel
	for _, c := range r.Connections {
		if c.ID != k.ConnectionID || c.Revision != k.ConnectionRevision || !c.Enabled {
			continue
		}
		for _, a := range r.Approvals {
			if a.Route != k && a.Route != whole || !a.Approved || class == General && !a.AllowGeneral ||
				class == Protected && !a.AllowProtected {
				continue
			}
			m := a.Evidence.marker(now, a.Route, c)
			if a.Route == whole {
				// One choice covers the connection: the administrator decides whether it may
				// read client files. A server on the firm's own network is marked private.
				if c.Provider == Local {
					m = Private
				}
			} else if class == Protected && m != Private && m != ZDR {
				continue // the terms no longer hold; the whole connection may still be open
			}
			rec := Receipt{ConnectionID: c.ID, EndpointID: c.EndpointID, AccountID: c.AccountID,
				Model: k.Model, Operation: k.Operation, Provider: c.Provider, PolicyRevision: r.Revision,
				ConnectionRevision: c.Revision, ApprovalRevision: a.Revision, Marker: m, AnyModel: a.Route == whole}
			if m != Unknown && a.Evidence != nil {
				e := a.Evidence
				rec.EvidenceRevision, rec.EvidenceRef = e.Revision, e.ReferenceID
				rec.EvidenceSource, rec.EvidenceCheckedAt, rec.EvidenceExpiresAt = e.Source, e.CheckedAt.UTC(), e.ExpiresAt.UTC()
				rec.RetentionDays = e.Conditions.RetentionDays
			}
			return c, rec, nil
		}
	}
	return Connection{}, Receipt{}, ErrDenied
}

// ValidateChange enforces monotonically increasing policy and connection
// revisions; keeping an identity while changing endpoint or credential binding
// invalidates old route approvals. The owner saves the change atomically with
// comparing the prior registry revision.
func ValidateChange(principal domain.Principal, old, next Registry) error {
	if principal.UserID.IsZero() || !principal.HasRole(domain.RoleAdmin) {
		return ErrDenied
	}
	if !nextRevision(old.Revision, next.Revision) || next.Validate() != nil {
		return ErrConfig
	}
	connections := make(map[string]Connection, len(old.Connections))
	for _, before := range old.Connections {
		connections[before.ID] = before
	}
	for _, after := range next.Connections {
		before := connections[after.ID]
		if before != after && !nextRevision(before.Revision, after.Revision) {
			return ErrConfig
		}
	}
	approvals := make(map[Key]Approval, len(old.Approvals))
	for _, before := range old.Approvals {
		approvals[before.Route] = before
	}
	for _, after := range next.Approvals {
		before := approvals[after.Route]
		a, b := before, after
		a.Evidence, b.Evidence = nil, nil
		sameEvidence := before.Evidence.Equal(after.Evidence)
		if (a != b || !sameEvidence) && !nextRevision(before.Revision, after.Revision) {
			return ErrConfig
		}
		if after.Evidence != nil && !sameEvidence {
			var oldRev uint64
			if before.Evidence != nil {
				oldRev = before.Evidence.Revision
			}
			if !nextRevision(oldRev, after.Evidence.Revision) {
				return ErrConfig
			}
		}
	}
	return nil
}
