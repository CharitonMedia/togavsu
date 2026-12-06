package modules

import (
	"context"
	"encoding/json"
	"net"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
)

// NetworkEntry declares one destination. Required defaults to true; Port defaults to 443.
type NetworkEntry struct {
	Host     string `json:"host"`
	Port     int    `json:"port,omitempty"`
	Reason   string `json:"reason"`
	Required *bool  `json:"required,omitempty"`
}

func (n NetworkEntry) IsRequired() bool { return n.Required == nil || *n.Required }
func (n NetworkEntry) EffectivePort() int {
	if n.Host == "*" {
		return zero
	}
	if n.Port == zero {
		return domain.ModuleNetworkDefaultPort
	}
	return n.Port
}

// UnmarshalJSON distinguishes an omitted port from an explicitly invalid zero port.
func (n *NetworkEntry) UnmarshalJSON(raw []byte) error {
	var v struct {
		Host     string `json:"host"`
		Port     *int   `json:"port"`
		Reason   string `json:"reason"`
		Required *bool  `json:"required"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return invalid("network", "each network entry needs a host, optional port, reason and optional required flag")
	}
	*n = NetworkEntry{Host: v.Host, Reason: v.Reason, Required: v.Required}
	if v.Port != nil {
		if v.Host != "*" && (*v.Port <= zero || *v.Port > domain.ModuleNetworkMaxPort) {
			return invalid("network", "port must be from 1 to 65535")
		}
		n.Port = *v.Port
	}
	return nil
}

// EffectiveNetwork preserves the difference between absent and explicitly empty access.
func (m Manifest) EffectiveNetwork() []NetworkEntry {
	if m.Network == nil {
		return []NetworkEntry{{Host: "*", Reason: LegacyNetworkReason}}
	}
	out := append([]NetworkEntry{}, m.Network...)
	for i := range out {
		out[i].Port = out[i].EffectivePort()
	}
	return out
}

const LegacyNetworkReason = "This module does not list the internet addresses it uses."
const networkScopePrefix = "network:"

// ValidateNetwork is the shared core, kit and marketplace network validator.
func ValidateNetwork(entries []NetworkEntry) error {
	if len(entries) > domain.ModuleNetworkMaxEntries {
		return invalid("network", "at most 32 internet addresses may be listed")
	}
	seen := map[string]bool{}
	for _, n := range entries {
		if !validNetworkHost(n.Host) {
			return invalid("network", "host must be a lower-case DNS name, *.domain or *")
		}
		if n.Host != "*" && (n.Port < zero || n.Port > domain.ModuleNetworkMaxPort) {
			return invalid("network", "port must be from 1 to 65535")
		}
		if strings.TrimSpace(n.Reason) == "" || utf8.RuneCountInString(n.Reason) > marketplace.MaxNoteRunes() {
			return invalid("network", "each internet address needs a short reason")
		}
		key := n.approvalScope()
		if seen[key] {
			return invalid("network", "duplicate internet address and port")
		}
		seen[key] = true
	}
	return nil
}

func validNetworkHost(host string) bool {
	if host == "*" {
		return true
	}
	host = strings.TrimPrefix(host, "*.")
	if len(host) > domain.DNSNameMaxBytes || !strings.Contains(host, ".") || net.ParseIP(host) != nil {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > domain.DNSLabelMaxBytes || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// Matches checks a normalized DNS destination and port; wildcards exclude the apex.
func (n NetworkEntry) Matches(host string, port int) bool {
	if n.Host == "*" {
		return true
	}
	if port != n.EffectivePort() {
		return false
	}
	return host == n.Host || strings.HasPrefix(n.Host, "*.") && strings.HasSuffix(host, n.Host[len("*"):]) && len(host) > len(n.Host[len("*"):])
}

func (n NetworkEntry) approvalScope() string {
	return networkScopePrefix + n.Host + ":" + strconv.Itoa(n.EffectivePort())
}
func isNetworkScope(scope string) bool { return strings.HasPrefix(scope, networkScopePrefix) }
func networkRequest(scope, reason string, required *bool) (NetworkEntry, bool) {
	if !isNetworkScope(scope) {
		return NetworkEntry{}, false
	}
	host, port, err := net.SplitHostPort(strings.TrimPrefix(scope, networkScopePrefix))
	if err != nil {
		return NetworkEntry{}, false
	}
	p, err := strconv.Atoi(port)
	return NetworkEntry{Host: host, Port: p, Reason: reason, Required: required}, err == nil
}

// Network approvals share the scope decision transaction, including update rollback.
// The reserved prefix cannot be declared as an API scope and is never put in a token.
func (m Manifest) requests() []Permission {
	out := append([]Permission{}, m.Permissions...)
	for _, n := range m.EffectiveNetwork() {
		out = append(out, Permission{Scope: n.approvalScope(), Reason: n.Reason, Required: n.Required})
	}
	return out
}

func (s *Service) approvedNetwork(ctx context.Context, id string, m Manifest) ([]NetworkEntry, error) {
	perms, err := s.permissions(ctx, id)
	if err != nil {
		return nil, err
	}
	approved := map[string]bool{}
	for _, p := range perms {
		approved[p.Scope] = p.Approved
	}
	out := []NetworkEntry{}
	for _, n := range m.EffectiveNetwork() {
		if approved[n.approvalScope()] {
			out = append(out, n)
		}
	}
	return out, nil
}

func checkNetworkShape(raw []byte) error {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return err
	}
	if value, ok := top["network"]; ok {
		if len(value) == 0 || value[0] != '[' {
			return invalid("network", "network must be a list; use network: [] for no internet access")
		}
		var entries []NetworkEntry
		if err := json.Unmarshal(value, &entries); err != nil {
			return invalid("network", err.Error())
		}
	}
	return nil
}
