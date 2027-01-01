// Command core is the Togavsu application server.
//
//	core              refuse an unsealed database (core.Config.RequireSealed), migrate,
//	                  seed reference rows, and serve HTTP on :8080
//	core check        validate the four bootstrap values and exit
//	core migrate      apply the migrations as the core role and seal the append-only tables
//	                  (TOGAVSU_ADMIN_DATABASE_URL is a superuser and is required; see
//	                  core.MigrateSealed), verify the seal,
//	                  print migrated=true|false, applied=<versions>,
//	                  renumbered=true when a moved migration took its new number in the
//	                  ledger, and migrate-report=done in one write, and exit; Compose's
//	                  migrate one-shot and the supervisor's update migrator run it. Each
//	                  migration runs in its own transaction; after a failure, applied=
//	                  names the ones that committed before it.
//	core migrate-down <v1,v2,...>
//	                  undo those core migrations with their down sections in one
//	                  transaction (core.RevertSealed); exit 3, having changed nothing, when
//	                  one has no down section. It prints reverted=<versions> as soon as the
//	                  undo commits and reverted=none when it surely changed nothing. The
//	                  supervisor runs it to undo an update.
//	core setup-link   print the first-run URL with its current code; refuse a finished install
//	core setup-code   replace the first-run code and print it; refuse a finished install
//	core harness-exec --write DIR --read DIR -- PROGRAM ARGS
//	                  become a provider's sign-in program, confined to those folders
//	core healthcheck  exit 0 when this container's /api/v1/health answers 200 (image HEALTHCHECK)
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/CharitonMedia/togavsu/internal/bootstrap"
	"github.com/CharitonMedia/togavsu/internal/core"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/harness"
)

// listen is the container port Caddy proxies to (deploy/caddy/Caddyfile CORE_UPSTREAM).
const listen = ":8080"

// healthURL is what the image HEALTHCHECK asks; the supervisor waits on that status.
const healthURL = "http://127.0.0.1:8080/api/v1/health"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "check":
			os.Exit(bootstrap.Run(os.Args, os.Stdout, os.Stderr))
		case "harness-exec":
			err := harness.Exec(os.Args[2:], bootstrap.ProgramEnv())
			fmt.Fprintln(os.Stderr, "core harness-exec:", err)
			os.Exit(1)
		case "healthcheck":
			os.Exit(healthcheck(healthURL, os.Stderr))
		case "setup-link":
			os.Exit(setupLink(context.Background(), os.Stdout, os.Stderr))
		case "setup-code":
			os.Exit(setupCode(context.Background(), os.Stdout, os.Stderr))
		case "migrate":
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			os.Exit(migrate(ctx, os.Stdout, os.Stderr))
		case "migrate-down":
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			os.Exit(migrateDown(ctx, os.Args[2:], os.Stdout, os.Stderr))
		default:
			if code, ok := demoCommand(os.Args[1], os.Args[2:]); ok {
				os.Exit(code)
			}
			fmt.Fprintf(os.Stderr, "core: unknown command %q\n", os.Args[1])
			os.Exit(2)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(serve(ctx, os.Stdout, os.Stderr))
}

// migrate prints migrated=true and the applied versions when any migration committed,
// so the supervisor knows what to undo if a later migration or the new core fails.
// Each runs in its own transaction, so a failed run still names the ones before it.
func migrate(ctx context.Context, stdout, stderr io.Writer) int {
	cfg, err := bootstrap.Load()
	if err != nil {
		fmt.Fprintln(stderr, err.Error())
		return 2
	}
	applied, renumbered, err := core.MigrateSealedReport(ctx, cfg.DatabaseURL, bootstrap.AdminDatabaseURL())
	if errors.Is(err, db.ErrCommitUnknown) {
		// Which migrations committed isn't known, so no migrated= line: the
		// supervisor reads that as an unknown outcome and changes nothing.
		fmt.Fprintln(stderr, "core: migrate:", err.Error())
		return 1
	}
	// One write, ending in migrate-report=done: the supervisor reads a report
	// without that line as cut off, so an unknown outcome.
	_, _ = io.WriteString(stdout, migrateReport(applied, renumbered))
	if err != nil {
		fmt.Fprintln(stderr, "core: migrate:", err.Error())
		return 1
	}
	// Only a move in from another program uses it, so a server that won't make it still
	// starts; the page that needs it says what to do.
	if err := core.EnsurePracticeDatabase(ctx, cfg.DatabaseURL, bootstrap.AdminDatabaseURL()); err != nil {
		fmt.Fprintln(stderr, "core: migrate: the practice copy's database:", err.Error())
	}
	return 0
}

// migrateReport is what core migrate prints once its database work is over.
// renumbered=true says a moved migration took its new number in the ledger, which
// undoing the applied versions doesn't put back, so the database changed even with
// none applied.
func migrateReport(applied []int, renumbered bool) string {
	report := fmt.Sprintf("migrated=%t\n", len(applied) > 0 || renumbered)
	if len(applied) > 0 {
		report += "applied=" + joinVersions(applied) + "\n"
	}
	if renumbered {
		report += "renumbered=true\n"
	}
	return report + "migrate-report=done\n"
}

// migrateDown undoes the core migrations listed in args[0] (comma-separated). It exits
// 0 when they were undone, 3 when one has no down section (nothing changed), 2 for a
// bad command line or configuration and 1 for any other failure.
func migrateDown(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "core: migrate-down takes one comma-separated list of versions")
		return 2
	}
	versions, err := parseVersions(args[0])
	if err != nil {
		fmt.Fprintln(stderr, "core: migrate-down:", err.Error())
		return 2
	}
	cfg, err := bootstrap.Load()
	if err != nil {
		fmt.Fprintln(stderr, err.Error())
		return 2
	}
	// reverted=<versions> goes out the moment the undo commits, and reverted=none
	// when it surely changed nothing. The supervisor reads a run with neither line
	// (killed, or a COMMIT that errored) as an unknown outcome.
	committed := false
	err = core.RevertSealed(ctx, cfg.DatabaseURL, bootstrap.AdminDatabaseURL(), versions, func() {
		committed = true
		fmt.Fprintf(stdout, "reverted=%s\n", joinVersions(versions))
	})
	if err == nil {
		return 0
	}
	fmt.Fprintln(stderr, "core: migrate-down:", err.Error())
	if !committed && !errors.Is(err, db.ErrCommitUnknown) {
		fmt.Fprintln(stdout, "reverted=none")
	}
	if errors.Is(err, db.ErrNotReversible) {
		return 3
	}
	return 1
}

func joinVersions(versions []int) string {
	parts := make([]string, len(versions))
	for i, v := range versions {
		parts[i] = strconv.Itoa(v)
	}
	return strings.Join(parts, ",")
}

func parseVersions(raw string) ([]int, error) {
	var out []int
	for _, part := range strings.Split(raw, ",") {
		v, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || v < 1 {
			return nil, fmt.Errorf("version %q", part)
		}
		out = append(out, v)
	}
	return out, nil
}

func healthcheck(url string, stderr io.Writer) int {
	client := &http.Client{Timeout: 3 * time.Second}
	res, err := client.Get(url)
	if err != nil {
		fmt.Fprintln(stderr, err.Error())
		return 1
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, res.Body)
	if res.StatusCode != http.StatusOK {
		fmt.Fprintln(stderr, "health", res.Status)
		return 1
	}
	return 0
}

func serve(ctx context.Context, stdout, stderr io.Writer) int {
	cfg, err := bootstrap.Load()
	if err != nil {
		fmt.Fprintln(stderr, err.Error())
		return 2
	}
	// The serving core never holds the superuser URL; only core migrate does.
	if bootstrap.AdminDatabaseURL() != "" {
		fmt.Fprintln(stderr, "core: refusing to serve with "+bootstrap.AdminDatabaseURLName+" set; only core migrate may hold the superuser url")
		return 2
	}
	publicHost, err := bootstrap.PublicHost(cfg.Domain)
	if err != nil {
		fmt.Fprintln(stderr, err.Error())
		return 2
	}
	app, err := core.Open(ctx, core.Config{DatabaseURL: cfg.DatabaseURL, Key: cfg.EncryptionKey, Domain: publicHost,
		SupervisorURL: core.SupervisorURL, SupervisorSecret: cfg.SupervisorSecret, RequireSealed: true, HarnessConfine: []string{"/proc/self/exe", "harness-exec"}, HarnessNetwork: bootstrap.NetworkEnv()})
	if err != nil {
		fmt.Fprintln(stderr, err.Error())
		return 1
	}
	defer app.Close()
	// Log lines carry the firm's time zone, as set on the admin page, not the container's.
	lines := app.FirmLog(stderr)
	log.SetFlags(0)
	log.SetOutput(lines)
	srv := &http.Server{Addr: listen, Handler: app.Handler(), ReadHeaderTimeout: 10 * time.Second, ErrorLog: log.New(lines, "http: ", 0)}
	proxyListener, err := initializeModuleEgress(ctx, app, moduleProxyListener, stdout)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	proxyServer := &http.Server{Handler: app.EgressProxy(), BaseContext: func(net.Listener) context.Context { return ctx }}
	done := make(chan error, 2)
	if proxyListener != nil {
		defer proxyListener.Close()
		go func() { done <- proxyServer.Serve(proxyListener) }()
	}
	defer proxyServer.Close()
	go func() { done <- srv.ListenAndServe() }()
	fmt.Fprintf(stdout, "togavsu core: serving domain=%s on %s\n", cfg.Domain, listen)
	select {
	case err := <-done:
		fmt.Fprintln(stderr, err.Error())
		return 1
	case <-ctx.Done():
	}
	shut, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	app.StopRestores()
	defer app.WaitRestores(shut)
	if err := proxyServer.Shutdown(shut); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := srv.Shutdown(shut); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintln(stderr, err.Error())
		return 1
	}
	return 0
}

// setupCode shares the serving core's database without opening another core process.
func setupCode(ctx context.Context, stdout, stderr io.Writer) int {
	cfg, err := bootstrap.Load()
	if err != nil {
		fmt.Fprintln(stderr, err.Error())
		return 2
	}
	if err := core.RegenerateSetupCode(ctx, cfg.DatabaseURL, cfg.EncryptionKey, stdout); err != nil {
		fmt.Fprintln(stderr, err.Error())
		return 1
	}
	return 0
}

func setupLink(ctx context.Context, stdout, stderr io.Writer) int {
	cfg, err := bootstrap.Load()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	publicHost, err := bootstrap.PublicHost(cfg.Domain)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if err := core.PrintSetupLink(ctx, cfg.DatabaseURL, cfg.EncryptionKey, publicHost, stdout); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

// Fixed container protocol; the supervisor configures this same proxy port.
const moduleProxyListen = ":" + domain.ModuleEgressProxyPort
