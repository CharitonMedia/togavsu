package modules_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	matterclock "github.com/CharitonMedia/togavsu/examples/matter-clock"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

func TestNetworkManifestAndKit(t *testing.T) {
	base := strings.Replace(string(sampleManifest(t)), "network: []", "", 1)
	base = strings.Replace(base, "settings:", "settings:\n  - key: mail_host\n    label: Mail server\n    type: string", 1)
	cases := []struct {
		name, network string
		bad           bool
	}{
		{"mail", "network:\n  - host_setting: mail_host\n    port: 993\n    reason: Read mail.", false},
		{"mail both", "network:\n  - host: mail.example.com\n    host_setting: mail_host\n    port: 993\n    reason: Read mail.", true},
		{"mail unknown", "network:\n  - host_setting: unknown\n    port: 993\n    reason: Read mail.", true},
		{"mail non-string", "network:\n  - host_setting: increment_minutes\n    port: 993\n    reason: Read mail.", true},
		{"mail missing port", "network:\n  - host_setting: mail_host\n    reason: Read mail.", true},
		{"legacy", "", false}, {"none", "network: []", false},
		{"exact", "network:\n  - host: api.example.com\n    reason: Sync invoices.", false},
		{"wildcard", "network:\n  - host: \"*.example.com\"\n    reason: Sign in.", false},
		{"any ignores port", "network:\n  - host: \"*\"\n    port: -1\n    reason: Connect to your server.", false},
		{"ip", "network:\n  - host: 8.8.8.8\n    reason: DNS.", true},
		{"upper", "network:\n  - host: API.example.com\n    reason: Sync.", true},
		{"one label", "network:\n  - host: localhost\n    reason: Sync.", true},
		{"scheme", "network:\n  - host: https://api.example.com\n    reason: Sync.", true},
		{"path", "network:\n  - host: api.example.com/path\n    reason: Sync.", true},
		{"host port", "network:\n  - host: api.example.com:443\n    reason: Sync.", true},
		{"wildcard label", "network:\n  - host: a.*.example.com\n    reason: Sync.", true},
		{"trailing dot", "network:\n  - host: example.com.\n    reason: Sync.", true},
		{"zero port", "network:\n  - host: api.example.com\n    port: 0\n    reason: Sync.", true},
		{"large port", "network:\n  - host: api.example.com\n    port: 65536\n    reason: Sync.", true},
		{"no reason", "network:\n  - host: api.example.com", true},
		{"wrong shape", "network: false", true}, {"null", "network: null", true},
		{"duplicate", "network:\n  - host: api.example.com\n    reason: Sync.\n  - host: api.example.com\n    port: 443\n    reason: Sign in.", true},
		{"unicode note bound", "network:\n  - host: api.example.com\n    reason: " + strings.Repeat("界", 1001), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(base + "\n" + tc.network + "\n")
			m, err := modules.ParseManifest(raw)
			_, kitErr := modulekit.ParseManifest(raw)
			files, fileErr := matterclock.Files()
			if fileErr != nil {
				t.Fatal(fileErr)
			}
			files[modulekit.ManifestFile] = raw
			_, _, checkErr := modulekit.Check(files)
			if (checkErr != nil) != tc.bad {
				t.Fatalf("kit Check: %v", checkErr)
			}
			if (err != nil) != tc.bad || (kitErr != nil) != tc.bad {
				t.Fatalf("core=%v kit=%v", err, kitErr)
			}
			if tc.bad {
				var api *domain.APIError
				if !errors.As(err, &api) || api.Code != "validation" || api.Field != "network" {
					t.Fatalf("error: %v", err)
				}
				return
			}
			network := modulekit.Network(m)
			if tc.name == "exact" && network[0].Port != 443 {
				t.Fatalf("default port: %+v", network)
			}
			if tc.name == "legacy" && (len(network) != 1 || network[0].Host != "*" || !network[0].IsRequired()) {
				t.Fatalf("legacy: %+v", network)
			}
			if tc.name == "none" && (network == nil || len(network) != 0) {
				t.Fatalf("empty: %+v", network)
			}
			b, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			var stored modules.Manifest
			if err = json.Unmarshal(b, &stored); err != nil {
				t.Fatal(err)
			}
			if (stored.Network == nil) != (m.Network == nil) {
				t.Fatal("storage lost absence versus empty")
			}
		})
	}
	tooMany := make([]modules.NetworkEntry, 33)
	for i := range tooMany {
		tooMany[i] = modules.NetworkEntry{Host: "example.com", Port: i + 1, Reason: "Sync."}
	}
	if modules.ValidateNetwork(tooMany) == nil {
		t.Fatal("accepted more than 32 entries")
	}
}

func TestNetworkMatches(t *testing.T) {
	for _, tc := range []struct {
		entry, host string
		port        int
		want        bool
	}{
		{"api.example.com", "api.example.com", 443, true}, {"api.example.com", "api.example.com", 80, false},
		{"*.example.com", "api.example.com", 443, true}, {"*.example.com", "a.b.example.com", 443, true},
		{"*.example.com", "example.com", 443, false}, {"*.example.com", "badexample.com", 443, false},
		{"*", "any.example", 25, true},
	} {
		if got := (modules.NetworkEntry{Host: tc.entry}).Matches(tc.host, tc.port); got != tc.want {
			t.Fatalf("%+v got %v", tc, got)
		}
	}
	client := modulekit.HTTPClient()
	if client == nil || client.Transport == nil {
		t.Fatal("missing proxy transport")
	}
}
