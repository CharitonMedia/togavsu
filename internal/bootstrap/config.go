package bootstrap

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// EnvNames is the normal core's pre-database environment. DemoSMTP is the
// hosting-only exception in a compiled public demo. Anything adjustable after
// the database is open belongs in the settings registry.
var EnvNames = []string{
	"TOGAVSU_DATABASE_URL",
	"TOGAVSU_ENCRYPTION_KEY",
	"TOGAVSU_DOMAIN",
	"TOGAVSU_SUPERVISOR_SECRET",
}

// Config is the pre-database configuration. EncryptionKey is raw 32 bytes.
type Config struct {
	DatabaseURL      string
	EncryptionKey    []byte
	Domain           string
	SupervisorSecret string
}

var domainName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)
var canonicalHTTPSPort = regexp.MustCompile(`^[1-9][0-9]*$`)

// Load reads EnvNames, falling back to the installed secret files.
func Load() (Config, error) {
	return LoadInstalledFrom(os.Getenv, secretsDir())
}

// LoadFrom reads EnvNames through getenv. Tests pass a stub.
func LoadFrom(getenv func(string) string) (Config, error) {
	if getenv == nil {
		return Config{}, fmt.Errorf("bootstrap: getenv is required")
	}
	values := make(map[string]string, len(EnvNames))
	for _, name := range EnvNames {
		values[name] = strings.TrimSpace(getenv(name))
	}
	cfg := Config{
		DatabaseURL:      values["TOGAVSU_DATABASE_URL"],
		Domain:           values["TOGAVSU_DOMAIN"],
		SupervisorSecret: values["TOGAVSU_SUPERVISOR_SECRET"],
	}
	if !strings.HasPrefix(cfg.DatabaseURL, "postgres://") && !strings.HasPrefix(cfg.DatabaseURL, "postgresql://") {
		return Config{}, fmt.Errorf("bootstrap: database URL must start with postgres:// or postgresql://")
	}
	key, err := base64.StdEncoding.DecodeString(values["TOGAVSU_ENCRYPTION_KEY"])
	if err != nil || len(key) != 32 {
		return Config{}, fmt.Errorf("bootstrap: encryption key must be standard base64 of 32 bytes")
	}
	cfg.EncryptionKey = key
	if !domainName.MatchString(cfg.Domain) {
		return Config{}, fmt.Errorf("bootstrap: domain must be a hostname or IPv4 address")
	}
	if len(cfg.SupervisorSecret) < 16 {
		return Config{}, fmt.Errorf("bootstrap: supervisor secret must be at least 16 characters")
	}
	return cfg, nil
}

// HTTPSPortName is the host HTTPS port staff type. Empty means 443. It is install
// binding, not one of the four bootstrap secrets, so it is not in EnvNames.
const HTTPSPortName = "TOGAVSU_HTTPS_PORT"

// HTTPSPort returns the validated HTTPS host port, defaulting to 443.
func HTTPSPort() (string, error) {
	return ParseHTTPSPort(os.Getenv(HTTPSPortName))
}

// ParseHTTPSPort accepts empty (443) or a canonical whole number from 1 to 65535.
// Leading or trailing spaces are rejected so Compose, Caddy, and Core agree.
func ParseHTTPSPort(raw string) (string, error) {
	if raw == "" {
		return "443", nil
	}
	if !canonicalHTTPSPort.MatchString(raw) {
		return "", fmt.Errorf("bootstrap: %s must be a whole number from 1 to 65535", HTTPSPortName)
	}
	port, err := strconv.Atoi(raw)
	if err != nil || port <= int(0) || port > domain.ModuleNetworkMaxPort {
		return "", fmt.Errorf("bootstrap: %s must be a whole number from 1 to 65535", HTTPSPortName)
	}
	return raw, nil
}

// PublicHost is the host staff type, with the HTTPS port when it is not 443.
func PublicHost(domain string) (string, error) {
	port, err := HTTPSPort()
	if err != nil {
		return "", err
	}
	host := domain
	if ip := net.ParseIP(domain); ip != nil && strings.Contains(domain, ":") {
		host = "[" + domain + "]"
	}
	if port == "443" {
		return host, nil
	}
	return host + ":" + port, nil
}

// AdminDatabaseURLName is read only by "core migrate": a superuser URL that seals the
// append-only tables (core.MigrateSealed). The serving core never reads it, so it is
// not in EnvNames.
const AdminDatabaseURLName = "TOGAVSU_ADMIN_DATABASE_URL"

// AdminDatabaseURL returns AdminDatabaseURLName, or "" when it is unset.
func AdminDatabaseURL() string {
	return strings.TrimSpace(os.Getenv(AdminDatabaseURLName))
}

// TestDatabaseURLName names the Postgres superuser URL the test harnesses
// (internal/testkit and pkg/modulekit/coretest) create their throwaway databases on.
// Nothing that serves the core reads it.
const TestDatabaseURLName = "TOGAVSU_TEST_DATABASE_URL"

// TestDatabaseURL returns TestDatabaseURLName, or "" when it is unset.
func TestDatabaseURL() string {
	return strings.TrimSpace(os.Getenv(TestDatabaseURLName))
}

// InCI reports whether CI is set, where a test harness without a database must fail
// rather than skip.
func InCI() bool {
	return os.Getenv("CI") != ""
}

// NetworkEnv is what a program that the core starts needs from this environment to reach
// the internet, as NAME=value lines. No secret of the server is among them.
func NetworkEnv() []string {
	var env []string
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS"} {
		if v := os.Getenv(name); v != "" {
			env = append(env, name+"="+v)
		}
	}
	return env
}

// ProgramEnv is the environment "core harness-exec" hands to the program it becomes. The
// core already cut it down to what that program needs.
func ProgramEnv() []string {
	return os.Environ()
}

// Run is "core check": it loads configuration and reports that the HTTP service is not started.
// It returns 0 when the four bootstrap values are valid and 2 when they are not.
func Run(args []string, stdout, stderr io.Writer) int {
	return runConfig(Load, stdout, stderr)
}

// RunFrom is Run with an injectable environment reader.
func RunFrom(_ []string, getenv func(string) string, stdout, stderr io.Writer) int {
	return runConfig(func() (Config, error) { return LoadFrom(getenv) }, stdout, stderr)
}

func runConfig(load func() (Config, error), stdout, stderr io.Writer) int {
	cfg, err := load()
	if err != nil {
		fmt.Fprintln(stderr, err.Error())
		return 2
	}
	fmt.Fprintf(stdout, "togavsu core: bootstrap configuration accepted; domain=%s; check only: HTTP service and migrations are not started\n", cfg.Domain)
	return 0
}

// SetupDatabaseURL reads the installed database address for maintenance callers
// that do not need the other bootstrap values. No installer file is changed.
func SetupDatabaseURL() (string, error) {
	if raw := strings.TrimSpace(os.Getenv("TOGAVSU_DATABASE_URL")); raw != "" {
		return raw, nil
	}
	return installedValue(os.Getenv, secretsDir(), "TOGAVSU_DATABASE_URL", "database_url")
}

func secretsDir() string {
	if dir := os.Getenv("TOGAVSU_SECRETS_DIR"); dir != "" {
		return dir
	}
	return "/appsecrets"
}

// installedValue follows the installer's whitespace trimming without rewriting files.
func installedValue(getenv func(string) string, dir, name, file string) (string, error) {
	if value := strings.TrimSpace(getenv(name)); value != "" {
		return value, nil
	}
	raw, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		return "", fmt.Errorf("bootstrap: cannot read installed %s: %w", file, err)
	}
	value := trimInstalled(raw)
	if value == "" {
		return "", fmt.Errorf("bootstrap: installed %s is empty", file)
	}
	return value, nil
}

func trimInstalled(raw []byte) string {
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune(" \t\n\r", r) {
			return -1
		}
		return r
	}, string(raw))
}

// LoadInstalledFrom is shared by serving core, entrypoint and compose exec commands.
// Explicit environment values win; an installed domain must still agree with them.
func LoadInstalledFrom(getenv func(string) string, dir string) (Config, error) {
	values := make(map[string]string)
	for name, file := range map[string]string{
		"TOGAVSU_DATABASE_URL": "database_url", "TOGAVSU_ENCRYPTION_KEY": "field_key",
		"TOGAVSU_SUPERVISOR_SECRET": "supervisor_token", "TOGAVSU_DOMAIN": "domain",
	} {
		value, err := installedValue(getenv, dir, name, file)
		if err != nil {
			return Config{}, err
		}
		values[name] = value
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "domain")); err == nil {
		if domain := trimInstalled(raw); domain != "" && values["TOGAVSU_DOMAIN"] != domain {
			return Config{}, errors.New("bootstrap: TOGAVSU_DOMAIN does not match the installed domain")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return Config{}, fmt.Errorf("bootstrap: cannot read installed domain: %w", err)
	}

	// ponytail: hex field keys remain accepted, ceiling: two on-disk encodings,
	// upgrade: reject hex, trigger: bootstrap no longer finds a hex field_key.
	// Earlier installers wrote hex; environment keys keep their base64-only contract.
	if strings.TrimSpace(getenv("TOGAVSU_ENCRYPTION_KEY")) == "" && len(values["TOGAVSU_ENCRYPTION_KEY"]) == 64 {
		if key, err := hex.DecodeString(values["TOGAVSU_ENCRYPTION_KEY"]); err == nil {
			values["TOGAVSU_ENCRYPTION_KEY"] = base64.StdEncoding.EncodeToString(key)
		}
	}
	return LoadFrom(func(name string) string { return values[name] })
}
