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

	"github.com/CharitonMedia/togavsu/internal/netpolicy"
)

// Runner is the process boundary. Tool names are resolved on PATH by ExecRunner.
// Stdout stays separate from stderr so tool diagnostics cannot corrupt JSON.
type Runner interface {
	Run(context.Context, string, ...string) ([]byte, []byte, error)
	RunTo(context.Context, io.Writer, string, ...string) ([]byte, error)
}
type ExecRunner struct{}

type tempDirectoryKey struct{}

func (ExecRunner) Run(ctx context.Context, tool string, args ...string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, tool, args...)
	cmd.Env = toolEnvironment(ctx)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return []byte(stdout.String()), []byte(stderr.String()), err
}

// RunTo streams large tool output directly to its bounded destination.
func (ExecRunner) RunTo(ctx context.Context, dst io.Writer, tool string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, tool, args...)
	cmd.Env = toolEnvironment(ctx)
	var stderr strings.Builder
	cmd.Stdout, cmd.Stderr = dst, &stderr
	err := cmd.Run()
	return []byte(stderr.String()), err
}

type cappedWriter struct {
	dst       io.Writer
	remaining int64
	exceeded  bool
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		w.exceeded = true
		n, err := w.dst.Write(p[:int(w.remaining)])
		w.remaining -= int64(n)
		if err != nil {
			return n, err
		}
		return n, errors.New("image export exceeds size cap")
	}
	n, err := w.dst.Write(p)
	w.remaining -= int64(n)
	return n, err
}
func sizeBytes(size string) (int64, error) {
	multiplier := int64(1)
	if len(size) > 0 {
		switch size[len(size)-1] {
		case 'K':
			multiplier = 1 << 10
		case 'M':
			multiplier = 1 << 20
		case 'G':
			multiplier = 1 << 30
		}
		if multiplier != 1 {
			size = size[:len(size)-1]
		}
	}
	n, err := strconv.ParseInt(size, 10, 64)
	if err != nil || n <= 0 || n > (1<<63-1)/multiplier {
		return 0, errors.New("invalid size cap")
	}
	return n * multiplier, nil
}

type Settings struct {
	AllowedInsecureRegistries                    []string
	RegistryResolver                             netpolicy.Resolver
	TokenFile, WorkDir, ClamDBDir, TrivyCacheDir string
	Clamscan, Freshclam, Trivy, Crane            string
	RefreshInterval                              time.Duration
	MaxFileSize, MaxScanSize                     string
	MaxExportSize                                string
	MaxFiles, MaxRecursion                       int
}

func DefaultSettings() Settings {
	return Settings{TokenFile: "/scannersecrets/scanner_token", WorkDir: "/tmp/togavsu-scanner", ClamDBDir: "/var/lib/clamav", TrivyCacheDir: "/var/cache/trivy", Clamscan: "clamscan", Freshclam: "freshclam", Trivy: "trivy", Crane: "crane", RefreshInterval: 6 * time.Hour, MaxFileSize: "2048M", MaxScanSize: "8192M", MaxFiles: 1000000, MaxRecursion: 64}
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
	Where     string `json:"where,omitempty"`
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
	Encrypted       []Malware       `json:"encrypted"`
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
	if err := netpolicy.ValidateInsecureRegistries(settings.AllowedInsecureRegistries); err != nil {
		return nil, err
	}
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
	if settings.MaxExportSize == "" {
		settings.MaxExportSize = settings.MaxScanSize
	}
	for _, size := range []string{settings.MaxFileSize, settings.MaxScanSize, settings.MaxExportSize} {
		if _, err := sizeBytes(size); err != nil || !regexp.MustCompile(`^[1-9][0-9]*[KMG]?$`).MatchString(size) {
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
	if r.URL.Path != "/v1/scan" && r.URL.Path != "/v1/database" {
		http.NotFound(w, r)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.token)) != 1 {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	if r.URL.Path == "/v1/database" {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			http.Error(w, "use GET", http.StatusMethodNotAllowed)
			return
		}
		s.mu.Lock()
		database, err := s.clamDatabase(r.Context())
		s.mu.Unlock()
		if err != nil {
			http.Error(w, "ClamAV database metadata unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Engine{ClamAVDB: database})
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

var imagePattern = regexp.MustCompile(`^[a-zA-Z0-9\[][a-zA-Z0-9.\[\]_:/-]*$`)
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
	ctx, closeProxy, err := s.proxyContext(ctx)
	if err != nil {
		return err
	}
	defer closeProxy()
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

func (s *Service) Scan(ctx context.Context, pkg []byte, image, digest string) (result Response) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result = Response{Verdict: "clean", Malware: []Malware{}, Vulnerabilities: []Vulnerability{}, Secrets: []Secret{}, Image: Image{ExposedPorts: []string{}, Platforms: []string{}}}
	defer func() {
		malware := result.Malware[:0]
		for _, finding := range result.Malware {
			if strings.HasPrefix(finding.Signature, "Heuristics.Encrypted.") {
				result.Encrypted = append(result.Encrypted, finding)
			} else {
				malware = append(malware, finding)
			}
		}
		result.Malware = malware
		if result.Verdict == "malware" && len(malware) == 0 {
			result.Verdict = "clean"
		}
	}()
	fail := func(err error) Response { result.Verdict = "error"; result.Error = err.Error(); return result }
	if !s.Healthy() {
		return fail(errors.New("scanner databases are not ready"))
	}
	if !imagePattern.MatchString(image) || !digestPattern.MatchString(digest) {
		return fail(errors.New("invalid image or digest"))
	}
	if err := netpolicy.ValidateRegistry(ctx, image, s.settings.AllowedInsecureRegistries, s.settings.RegistryResolver); err != nil {
		return fail(err)
	}
	dir, err := os.MkdirTemp(s.settings.WorkDir, "scan-")
	if err != nil {
		return fail(err)
	}
	defer os.RemoveAll(dir)
	ctx = context.WithValue(ctx, tempDirectoryKey{}, dir)
	ctx, closeProxy, err := s.proxyContext(ctx)
	if err != nil {
		return fail(err)
	}
	defer closeProxy()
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
	manifest, err := s.run(ctx, s.settings.Crane, "manifest", ref)
	if err != nil {
		if imageUnavailable(err) {
			result.Image.Available = false
			return result
		}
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
	if len(mf.Manifests) == 0 {
		name, err := s.imageConfig(ctx, ref, nil, &result.Image)
		if err != nil {
			if imageUnavailable(err) {
				result.Image.Available = false
				return result
			}
			return fail(err)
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
	linuxPlatforms := 0
	for _, platform := range result.Image.Platforms {
		if !strings.HasPrefix(platform, "linux/") {
			continue
		}
		linuxPlatforms++
		where := "image"
		platformArgs := []string{}
		if len(mf.Manifests) > 0 {
			where += " " + platform
			platformArgs = []string{"--platform", platform}
			if _, err := s.imageConfig(ctx, ref, platformArgs, &result.Image); err != nil {
				if imageUnavailable(err) {
					result.Image.Available = false
					return result
				}
				return fail(err)
			}

		}
		rootfs := filepath.Join(dir, "rootfs.tar")
		file, err := os.OpenFile(rootfs, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
		if err != nil {
			return fail(err)
		}
		capBytes, _ := sizeBytes(s.settings.MaxExportSize)
		writer := &cappedWriter{dst: file, remaining: capBytes}
		stderr, exportErr := s.runner.RunTo(ctx, writer, s.settings.Crane, append([]string{"export", ref, "-"}, platformArgs...)...)
		closeErr := file.Close()
		if writer.exceeded {
			return fail(fmt.Errorf("image export exceeds size cap (%s)", s.settings.MaxExportSize))
		}
		if exportErr != nil {
			exportErr = fmt.Errorf("crane export: %w: %s", exportErr, stderr)
			if imageUnavailable(exportErr) {
				result.Image.Available = false
				return result
			}
			return fail(exportErr)
		}
		if closeErr != nil {
			return fail(closeErr)
		}
		found, err = s.clamscan(ctx, rootfs, dir, where)
		result.Malware = append(result.Malware, found...)
		if err != nil {
			return fail(err)
		}
		if len(result.Malware) > 0 {
			result.Verdict = "malware"
		}
		output, err := s.run(ctx, s.settings.Trivy, append([]string{"image", "--cache-dir", s.settings.TrivyCacheDir, "--skip-db-update", "--image-src", "remote", "--scanners", "vuln,secret", "--format", "json", "--quiet", ref}, platformArgs...)...)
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
			continue
		}
		for _, r := range *report.Results {
			for _, v := range r.Vulnerabilities {
				result.Vulnerabilities = append(result.Vulnerabilities, Vulnerability{where, v.VulnerabilityID, v.Severity, v.PkgName, v.InstalledVersion, v.FixedVersion})
			}
			for _, secret := range r.Secrets {
				result.Secrets = append(result.Secrets, Secret{where, r.Target, secret.RuleID})
			}
		}
	}
	if linuxPlatforms == 0 {
		return fail(errors.New("image has no linux platforms"))
	}
	sort.Strings(result.Image.ExposedPorts)
	result.Image.ExposedPorts = compactStrings(result.Image.ExposedPorts)
	return result
}

func compactStrings(in []string) []string {
	out := in[:0]
	for _, v := range in {
		if len(out) == 0 || out[len(out)-1] != v {
			out = append(out, v)
		}
	}
	return out
}

func imageUnavailable(err error) bool {
	var exit interface{ ExitCode() int }
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, text := range []string{"manifest_unknown", "manifest unknown", "name_unknown"} {
		if strings.Contains(msg, text) {
			return true
		}
	}
	return regexp.MustCompile(`(?i)(\b404\s+not found\b|\bstatus(?: code)?[: ]+404\b|(?:^|: )404$)`).MatchString(msg)
}

func (s *Service) clamscan(ctx context.Context, path, tempDir, where string) ([]Malware, error) {
	args := []string{"--no-summary", "--infected", "--scan-archive=yes", "--alert-encrypted=yes", "--alert-exceeds-max=yes", "--database=" + s.settings.ClamDBDir, "--tempdir=" + tempDir, "--max-filesize=" + s.settings.MaxFileSize, "--max-scansize=" + s.settings.MaxScanSize, "--max-files=" + strconv.Itoa(s.settings.MaxFiles), "--max-recursion=" + strconv.Itoa(s.settings.MaxRecursion), "--max-scantime=0", path}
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

// ClamAV's version output includes the daily database sequence and build date.
func (s *Service) clamDatabase(ctx context.Context) (string, error) {
	clam, err := s.run(ctx, s.settings.Clamscan, "--database="+s.settings.ClamDBDir, "--version")
	if err != nil {
		return "", err
	}
	parts := strings.SplitN(strings.TrimSpace(string(clam)), "/", 2)
	if len(parts) != 2 || parts[1] == "" {
		return "", errors.New("invalid ClamAV version or missing database version")
	}
	return parts[1], nil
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

// Read the selected platform's config, merging ports so every platform is checked.
func (s *Service) imageConfig(ctx context.Context, ref string, platformArgs []string, image *Image) (string, error) {
	raw, err := s.run(ctx, s.settings.Crane, append([]string{"config", ref}, platformArgs...)...)
	if err != nil {
		return "", err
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
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return "", fmt.Errorf("parse crane config: %w", err)
	}
	if cfg.Config == nil || cfg.OS == "" || cfg.Architecture == "" {
		return "", errors.New("incomplete crane image config")
	}
	image.User = cfg.Config.User
	for port := range cfg.Config.ExposedPorts {
		image.ExposedPorts = append(image.ExposedPorts, port)
	}
	name := cfg.OS + "/" + cfg.Architecture
	if cfg.Variant != "" {
		name += "/" + cfg.Variant
	}
	return name, nil
}
