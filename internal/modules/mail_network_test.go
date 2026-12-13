package modules

import (
	"encoding/json"
	"testing"
)

func TestMailNetworkValidationAndScopes(t *testing.T) {
	settings := []SettingSpec{{Key: "mail_host", Label: "Mail server", Type: "string"}, {Key: "count", Type: "int"}}
	valid := NetworkEntry{HostSetting: "mail_host", Port: 993, Reason: "Read firm mail."}
	for _, tc := range []struct {
		name  string
		entry NetworkEntry
		bad   bool
	}{
		{"valid", valid, false},
		{"both", NetworkEntry{Host: "mail.example.com", HostSetting: "mail_host", Port: 993, Reason: "Read."}, true},
		{"neither", NetworkEntry{Port: 993, Reason: "Read."}, true},
		{"unknown", NetworkEntry{HostSetting: "unknown", Port: 993, Reason: "Read."}, true},
		{"non-string", NetworkEntry{HostSetting: "count", Port: 993, Reason: "Read."}, true},
		{"missing port", NetworkEntry{HostSetting: "mail_host", Reason: "Read."}, true},
		{"bad port", NetworkEntry{HostSetting: "mail_host", Port: 80, Reason: "Read."}, true},
		{"missing reason", NetworkEntry{HostSetting: "mail_host", Port: 993}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateNetwork([]NetworkEntry{tc.entry}, settings...); (err != nil) != tc.bad {
				t.Fatalf("validation: %v", err)
			}
		})
	}
	if ValidateNetwork([]NetworkEntry{valid, valid}, settings...) == nil {
		t.Fatal("accepted duplicate")
	}
	for _, port := range []int{25, 465, 587, 143, 993, 443} {
		n := valid
		n.Port = port
		if err := ValidateNetwork([]NetworkEntry{n}, settings...); err != nil {
			t.Fatal(err)
		}
	}
	if got := valid.approvalScope(); got != "network-setting:mail_host:993" {
		t.Fatal(got)
	}
	if valid.approvalScope() == (NetworkEntry{Host: "mail_host", Port: 993}).approvalScope() {
		t.Fatal("scope collision")
	}
	n, ok := networkRequest(valid.approvalScope(), valid.Reason, nil)
	if !ok || n.HostSetting != valid.HostSetting || n.Port != valid.Port || !isNetworkScope(valid.approvalScope()) || n.Matches("mail_host", 993) {
		t.Fatalf("scope roundtrip: %+v", n)
	}
	if got := valid.Description(settings); got != "Firm mail server (the address in the Mail server setting), port 993" {
		t.Fatal(got)
	}
	https := valid
	https.Port = 443
	if got := https.Description(settings); got != "Server at the address in the Mail server setting, port 443" {
		t.Fatal(got)
	}
	for _, raw := range []string{`{"host_setting":"mail_host","port":993,"reason":"Read."}`, `{"host_setting":"mail_host","port":0,"reason":"Read."}`} {
		var n NetworkEntry
		err := json.Unmarshal([]byte(raw), &n)
		if err == nil {
			err = ValidateNetwork([]NetworkEntry{n}, settings...)
		}
		if (err != nil) != (raw == `{"host_setting":"mail_host","port":0,"reason":"Read."}`) {
			t.Fatal(raw, err)
		}
	}
}
