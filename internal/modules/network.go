package modules

import (
	"context"
	"encoding/json"
	"net"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
)

// NetworkEntry declares a public host or a setting-based mail or HTTPS server.
// Required defaults to true; only fixed hosts default their port to 443.
type NetworkEntry struct {
	Host        string `json:"host,omitempty"`
	HostSetting string `json:"host_setting,omitempty"`
	Port        int    `json:"port,omitempty"`
	Reason      string `json:"reason"`
	Required    *bool  `json:"required,omitempty"`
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
		Host        string `json:"host,omitempty"`
		HostSetting string `json:"host_setting,omitempty"`
		Port        *int   `json:"port"`
		Reason      string `json:"reason"`
		Required    *bool  `json:"required"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return invalid("network", "each network entry needs host or host_setting, a port, a reason and optional required flag")
	}
	*n = NetworkEntry{Host: v.Host, HostSetting: v.HostSetting, Reason: v.Reason, Required: v.Required}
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
const networkSettingScopePrefix = "network-setting:"

// ValidateNetwork is the shared core, kit and marketplace network validator.
func ValidateNetwork(entries []NetworkEntry, settings ...SettingSpec) error {
	if len(entries) > domain.ModuleNetworkMaxEntries {
		return invalid("network", "at most 32 internet addresses may be listed")
	}
	seen := map[string]bool{}
	for _, n := range entries {
		if (n.Host == "") == (n.HostSetting == "") {
			return invalid("network", "each entry needs either host or host_setting, never both")
		}
		if n.HostSetting != "" {
			found := false
			for _, setting := range settings {
				if setting.Key == n.HostSetting && setting.Type == "string" {
					found = true
				}
			}
			if !found {
				return invalid("network", "host_setting must name a string setting in this manifest")
			}
			if !MailPort(n.Port) && n.Port != domain.ModuleNetworkDefaultPort {
				return invalid("network", "host_setting requires port 25, 465, 587, 143, 993 or 443")
			}
		} else if !validNetworkHost(n.Host) {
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
	if n.HostSetting != "" {
		return false
	}
	if n.Host == "*" {
		return true
	}
	if port != n.EffectivePort() {
		return false
	}
	return host == n.Host || strings.HasPrefix(n.Host, "*.") && strings.HasSuffix(host, n.Host[len("*"):]) && len(host) > len(n.Host[len("*"):])
}

func (n NetworkEntry) approvalScope() string {
	if n.HostSetting != "" {
		return networkSettingScopePrefix + n.HostSetting + ":" + strconv.Itoa(n.Port)
	}
	return networkScopePrefix + n.Host + ":" + strconv.Itoa(n.EffectivePort())
}
func isNetworkScope(scope string) bool {
	return strings.HasPrefix(scope, networkScopePrefix) || strings.HasPrefix(scope, networkSettingScopePrefix)
}
func networkRequest(scope, reason string, required *bool) (NetworkEntry, bool) {
	if !isNetworkScope(scope) {
		return NetworkEntry{}, false
	}
	prefix := networkScopePrefix
	if strings.HasPrefix(scope, networkSettingScopePrefix) {
		prefix = networkSettingScopePrefix
	}
	host, port, err := net.SplitHostPort(strings.TrimPrefix(scope, prefix))
	if err != nil {
		return NetworkEntry{}, false
	}
	p, err := strconv.Atoi(port)
	n := NetworkEntry{Host: host, Port: p, Reason: reason, Required: required}
	if prefix == networkSettingScopePrefix {
		n.Host, n.HostSetting = "", host
	}
	return n, err == nil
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

// MailPort reports the ports supported by setting-based mail destinations.
func MailPort(port int) bool {
	switch port {
	case domain.ModuleSMTPPort, domain.ModuleSMTPSPort, domain.ModuleSMTPSubmissionPort, domain.ModuleIMAPPort, domain.ModuleIMAPSPort:
		return true
	}
	return false
}

// Description is the plain-language destination shown with its signed reason.
func (n NetworkEntry) Description(settings []SettingSpec) string {
	if n.HostSetting != "" {
		label := n.HostSetting
		for _, setting := range settings {
			if setting.Key == n.HostSetting && setting.Label != "" {
				label = setting.Label
				break
			}
		}
		if n.Port == domain.ModuleNetworkDefaultPort {
			return "Server at the address in the " + label + " setting, port " + strconv.Itoa(n.Port)
		}
		return "Firm mail server (the address in the " + label + " setting), port " + strconv.Itoa(n.Port)
	}
	if n.Host == "*" {
		return "Can connect to any public internet address"
	}
	return n.Host + ":" + strconv.Itoa(n.EffectivePort())
}

// SettingHost preserves host spelling for the authority comparison. Only HTTPS
// entries accept URLs; mail entries may include their approved port.
func (n NetworkEntry) SettingHost(value string) string {
	port := n.Port
	value = strings.TrimSpace(value)
	if port == domain.ModuleNetworkDefaultPort && strings.Contains(value, "://") {
		u, err := url.Parse(value)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" {
			return ""
		}
		if strings.HasSuffix(u.Host, ":") {
			return ""
		}
		if explicit := u.Port(); explicit != "" {
			number, err := strconv.Atoi(explicit)
			if err != nil || number != port {
				return ""
			}
		}
		return u.Hostname()
	}
	if MailPort(port) {
		if host, explicit, err := net.SplitHostPort(value); err == nil {
			number, err := strconv.Atoi(explicit)
			if err != nil || number != port {
				return ""
			}
			return host
		}
	}
	// A bracketed IPv6 literal with no port names the same server as the bare
	// literal, which is how CONNECT authorities arrive after SplitHostPort.
	if strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]") {
		inner := strings.TrimSuffix(strings.TrimPrefix(value, "["), "]")
		if strings.Contains(inner, ":") && net.ParseIP(inner) != nil {
			return inner
		}
		return ""
	}
	return value
}
