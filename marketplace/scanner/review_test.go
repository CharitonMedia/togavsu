package scanner

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestRegistryFailuresAreErrors(t *testing.T) {
	for _, msg := range []string{"no such host", "connection refused", "TLS handshake failed", "HTTP 503 Service Unavailable", "UNAUTHORIZED", "DENIED", "blob not found"} {
		t.Run(msg, func(t *testing.T) {
			s := fixture(t, "registry-error")
			t.Setenv("REGISTRY_ERROR", msg)
			got := s.Scan(context.Background(), []byte("pkg"), "local.invalid/test", testDigest)
			if got.Verdict != "error" {
				t.Fatalf("registry trouble received %+v", got)
			}
		})
	}
	for _, msg := range []string{"MANIFEST_UNKNOWN", "NAME_UNKNOWN", "404", "GET /v2/repo/manifests/digest: 404 Not Found"} {
		t.Run(msg, func(t *testing.T) {
			s := fixture(t, "registry-error")
			t.Setenv("REGISTRY_ERROR", msg)
			got := s.Scan(context.Background(), []byte("pkg"), "local.invalid/test", testDigest)
			if got.Verdict != "clean" || got.Image.Available {
				t.Fatalf("missing image: %+v", got)
			}
		})
	}
}

func TestEveryLinuxPlatformIsScanned(t *testing.T) {
	for _, scenario := range []string{"arm-malware", "arm-findings"} {
		t.Run(scenario, func(t *testing.T) {
			s := fixture(t, scenario)
			got := s.Scan(context.Background(), []byte("pkg"), "local.invalid/test", testDigest)
			calls, _ := os.ReadFile(os.Getenv("CALLS"))
			for _, platform := range []string{"linux/amd64", "linux/arm64/v8"} {
				for _, linePrefix := range []string{"export ", "image "} {
					found := false
					for _, line := range strings.Split(string(calls), "\n") {
						if strings.HasPrefix(line, linePrefix) && strings.Contains(line, "--platform "+platform) {
							found = true
						}
					}
					if !found {
						t.Errorf("missing %s for %s: %s", linePrefix, platform, calls)
					}
				}
			}
			if scenario == "arm-malware" {
				if got.Verdict != "malware" || len(got.Malware) != 1 || got.Malware[0].Where != "image linux/arm64/v8" {
					t.Fatalf("arm malware lost: %+v", got)
				}
			} else {
				raw, _ := json.Marshal(got)
				if len(got.Vulnerabilities) != 1 || len(got.Secrets) != 1 || strings.Count(string(raw), `"where":"image linux/arm64/v8"`) != 2 {
					t.Fatalf("arm findings lost: %s", raw)
				}
			}
		})
	}
}

func TestExportDiskCap(t *testing.T) {
	s := fixture(t, "export-large")
	// Change the aggregate limit before construction so the export default follows it.
	settings := s.settings
	settings.MaxScanSize = "64"
	settings.MaxExportSize = ""
	s, err := New(settings, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := s.Scan(context.Background(), []byte("pkg"), "local.invalid/test", testDigest)
	if got.Verdict != "error" || !strings.Contains(got.Error, "export exceeds") {
		t.Fatalf("unbounded export: %+v", got)
	}
	assertCleanup(t, s)
}

func TestEncryptedArchivesAreFindings(t *testing.T) {
	s := fixture(t, "encrypted")
	got := s.Scan(context.Background(), []byte("pkg"), "local.invalid/test", testDigest)
	if got.Verdict == "malware" || len(got.Malware) != 0 {
		t.Fatalf("encryption is not malware: %+v", got)
	}
	raw, _ := json.Marshal(got)
	if !strings.Contains(string(raw), "Heuristics.Encrypted.Zip") {
		t.Fatalf("encryption finding lost: %s", raw)
	}
	calls, _ := os.ReadFile(os.Getenv("CALLS"))
	if !strings.Contains(string(calls), "--alert-encrypted=yes") {
		t.Fatalf("encrypted detection disabled: %s", calls)
	}
}
