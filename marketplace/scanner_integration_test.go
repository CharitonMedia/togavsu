package marketplace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/marketplace/scanner"
)

type toolExit int

func (e toolExit) Error() string { return fmt.Sprintf("tool exit %d", e) }
func (e toolExit) ExitCode() int { return int(e) }

// The real scanner handler and parsers run here. Only external tool execution is
// replaced, so the test never contacts a registry or an engine database mirror.
type scanTools struct {
	t        *testing.T
	scenario string
	pkg      []byte
}

func (f scanTools) Run(_ context.Context, tool string, args ...string) ([]byte, []byte, error) {
	out := func(s string) ([]byte, []byte, error) { return []byte(s), nil, nil }
	switch tool {
	case "clamscan":
		for _, arg := range args {
			if arg == "--version" {
				return out("ClamAV 1.4.6/27800/Dec 6 2026")
			}
		}
		path := args[len(args)-1]
		where := filepath.Base(path)
		if where == "package.bin" {
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, f.pkg) {
				f.t.Errorf("scanner package bytes changed: %v", err)
			}
		}
		if (f.scenario == "package malware" && where == "package.bin") || ((f.scenario == "image malware" || f.scenario == "malware then error") && where == "rootfs.tar") {
			return []byte(path + ": Win.Test.Signature FOUND\n"), nil, toolExit(1)
		}
		return out("")
	case "crane":
		if len(args) < 2 || args[1] != "example.test/module@sha256:"+strings.Repeat("a", 64) {
			f.t.Errorf("image request: %v", args)
			return nil, nil, fmt.Errorf("unexpected image request: %v", args)
		}
		switch args[0] {
		case "digest":
			if f.scenario == "unavailable" {
				return nil, []byte("MANIFEST_UNKNOWN: image not found"), toolExit(1)
			}
			if f.scenario == "digest mismatch" {
				return out("sha256:" + strings.Repeat("b", 64))
			}
			return out("sha256:" + strings.Repeat("a", 64))
		case "config":
			port := "8080/tcp"
			if f.scenario == "extra port" {
				port = "9000/tcp"
			}
			return out(`{"architecture":"amd64","os":"linux","config":{"User":"65532","ExposedPorts":{"` + port + `":{}}}}`)
		case "manifest":
			return out(`{"schemaVersion":2,"config":{},"layers":[]}`)
		case "export":
			if err := os.WriteFile(args[2], []byte("synthetic rootfs archive"), 0600); err != nil {
				return nil, nil, err
			}
			return out("")
		}
	case "trivy":
		if args[0] == "version" {
			return out(`{"Version":"0.77.0","VulnerabilityDB":{"UpdatedAt":"2026-12-06T00:00:00Z"}}`)
		}
		if f.scenario == "engine error" || f.scenario == "malware then error" {
			return nil, []byte("engine failed"), toolExit(2)
		}
		if f.scenario == "critical" || f.scenario == "high" {
			return out(`{"SchemaVersion":2,"Results":[{"Target":"libfixture","Vulnerabilities":[{"VulnerabilityID":"CVE-test","Severity":"` + strings.ToUpper(f.scenario) + `","PkgName":"libfixture","InstalledVersion":"1.0","FixedVersion":"1.1"}]}]}`)
		}
		if f.scenario == "secret" {
			return out(`{"SchemaVersion":2,"Results":[{"Target":"app/config","Secrets":[{"RuleID":"fixture-token"}]}]}`)
		}
		return out(`{"SchemaVersion":2,"Results":[]}`)
	}
	return nil, nil, fmt.Errorf("unexpected tool call: %s %v", tool, args)
}

func TestScanWorkerAgainstScannerService(t *testing.T) {
	for _, tc := range []struct {
		scenario, status, reason string
		banned                   bool
	}{
		{"clean", "passed", "", false},
		{"package malware", "rejected", "Malware in package: package.bin (Win.Test.Signature)", false},
		{"image malware", "rejected", "Malware in image: rootfs.tar (Win.Test.Signature)", false},
		{"malware then error", "rejected", "Win.Test.Signature", false},
		{"critical", "rejected", "CRITICAL CVE-test in libfixture; installed 1.0; fixed 1.1", false},
		{"high", "flagged", "HIGH CVE-test in libfixture; installed 1.0; fixed 1.1", false},
		{"secret", "rejected", "Secret finding in image: app/config (fixture-token)", false},
		{"unavailable", "rejected", "The image is unavailable.", false},
		{"digest mismatch", "rejected", "The image digest does not match.", false},
		{"extra port", "rejected", "container.port: 9000/tcp", false},
		{"engine error", "pending", "", false},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			e := newEnv(t)
			e.autoScan = false
			a := e.author("Scanner author", "scanner@example.test")
			body := pkg(t, "scanner-contract", "1.0.0")
			cfg := e.m.config()
			settings := scanner.DefaultSettings()
			settings.AllowedInsecureRegistries = []string{"example.test"}
			settings.TokenFile = cfg.ScannerTokenFile
			root := t.TempDir()
			settings.WorkDir = filepath.Join(root, "work")
			settings.ClamDBDir = filepath.Join(root, "clam")
			settings.TrivyCacheDir = filepath.Join(root, "trivy")
			svc, err := scanner.New(settings, scanTools{t, tc.scenario, body})
			if err != nil {
				t.Fatal(err)
			}
			for name, value := range map[string]string{
				filepath.Join(settings.ClamDBDir, "daily.cvd"):               "synthetic clam db",
				filepath.Join(settings.TrivyCacheDir, "db", "trivy.db"):      "synthetic trivy db",
				filepath.Join(settings.TrivyCacheDir, "db", "metadata.json"): "{}",
			} {
				if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(name, []byte(value), 0600); err != nil {
					t.Fatal(err)
				}
			}
			srv := httptest.NewServer(svc)
			t.Cleanup(srv.Close)
			configure(t, e, func(c *Config) { c.ScannerURL = srv.URL })
			expectCode(t, e.publish(a, body, nil), 202, "")
			err = e.m.ScanTick(context.Background())
			if (err != nil) != (tc.scenario == "engine error") {
				t.Fatalf("scan error: %v", err)
			}
			st := snapshot(e)
			v := st.Listings[0].Versions[0]
			if v.ScanStatus != tc.status || st.Authors[0].Banned != tc.banned || tc.reason != "" && !strings.Contains(strings.Join(v.ScanReasons, "\n"), tc.reason) {
				t.Fatalf("scan status=%s reasons=%v banned=%v", v.ScanStatus, v.ScanReasons, st.Authors[0].Banned)
			}
			if st.Listings[0].MalwarePending {
				hit := st.Listings[0].MalwareHits[0]
				if hit.Database != "27800/Dec 6 2026" || hit.Version != v.Version || hit.ImageDigest != imageDigest(v) || hit.PackageDigest != v.Digest || len(hit.Findings) == 0 || !st.Listings[0].Pulled || len(st.Alerts) != 0 {
					t.Fatalf("hit evidence: %+v", hit)
				}
			}
			if tc.status == "pending" {
				if v.ScanErrors != 1 || len(st.ScanQueue) != 1 {
					t.Fatal("scanner error was not queued for retry")
				}
			} else if len(st.ScanQueue) != expectedScanJobs(st.Listings[0]) {
				t.Fatal("completed scan remains queued")
			}
			if tc.scenario == "clean" {
				// The client decodes the full real image block, including names used by the
				// marketplace's image policy, without sharing its wire struct with scanner.
				result, err := e.m.scan(context.Background(), e.m.config(), v)
				if err != nil || !result.Image.Available || !result.Image.DigestMatches || result.Image.User != "65532" || !reflect.DeepEqual(result.Image.ExposedPorts, []string{"8080/tcp"}) || !reflect.DeepEqual(result.Image.Platforms, []string{"linux/amd64"}) {
					t.Fatalf("image block: %+v %v", result.Image, err)
				}
			}
			entries, err := os.ReadDir(settings.WorkDir)
			if err != nil || len(entries) != 0 {
				t.Fatalf("scanner scratch remains: %v %v", entries, err)
			}
		})
	}
}

func TestScannerDeploymentConfig(t *testing.T) {
	cfg := deploymentConfig(t)
	want := scanner.DefaultSettings().TokenFile
	if want != "/scannersecrets/scanner_token" || cfg.ScannerTokenFile != want || Defaults().ScannerTokenFile != want {
		t.Fatalf("scanner token paths: deploy=%q default=%q scanner=%q", cfg.ScannerTokenFile, Defaults().ScannerTokenFile, want)
	}
	// A missing token must keep a submission pending. Never fall back to an
	// unauthenticated scanner or a token from a different configuration file.
	e := newEnv(t)
	e.autoScan = false
	a := e.author("Missing token", "missing-token@example.test")
	expectCode(t, e.publish(a, pkg(t, "token-contract", "1.0.0"), nil), 202, "")
	configure(t, e, func(c *Config) { c.ScannerTokenFile = filepath.Join(t.TempDir(), "absent") })
	if err := e.m.ScanTick(context.Background()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing token: %v", err)
	}
	if v := snapshot(e).Listings[0].Versions[0]; v.ScanStatus != "pending" || v.ScanErrors != 1 {
		t.Fatalf("missing token version: %+v", v)
	}
}

func (f scanTools) RunTo(ctx context.Context, dst io.Writer, tool string, args ...string) ([]byte, error) {
	if tool == "crane" && args[0] == "export" {
		_, err := io.WriteString(dst, "synthetic rootfs archive")
		return nil, err
	}
	out, stderr, err := f.Run(ctx, tool, args...)
	if err == nil {
		_, err = dst.Write(out)
	}
	return stderr, err
}
