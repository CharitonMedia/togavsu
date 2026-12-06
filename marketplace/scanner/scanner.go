// Package scanner runs the marketplace's isolated package and image safety checks.
package scanner

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Runner is the process boundary. Tool names are resolved on PATH by ExecRunner.
// Stdout stays separate from stderr so tool diagnostics cannot corrupt JSON.
type Runner interface {
	Run(context.Context, string, ...string) ([]byte, []byte, error)
}
type ExecRunner struct{}

type tempDirectoryKey struct{}

func (ExecRunner) Run(ctx context.Context, tool string, args ...string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, tool, args...)
	if dir, ok := ctx.Value(tempDirectoryKey{}).(string); ok {
		cmd.Env = append(os.Environ(), "TMPDIR="+dir)
	}
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return []byte(stdout.String()), []byte(stderr.String()), err
}

type Settings struct {
	TokenFile, WorkDir, ClamDBDir, TrivyCacheDir string
	Clamscan, Freshclam, Trivy, Crane            string
	RefreshInterval                              time.Duration
	MaxFileSize, MaxScanSize                     string
	MaxFiles, MaxRecursion                       int
}

func DefaultSettings() Settings {
	return Settings{TokenFile: "/marketsecrets/scanner_token", WorkDir: "/tmp/togavsu-scanner", ClamDBDir: "/var/lib/clamav", TrivyCacheDir: "/var/cache/trivy", Clamscan: "clamscan", Freshclam: "freshclam", Trivy: "trivy", Crane: "crane", RefreshInterval: 6 * time.Hour, MaxFileSize: "2048M", MaxScanSize: "8192M", MaxFiles: 1000000, MaxRecursion: 64}
}

type Request struct {
	PackageBase64 string `json:"package_base64"`
	Image         string `json:"image"`
	Digest        string `json:"digest"`
}
type Malware struct {
	Where     string `json:"where"`
	Path      string `json:"path"`
	Signature string `json:"signature"`
}
type Vulnerability struct {
	ID        string `json:"id"`
	Severity  string `json:"severity"`
	Package   string `json:"package"`
	Installed string `json:"installed"`
	Fixed     string `json:"fixed"`
}
type Secret struct {
	Where string `json:"where"`
	Path  string `json:"path"`
	Rule  string `json:"rule"`
}
type Image struct {
	Available     bool     `json:"available"`
	DigestMatches bool     `json:"digest_matches"`
	User          string   `json:"user"`
	ExposedPorts  []string `json:"exposed_ports"`
	Platforms     []string `json:"platforms"`
}
type Engine struct {
	ClamAV         string `json:"clamav"`
	ClamAVDB       string `json:"clamav_db"`
	Trivy          string `json:"trivy"`
	TrivyDBUpdated string `json:"trivy_db_updated"`
}
type Response struct {
	Verdict         string          `json:"verdict"`
	Error           string          `json:"error"`
	Malware         []Malware       `json:"malware"`
	Vulnerabilities []Vulnerability `json:"vulnerabilities"`
	Secrets         []Secret        `json:"secrets"`
	Image           Image           `json:"image"`
	Engine          Engine          `json:"engine"`
}

// Service serializes database updates and scans with the same mutex. A second
// request waits until the first scan, including its cleanup, has finished.
type Service struct {
	settings Settings
	runner   Runner
	token    string
	mu       sync.Mutex
}

func New(settings Settings, runner Runner) (*Service, error) {
	token, err := os.ReadFile(settings.TokenFile)
	if err != nil {
		return nil, fmt.Errorf("read scanner token: %w", err)
	}
	value := strings.TrimSpace(string(token))
	if len(value) < 32 {
		return nil, errors.New("scanner token must be at least 32 bytes")
	}
	if settings.RefreshInterval <= 0 || settings.MaxFiles <= 0 || settings.MaxRecursion <= 0 {
		return nil, errors.New("refresh interval and archive limits must be positive")
	}
	for _, size := range []string{settings.MaxFileSize, settings.MaxScanSize} {
		if !regexp.MustCompile(`^[1-9][0-9]*[KMG]?$`).MatchString(size) {
			return nil, errors.New("archive sizes must be positive bytes or K, M, G sizes")
		}
	}
	for _, dir := range []string{settings.WorkDir, settings.ClamDBDir, settings.TrivyCacheDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
	}
	if runner == nil {
		runner = ExecRunner{}
	}
	return &Service{settings: settings, runner: runner, token: value}, nil
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" && r.Method == http.MethodGet {
		if !s.Healthy() {
			http.Error(w, "scanner databases are not ready", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok\n")
		return
	}
	if r.URL.Path != "/v1/scan" {
		http.NotFound(w, r)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.token)) != 1 {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "use POST", http.StatusMethodNotAllowed)
		return
	}
	var req Request
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "invalid scan request", http.StatusBadRequest)
		return
	}
	var extra any
	if dec.Decode(&extra) != io.EOF || !imagePattern.MatchString(req.Image) || !digestPattern.MatchString(req.Digest) || req.PackageBase64 == "" {
		http.Error(w, "package_base64, image and sha256 digest are required", http.StatusBadRequest)
		return
	}
	data, err := base64.StdEncoding.DecodeString(req.PackageBase64)
	if err != nil || len(data) == 0 {
		http.Error(w, "invalid package_base64", http.StatusBadRequest)
		return
	}
	result := s.Scan(r.Context(), data, req.Image, req.Digest)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

var imagePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]*$`)
var digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func nonempty(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}
func (s *Service) Healthy() bool {
	clam := false
	for _, name := range []string{"daily.cvd", "daily.cld", "main.cvd", "main.cld"} {
		clam = clam || nonempty(filepath.Join(s.settings.ClamDBDir, name))
	}
	return clam && nonempty(filepath.Join(s.settings.TrivyCacheDir, "db", "trivy.db")) && nonempty(filepath.Join(s.settings.TrivyCacheDir, "db", "metadata.json"))
}

// Refresh attempts both engines even when one update fails, preserving the last
// usable database on a transient download failure. Tools own their database format.
func (s *Service) Refresh(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var failures []error
	if _, err := s.run(ctx, s.settings.Freshclam, "--stdout", "--datadir="+s.settings.ClamDBDir); err != nil {
		failures = append(failures, err)
	}
	if _, err := s.run(ctx, s.settings.Trivy, "image", "--cache-dir", s.settings.TrivyCacheDir, "--download-db-only"); err != nil {
		failures = append(failures, err)
	}
	if !s.Healthy() {
		failures = append(failures, errors.New("scanner databases are not ready"))
	}
	return errors.Join(failures...)
}

// RunRefresh refreshes immediately and then at the configured interval. It stops
// on cancellation. Report receives update errors without stopping HTTP service.
func (s *Service) RunRefresh(ctx context.Context, report func(error)) {
	update := func() {
		if err := s.Refresh(ctx); err != nil && report != nil {
			report(err)
		}
	}
	update()
	ticker := time.NewTicker(s.settings.RefreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			update()
		}
	}
}
func (s *Service) run(ctx context.Context, tool string, args ...string) ([]byte, error) {
	out, stderr, err := s.runner.Run(ctx, tool, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %s", filepath.Base(tool), err, strings.TrimSpace(string(stderr)))
	}
	return out, nil
}

func (s *Service) Scan(ctx context.Context, pkg []byte, image, digest string) Response {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := Response{Verdict: "clean", Malware: []Malware{}, Vulnerabilities: []Vulnerability{}, Secrets: []Secret{}, Image: Image{ExposedPorts: []string{}, Platforms: []string{}}}
	fail := func(err error) Response { result.Verdict = "error"; result.Error = err.Error(); return result }
	if !s.Healthy() {
		return fail(errors.New("scanner databases are not ready"))
	}
	if !imagePattern.MatchString(image) || !digestPattern.MatchString(digest) {
		return fail(errors.New("invalid image or digest"))
	}
	dir, err := os.MkdirTemp(s.settings.WorkDir, "scan-")
	if err != nil {
		return fail(err)
	}
	defer os.RemoveAll(dir)
	ctx = context.WithValue(ctx, tempDirectoryKey{}, dir)
	if err = s.engine(ctx, &result.Engine); err != nil {
		return fail(err)
	}
	packageFile := filepath.Join(dir, "package.bin")
	if err = os.WriteFile(packageFile, pkg, 0600); err != nil {
		return fail(err)
	}
	found, err := s.clamscan(ctx, packageFile, dir, "package")
	result.Malware = append(result.Malware, found...)
	if err != nil {
		return fail(err)
	}
	if len(result.Malware) > 0 {
		result.Verdict = "malware"
	}
	ref := image + "@" + digest
	actual, err := s.run(ctx, s.settings.Crane, "digest", ref)
	if err != nil {
		if imageUnavailable(err) {
			return result
		}
		return fail(err)
	}
	result.Image.Available = true
	actualDigest := strings.TrimSpace(string(actual))
	if !digestPattern.MatchString(actualDigest) {
		return fail(errors.New("crane returned an invalid digest"))
	}
	result.Image.DigestMatches = actualDigest == digest
	if !result.Image.DigestMatches {
		return result
	}
	config, err := s.run(ctx, s.settings.Crane, "config", ref)
	if err != nil {
		if imageUnavailable(err) {
			result.Image.Available = false
			return result
		}
		return fail(err)
	}
	var cfg struct {
		Architecture string `json:"architecture"`
		OS           string `json:"os"`
		Variant      string `json:"variant"`
		Config       *struct {
			User         string
			ExposedPorts map[string]json.RawMessage
		}
	}
	if err = json.Unmarshal(config, &cfg); err != nil {
		return fail(fmt.Errorf("parse crane config: %w", err))
	}
	if cfg.Config == nil || cfg.OS == "" || cfg.Architecture == "" {
		return fail(errors.New("incomplete crane image config"))
	}
	result.Image.User = cfg.Config.User
	for port := range cfg.Config.ExposedPorts {
		result.Image.ExposedPorts = append(result.Image.ExposedPorts, port)
	}
	sort.Strings(result.Image.ExposedPorts)
	manifest, err := s.run(ctx, s.settings.Crane, "manifest", ref)
	if err != nil {
		return fail(err)
	}
	var mf struct {
		SchemaVersion int `json:"schemaVersion"`
		Manifests     []struct {
			Platform struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
				Variant      string `json:"variant"`
			} `json:"platform"`
		} `json:"manifests"`
	}
	if err = json.Unmarshal(manifest, &mf); err != nil || mf.SchemaVersion != 2 {
		return fail(errors.New("invalid crane manifest"))
	}
	platforms := map[string]bool{}
	for _, m := range mf.Manifests {
		p := m.Platform
		if p.OS != "" && p.Architecture != "" {
			name := p.OS + "/" + p.Architecture
			if p.Variant != "" {
				name += "/" + p.Variant
			}
			platforms[name] = true
		}
	}
	if len(mf.Manifests) == 0 && cfg.OS != "" && cfg.Architecture != "" {
		name := cfg.OS + "/" + cfg.Architecture
		if cfg.Variant != "" {
			name += "/" + cfg.Variant
		}
		platforms[name] = true
	}
	for name := range platforms {
		result.Image.Platforms = append(result.Image.Platforms, name)
	}
	sort.Strings(result.Image.Platforms)
	if len(result.Image.Platforms) == 0 {
		return fail(errors.New("image has no platform information"))
	}
	rootfs := filepath.Join(dir, "rootfs.tar")
	if _, err = s.run(ctx, s.settings.Crane, "export", ref, rootfs); err != nil {
		return fail(err)
	}
	found, err = s.clamscan(ctx, rootfs, dir, "image")
	result.Malware = append(result.Malware, found...)
	if err != nil {
		return fail(err)
	}
	if len(result.Malware) > 0 {
		result.Verdict = "malware"
	}
	output, err := s.run(ctx, s.settings.Trivy, "image", "--cache-dir", s.settings.TrivyCacheDir, "--skip-db-update", "--image-src", "remote", "--scanners", "vuln,secret", "--format", "json", "--quiet", ref)
	if err != nil {
		return fail(err)
	}
	var report struct {
		SchemaVersion int
		Results       *[]struct {
			Target          string
			Vulnerabilities []struct{ VulnerabilityID, Severity, PkgName, InstalledVersion, FixedVersion string }
			Secrets         []struct{ RuleID string }
		}
	}
	if err = json.Unmarshal(output, &report); err != nil || (report.Results == nil && report.SchemaVersion != 2) {
		return fail(errors.New("invalid Trivy scan JSON: missing Results"))
	}
	if report.Results == nil {
		return result
	}
	for _, r := range *report.Results {
		for _, v := range r.Vulnerabilities {
			result.Vulnerabilities = append(result.Vulnerabilities, Vulnerability{v.VulnerabilityID, v.Severity, v.PkgName, v.InstalledVersion, v.FixedVersion})
		}
		for _, secret := range r.Secrets {
			result.Secrets = append(result.Secrets, Secret{"image", r.Target, secret.RuleID})
		}
	}
	return result
}

func imageUnavailable(err error) bool {
	var exit interface{ ExitCode() int }
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, text := range []string{"manifest_unknown", "manifest unknown", "name_unknown", "not found", "unauthorized", "denied", "no such host", "connection refused"} {
		if strings.Contains(msg, text) {
			return true
		}
	}
	return false
}

func (s *Service) clamscan(ctx context.Context, path, tempDir, where string) ([]Malware, error) {
	args := []string{"--no-summary", "--infected", "--scan-archive=yes", "--alert-exceeds-max=yes", "--database=" + s.settings.ClamDBDir, "--tempdir=" + tempDir, "--max-filesize=" + s.settings.MaxFileSize, "--max-scansize=" + s.settings.MaxScanSize, "--max-files=" + strconv.Itoa(s.settings.MaxFiles), "--max-recursion=" + strconv.Itoa(s.settings.MaxRecursion), path}
	out, stderr, err := s.runner.Run(ctx, s.settings.Clamscan, args...)
	combined := string(out) + "\n" + string(stderr)
	var found []Malware
	for _, line := range strings.Split(combined, "\n") {
		line = strings.TrimSpace(line)
		lower := strings.ToLower(line)
		if strings.Contains(lower, "heuristics.limits") || strings.Contains(lower, "limit exceeded") || strings.Contains(lower, "limits exceeded") || strings.Contains(lower, "size limit") || strings.Contains(lower, "exceeds the maximum") || strings.Contains(lower, "maximum recursion") {
			return found, fmt.Errorf("clamscan incomplete: %s", line)
		}
		if strings.HasSuffix(line, " FOUND") {
			entry := strings.TrimSuffix(line, " FOUND")
			i := strings.LastIndex(entry, ": ")
			if i < 0 {
				return found, errors.New("invalid clamscan FOUND line")
			}
			found = append(found, Malware{where, strings.TrimPrefix(entry[:i], tempDir+string(os.PathSeparator)), entry[i+2:]})
		}
		if strings.HasSuffix(line, " ERROR") || strings.Contains(lower, "warning:") || strings.Contains(lower, "error:") {
			return found, fmt.Errorf("clamscan incomplete: %s", line)
		}
	}
	if err != nil {
		var exit interface{ ExitCode() int }
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(found) == 0 {
			return found, fmt.Errorf("clamscan: %w: %s", err, strings.TrimSpace(combined))
		}
	}
	return found, nil
}

func (s *Service) engine(ctx context.Context, engine *Engine) error {
	clam, err := s.run(ctx, s.settings.Clamscan, "--database="+s.settings.ClamDBDir, "--version")
	if err != nil {
		return err
	}
	parts := strings.SplitN(strings.TrimSpace(string(clam)), "/", 2)
	if len(parts) != 2 {
		return errors.New("invalid ClamAV version or missing database version")
	}
	engine.ClamAV = parts[0]
	engine.ClamAVDB = parts[1]
	trivy, err := s.run(ctx, s.settings.Trivy, "version", "--cache-dir", s.settings.TrivyCacheDir, "--format", "json")
	if err != nil {
		return err
	}
	var version struct {
		Version         string
		VulnerabilityDB struct{ UpdatedAt string }
	}
	if err = json.Unmarshal(trivy, &version); err != nil || version.Version == "" || version.VulnerabilityDB.UpdatedAt == "" {
		return errors.New("invalid Trivy version or missing database metadata")
	}
	engine.Trivy = version.Version
	engine.TrivyDBUpdated = version.VulnerabilityDB.UpdatedAt
	return nil
}
