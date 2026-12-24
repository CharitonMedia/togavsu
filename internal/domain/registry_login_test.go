package domain

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestImageRegistryHost(t *testing.T) {
	for image, want := range map[string]string{
		"ghcr.io/firm/clock":                   "ghcr.io",
		"GHCR.io/firm/clock":                   "ghcr.io",
		"ghcr.io.evil.example/firm/clock":      "ghcr.io.evil.example",
		"registry.example.com:5000/clock":      "registry.example.com:5000",
		"localhost/clock":                      "localhost",
		"localhost:5000/clock":                 "localhost:5000",
		"clock":                                "docker.io",
		"firm/clock":                           "docker.io",
		"ghcr.io":                              "docker.io",
		"docker.io/firm/clock":                 "docker.io",
		"index.docker.io/firm/clock":           "docker.io",
		"Registry/clock":                       "registry", // Docker takes a capitalized first part as a host
		"evil.example/ghcr.io/clock":           "evil.example",
		"clock:1.0":                            "docker.io",
		"ghcr.io/firm/clock@sha256:0123456789": "ghcr.io",
	} {
		if got := ImageRegistryHost(image); got != want {
			t.Errorf("%s: host %q, want %q", image, got, want)
		}
	}
}

func TestValidRegistryHost(t *testing.T) {
	for _, ok := range []string{"ghcr.io", "GHCR.io", "registry.example.com:5000", "localhost", "localhost:5000", "10.0.0.7:5000", "docker.io"} {
		if !ValidRegistryHost(ok) {
			t.Errorf("%s refused", ok)
		}
	}
	for _, bad := range []string{"", "https://ghcr.io", "ghcr.io/", "ghcr.io/firm", "me:secret@ghcr.io", "me@ghcr.io", "ghcr.io:", "ghcr.io:0", "ghcr.io:70000",
		"ghcr.io:http", "registry", " ghcr.io", "ghcr..io", ".ghcr.io", "-ghcr.io", "ghcr.io?x=1", "ghcr.io#x"} {
		if ValidRegistryHost(bad) {
			t.Errorf("%q taken", bad)
		}
	}
}

func TestRegistryLoginMatchesAndNeverPrints(t *testing.T) {
	l := RegistryLogin{Host: "GHCR.io", Username: "synthetic-user", Password: "synthetic-registry-pass"}
	for image, want := range map[string]bool{"ghcr.io/firm/clock": true, "ghcr.io.evil.example/firm/clock": false, "docker.io/firm/clock": false, "firm/clock": false} {
		if l.For(image) != want {
			t.Errorf("%s: %v", image, !want)
		}
	}
	type holder struct {
		Login *RegistryLogin
		Copy  RegistryLogin
	}
	for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
		for _, v := range []any{l, &l, holder{&l, l}} {
			got := fmt.Sprintf(format, v)
			if strings.Contains(got, l.Password) || strings.Contains(got, l.Username) || strings.Contains(got, fmt.Sprintf("%x", l.Password)) {
				t.Errorf("%s prints the login: %s", format, got)
			}
		}
	}
	raw, err := json.Marshal(l)
	if err != nil || !strings.Contains(string(raw), `"password":"synthetic-registry-pass"`) {
		t.Fatalf("the supervisor needs the login: %s %v", raw, err)
	}
}
