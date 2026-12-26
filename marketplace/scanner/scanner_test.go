package scanner

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// Every tool executes a local script through the real exec runner. No registry,
// database mirror or other outside host is contacted by this suite.
func fixture(t *testing.T, scenario string) *Service {
	t.Helper()
	root := t.TempDir()
	write := func(name, contents string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(contents), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("token", strings.Repeat("a", 32)+"\n", 0600)
	write("clamscan", `#!/bin/sh
for arg do
 case "$arg" in
 --version) echo 'ClamAV 1.4.3/27800/Dec 6 2026'; exit 0;;
 esac
 path=$arg
done
printf '%s\n' "$*" >> "$CALLS"
case "$SCENARIO:$path" in
 encrypted:*) echo "$path: Heuristics.Encrypted.Zip FOUND"; exit 1;;
 arm-malware:*rootfs.tar) if [ -f "$TMPDIR/arm" ]; then echo "$path: Arm.Malware FOUND"; exit 1; fi;;
 crash-clam:*) echo 'engine died' >&2; exit 2;;
 malware-package:*package.bin|malware-image:*rootfs.tar) echo "$path: Win.Test.Signature FOUND"; exit 1;;
 limits:*rootfs.tar) echo "$path: Heuristics.Limits.Exceeded.MaxScanSize FOUND"; exit 1;;
 limit-warning:*) echo 'WARNING: archive size limit exceeded' >&2; exit 0;;
 malformed-found:*) echo 'bad FOUND'; exit 1;;
 unexpected-clam-exit:*) exit 1;;
esac
exit 0
`, 0755)
	write("crane", `#!/bin/sh

[ -n "$HTTPS_PROXY" ] && [ "$HTTP_PROXY" = "$HTTPS_PROXY" ] && [ "$https_proxy" = "$HTTPS_PROXY" ] && [ "$http_proxy" = "$HTTPS_PROXY" ] && [ -z "$NO_PROXY" ] && [ -z "$no_proxy" ] || { echo 'missing scanner proxy' >&2; exit 2; }
printf '%s\n' "$*" >> "$CALLS"
# Tool scratch files must follow the scanner's per-request cleanup too.
if [ -n "${TMPDIR:-}" ]; then echo scratch > "$TMPDIR/tool-scratch"; fi
case "$1" in
 digest)
  case "$SCENARIO" in
   registry-error) echo "$REGISTRY_ERROR" >&2; exit 1;;
   unavailable) echo 'MANIFEST_UNKNOWN: image not found' >&2; exit 1;;
   crash-crane) echo 'tool died' >&2; exit 2;;
   mismatch) echo 'sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb';;
   malformed-digest) echo oops;;
   *) echo "$DIGEST";;
  esac;;
 config)
  if [ "$SCENARIO" = malformed-config ]; then echo 'bad'; else
   echo '{"architecture":"amd64","os":"linux","config":{"User":"65532","ExposedPorts":{"8080/tcp":{},"9000/tcp":{}}}}'
  fi;;
 manifest)
  case "$SCENARIO" in
   malformed-manifest) echo '{}';;
   multi-platform|arm-malware|arm-findings) echo '{"schemaVersion":2,"manifests":[{"platform":{"os":"linux","architecture":"amd64"}},{"platform":{"os":"linux","architecture":"arm64","variant":"v8"}}]}';;
   *) echo '{"schemaVersion":2,"config":{},"layers":[]}';;
  esac;;
 export)
  if [ "$SCENARIO" = crash-export ]; then exit 2; fi
  case "$*" in *linux/arm64*) touch "$TMPDIR/arm";; esac
  target=$3
  if [ "$SCENARIO" = export-large ]; then
   if [ "$target" = - ]; then head -c 65 /dev/zero; else head -c 65 /dev/zero > "$target"; fi
  elif [ "$target" = - ]; then printf 'fake tar'; else printf 'fake tar' > "$target"; fi;;
 *) exit 2;;
esac
`, 0755)
	write("trivy", `#!/bin/sh

[ -n "$HTTPS_PROXY" ] && [ "$HTTP_PROXY" = "$HTTPS_PROXY" ] && [ "$https_proxy" = "$HTTPS_PROXY" ] && [ "$http_proxy" = "$HTTPS_PROXY" ] && [ -z "$NO_PROXY" ] && [ -z "$no_proxy" ] || { echo 'missing scanner proxy' >&2; exit 2; }
printf '%s\n' "$*" >> "$CALLS"
if [ "$1" = version ]; then
 echo '{"Version":"0.77.0","VulnerabilityDB":{"UpdatedAt":"2026-12-06T00:00:00Z"}}'; exit 0
fi
for arg do
 if [ "$arg" = --download-db-only ]; then
  mkdir -p "$CACHE/db"
  echo db > "$CACHE/db/trivy.db"
  echo '{}' > "$CACHE/db/metadata.json"
  exit 0
 fi
done
case "$SCENARIO" in
 arm-findings) case "$*" in *linux/arm64*) echo '{"Results":[{"Target":"/app/key","Vulnerabilities":[{"VulnerabilityID":"CVE-arm","Severity":"HIGH"}],"Secrets":[{"RuleID":"arm-key"}]}]}';; *) echo '{"Results":[]}';; esac;;
 crash-trivy) echo 'scan died' >&2; exit 2;;
 malformed-trivy) echo '{}';;
 empty-image) echo '{"SchemaVersion":2}';;
 vulns) echo '{"Results":[{"Target":"debian","Vulnerabilities":[{"VulnerabilityID":"CVE-1","Severity":"CRITICAL","PkgName":"libssl","InstalledVersion":"1","FixedVersion":"2"},{"VulnerabilityID":"CVE-2","Severity":"HIGH","PkgName":"libc","InstalledVersion":"3","FixedVersion":"4"}]}]}';;
 secret) echo '{"Results":[{"Target":"/app/key.txt","Secrets":[{"RuleID":"private-key","Match":"must never leave scanner"}]}]}';;
 *) echo '{"Results":[]}';;
esac
`, 0755)
	write("freshclam", `#!/bin/sh
printf '%s\n' "$*" >> "$CALLS"
if [ "$SCENARIO" = refresh-error ]; then echo failed >&2; exit 2; fi
echo db > "$CLAMDB/daily.cvd"
`, 0755)
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SCENARIO", scenario)
	t.Setenv("DIGEST", testDigest)
	t.Setenv("CALLS", filepath.Join(root, "calls"))
	settings := DefaultSettings()
	settings.AllowedInsecureRegistries = []string{"local.invalid"}
	settings.TokenFile = filepath.Join(root, "token")
	settings.WorkDir = filepath.Join(root, "work")
	settings.ClamDBDir = filepath.Join(root, "clam")
	settings.TrivyCacheDir = filepath.Join(root, "cache")
	t.Setenv("CACHE", settings.TrivyCacheDir)
	t.Setenv("CLAMDB", settings.ClamDBDir)
	s, err := New(settings, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Refresh(context.Background()); err != nil && scenario != "refresh-error" {
		t.Fatal(err)
	}
	return s
}
func request(t *testing.T, s *Service, authorization string) *httptest.ResponseRecorder {
	t.Helper()
	data, _ := json.Marshal(Request{base64.StdEncoding.EncodeToString([]byte("package")), "local.invalid/test", testDigest})
	req := httptest.NewRequest(http.MethodPost, "/v1/scan", bytes.NewReader(data))
	req.Header.Set("Authorization", authorization)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return w
}
func assertCleanup(t *testing.T, s *Service) {
	t.Helper()
	entries, err := os.ReadDir(s.settings.WorkDir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("scan files left behind: %v %v", entries, err)
	}
}
func TestVerdicts(t *testing.T) {
	for _, tc := range []struct{ scenario, verdict string }{
		{"clean", "clean"}, {"malware-package", "malware"}, {"malware-image", "malware"}, {"vulns", "clean"}, {"secret", "clean"}, {"unavailable", "clean"}, {"mismatch", "clean"}, {"limits", "error"}, {"limit-warning", "error"}, {"crash-clam", "error"}, {"crash-trivy", "error"}, {"crash-crane", "error"}, {"crash-export", "error"}, {"malformed-found", "error"}, {"unexpected-clam-exit", "error"}, {"malformed-digest", "error"}, {"malformed-config", "error"}, {"malformed-manifest", "error"}, {"malformed-trivy", "error"}, {"multi-platform", "clean"}, {"empty-image", "clean"},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			s := fixture(t, tc.scenario)
			w := request(t, s, "Bearer "+s.token)
			if w.Code != 200 {
				t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
			}
			var result Response
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if result.Verdict != tc.verdict {
				t.Fatalf("got %+v, want %s", result, tc.verdict)
			}
			if (result.Error != "") != (tc.verdict == "error") {
				t.Fatalf("error field: %+v", result)
			}
			if result.Malware == nil || result.Vulnerabilities == nil || result.Secrets == nil || result.Image.Platforms == nil || result.Image.ExposedPorts == nil {
				t.Fatal("arrays must not be null")
			}
			if result.Engine.ClamAV == "" || result.Engine.ClamAVDB == "" || result.Engine.Trivy == "" || result.Engine.TrivyDBUpdated == "" {
				t.Fatalf("engine metadata missing: %+v", result.Engine)
			}
			switch tc.scenario {
			case "clean":
				if !result.Image.Available || !result.Image.DigestMatches || result.Image.User != "65532" || strings.Join(result.Image.ExposedPorts, ",") != "8080/tcp,9000/tcp" || strings.Join(result.Image.Platforms, ",") != "linux/amd64" {
					t.Fatalf("image config: %+v", result.Image)
				}
				calls, _ := os.ReadFile(os.Getenv("CALLS"))
				for _, arg := range []string{"--scan-archive=yes", "--alert-exceeds-max=yes", "--max-filesize=2048M", "--max-scansize=8192M", "--max-files=1000000", "--max-recursion=64", "--scanners vuln,secret", "--image-src remote", "digest local.invalid/test@" + testDigest, "config local.invalid/test@" + testDigest, "manifest local.invalid/test@" + testDigest, "export local.invalid/test@" + testDigest} {
					if !strings.Contains(string(calls), arg) {
						t.Errorf("missing tool arg %q in %s", arg, calls)
					}
				}
			case "malware-package", "malware-image":
				where, path := "package", "package.bin"
				if tc.scenario == "malware-image" {
					where, path = "image", "rootfs.tar"
				}
				if len(result.Malware) != 1 || result.Malware[0] != (Malware{where, path, "Win.Test.Signature"}) {
					t.Fatalf("malware: %+v", result.Malware)
				}
			case "vulns":
				if len(result.Vulnerabilities) != 2 || result.Vulnerabilities[0] != (Vulnerability{"image", "CVE-1", "CRITICAL", "libssl", "1", "2"}) || result.Vulnerabilities[1].Severity != "HIGH" {
					t.Fatalf("vulns: %+v", result.Vulnerabilities)
				}
			case "secret":
				if len(result.Secrets) != 1 || result.Secrets[0] != (Secret{"image", "/app/key.txt", "private-key"}) || strings.Contains(w.Body.String(), "must never leave scanner") {
					t.Fatalf("secrets: %s", w.Body.String())
				}
			case "unavailable":
				if result.Image.Available {
					t.Fatal("unavailable image marked available")
				}
			case "mismatch":
				if !result.Image.Available || result.Image.DigestMatches {
					t.Fatal("digest mismatch lost")
				}
			case "limits":
				if !strings.Contains(result.Error, "Heuristics.Limits") {
					t.Fatal(result.Error)
				}
			case "multi-platform":
				if strings.Join(result.Image.Platforms, ",") != "linux/amd64,linux/arm64/v8" {
					t.Fatal(result.Image.Platforms)
				}
			}
			assertCleanup(t, s)
		})
	}
}
func TestAuthAndRequestValidation(t *testing.T) {
	s := fixture(t, "clean")
	for _, auth := range []string{"", "Bearer wrong", "Basic " + s.token} {
		if w := request(t, s, auth); w.Code != 401 {
			t.Fatal(w.Code)
		}
	}
	for _, body := range []string{`{}`, `{"package_base64":"!","image":"local.invalid/test","digest":"` + testDigest + `"}`, `{"package_base64":"YQ==","image":"-bad","digest":"` + testDigest + `"}`, `{"package_base64":"YQ==","image":"local.invalid/test@` + testDigest + `","digest":"` + testDigest + `"}`, `{"unknown":true}`, `{} {}`} {
		req := httptest.NewRequest(http.MethodPost, "/v1/scan", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+s.token)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != 400 {
			t.Fatalf("%s: %d", body, w.Code)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/scan", nil)
	req.Header.Set("Authorization", "Bearer "+s.token)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != 405 {
		t.Fatal(w.Code)
	}
	assertCleanup(t, s)
}
func TestHealthAndRefresh(t *testing.T) {
	s := fixture(t, "clean")
	health := func() int {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		return w.Code
	}
	if health() != 200 {
		t.Fatal("databases should be ready")
	}
	if err := os.Remove(filepath.Join(s.settings.ClamDBDir, "daily.cvd")); err != nil {
		t.Fatal(err)
	}
	if health() != 503 {
		t.Fatal("missing ClamAV db")
	}
	if r := s.Scan(context.Background(), []byte("package"), "local.invalid/test", testDigest); r.Verdict != "error" {
		t.Fatal(r)
	}
	if err := s.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(s.settings.TrivyCacheDir, "db", "trivy.db")); err != nil {
		t.Fatal(err)
	}
	if health() != 503 {
		t.Fatal("missing Trivy db")
	}
	if err := s.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if health() != 200 {
		t.Fatal("refresh did not restore health")
	}
	t.Setenv("SCENARIO", "refresh-error")
	if s.Refresh(context.Background()) == nil {
		t.Fatal("update failure ignored")
	}
}

type observeRunner struct {
	delegate         Runner
	active, peak     atomic.Int32
	first            sync.Once
	entered, release chan struct{}
}

func (r *observeRunner) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	n := r.active.Add(1)
	defer r.active.Add(-1)
	for previous := r.peak.Load(); n > previous; previous = r.peak.Load() {
		if r.peak.CompareAndSwap(previous, n) {
			break
		}
	}
	r.first.Do(func() { close(r.entered); <-r.release })
	runtime.Gosched()
	return r.delegate.Run(ctx, name, args...)
}
func TestScansWaitAndCleanUp(t *testing.T) {
	s := fixture(t, "clean")
	runner := &observeRunner{delegate: ExecRunner{}, entered: make(chan struct{}), release: make(chan struct{})}
	s.runner = runner
	var wg sync.WaitGroup
	results := make(chan Response, 8)
	wg.Add(1)
	go func() {
		defer wg.Done()
		results <- s.Scan(context.Background(), []byte("pkg"), "local.invalid/test", testDigest)
	}()
	<-runner.entered
	// The first scan is blocked inside a tool, with its directory still present.
	entries, _ := os.ReadDir(s.settings.WorkDir)
	if len(entries) != 1 {
		t.Fatalf("first scan directory: %v", entries)
	}
	for i := 0; i < 7; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- s.Scan(context.Background(), []byte("pkg"), "local.invalid/test", testDigest)
		}()
	}
	select {
	case result := <-results:
		t.Fatalf("scan did not wait: %+v", result)
	default:
	}
	close(runner.release)
	wg.Wait()
	close(results)
	for result := range results {
		if result.Verdict != "clean" {
			t.Fatal(result)
		}
	}
	if runner.peak.Load() != 1 {
		t.Fatalf("%d simultaneous tools", runner.peak.Load())
	}
	assertCleanup(t, s)
}

type refreshRunner struct {
	delegate Runner
	count    int
	cancel   context.CancelFunc
}

func (r *refreshRunner) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	out, stderr, err := r.delegate.Run(context.WithoutCancel(ctx), name, args...)
	if name == "freshclam" {
		r.count++
		if r.count == 2 {
			r.cancel()
		}
	}
	return out, stderr, err
}
func TestPeriodicRefresh(t *testing.T) {
	s := fixture(t, "clean")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runner := &refreshRunner{delegate: ExecRunner{}, cancel: cancel}
	s.runner = runner
	s.settings.RefreshInterval = time.Nanosecond
	s.RunRefresh(ctx, func(err error) { t.Error(err) })
	if runner.count < 2 {
		t.Fatal("initial and periodic refresh were not run")
	}
}
func TestTokenMinimum(t *testing.T) {
	settings := DefaultSettings()
	settings.AllowedInsecureRegistries = []string{"local.invalid"}
	settings.TokenFile = filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(settings.TokenFile, []byte("short\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(settings, nil); err == nil {
		t.Fatal("short token accepted")
	}
}

// clamscan stops a scan after 2 minutes unless told otherwise, which a large image's
// file system never finishes in. Both scans, the package and the image, run with no
// time limit.
func TestClamscanRunsWithNoTimeLimit(t *testing.T) {
	s := fixture(t, "clean")
	if result := s.Scan(context.Background(), []byte("pkg"), "local.invalid/test", testDigest); result.Verdict != "clean" {
		t.Fatalf("scan: %+v", result)
	}
	calls, err := os.ReadFile(os.Getenv("CALLS"))
	if err != nil {
		t.Fatal(err)
	}
	scans := 0
	for _, line := range strings.Split(string(calls), "\n") {
		if !strings.Contains(line, "--no-summary") {
			continue
		}
		scans++
		if !strings.Contains(" "+line+" ", " --max-scantime=0 ") {
			t.Errorf("clamscan ran with its default time limit: %s", line)
		}
	}
	if scans != 2 {
		t.Fatalf("got %d clamscan scans, want the package and the image:\n%s", scans, calls)
	}
}

func TestMissingToolIsError(t *testing.T) {
	s := fixture(t, "clean")
	s.settings.Crane = filepath.Join(t.TempDir(), "missing-crane")
	result := s.Scan(context.Background(), []byte("pkg"), "local.invalid/test", testDigest)
	if result.Verdict != "error" || !strings.Contains(result.Error, "missing-crane") {
		t.Fatalf("missing tool: %+v", result)
	}
	assertCleanup(t, s)
}

func (r *observeRunner) RunTo(ctx context.Context, dst io.Writer, name string, args ...string) ([]byte, error) {
	return r.delegate.RunTo(ctx, dst, name, args...)
}
func (r *refreshRunner) RunTo(ctx context.Context, dst io.Writer, name string, args ...string) ([]byte, error) {
	return r.delegate.RunTo(ctx, dst, name, args...)
}
