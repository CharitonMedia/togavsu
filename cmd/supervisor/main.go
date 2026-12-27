package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/CharitonMedia/togavsu/internal/supervisor"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		args = []string{"serve"}
	}
	switch args[0] {
	case "serve":
		return serve()
	case "healthcheck":
		return healthcheck()
	case "backup":
		return backupOnce()
	case "version":
		fmt.Println("togavsu-supervisor 0.0.0-scaffold")
		return nil
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func serve() error {
	cfg, err := supervisor.Load()
	if err != nil {
		return err
	}
	// Log lines carry the firm's time zone, as set on the admin page. Lines written before
	// the settings are read are in UTC.
	var current atomic.Pointer[supervisor.LiveSettings]
	zone := func() *time.Location { return current.Load().Zone() }
	log := slog.New(supervisor.ScrubHandler{Next: slog.NewJSONHandler(os.Stdout, nil), Zone: zone})
	slog.SetDefault(slog.New(supervisor.ScrubHandler{Next: slog.NewTextHandler(os.Stderr, nil), Zone: zone}))
	ops, live, err := wire(cfg)
	if err != nil {
		return err
	}
	current.Store(live)
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           supervisor.NewMux(cfg.Token, ops, log),
		ReadHeaderTimeout: 10 * time.Second,
	}
	if err := ops.Recover(context.Background()); err != nil {
		return err
	}
	if err := ops.Carryover.Recover(context.Background()); err != nil {
		log.Warn("carry-over recovery", "error", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	errc := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", cfg.Listen)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errc <- err
		}
	}()
	// A supervisor that stopped during a backup may have left modules quiet.
	go ops.Store.ResumeModules(ctx)
	go schedule(ctx, cfg, ops, live)
	select {
	case <-ctx.Done():
		return ops.Drain(srv)
	case err := <-errc:
		return err
	}
}

func backupOnce() error {
	cfg, err := supervisor.Load()
	if err != nil {
		return err
	}
	ops, _, err := wire(cfg)
	if err != nil {
		return err
	}
	meta, err := ops.CreateBackup(context.Background(), "manual")
	if err != nil {
		return err
	}
	fmt.Println(meta.ID)
	return nil
}

func healthcheck() error {
	listen := os.Getenv("SUPERVISOR_LISTEN")
	if listen == "" {
		listen = ":8081"
	}
	host := listen
	if host[0] == ':' {
		host = "127.0.0.1" + host
	}
	client := &http.Client{Timeout: 2 * time.Second}
	res, err := client.Get("http://" + host + "/health")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("health %s", res.Status)
	}
	return nil
}

func wire(cfg supervisor.Config) (*supervisor.Operations, *supervisor.LiveSettings, error) {
	if err := os.MkdirAll(cfg.BackupDir, 0o700); err != nil {
		return nil, nil, err
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, nil, err
	}
	// Shared with the core (CoreUID/CoreGID, mode 0770). PrepareMailOutboxDir
	// Chmods/Chowns even when the named volume already exists as root:root 0755,
	// which MkdirAll alone would leave undrainable (CORE-05).
	if err := supervisor.PrepareMailOutboxDir(cfg.MailOutboxDir); err != nil {
		return nil, nil, err
	}
	// Notices queued under the old supervisor data path before the dedicated mail
	// volume must move with the upgrade, or update-failure mail is silently orphaned.
	if err := supervisor.MigrateLegacyMailOutbox(cfg.DataDir, cfg.MailOutboxDir); err != nil {
		return nil, nil, err
	}
	ledger := supervisor.OpenLedger(filepath.Join(cfg.DataDir, "ledger.jsonl"))
	journal := supervisor.OpenJournal(filepath.Join(cfg.DataDir, "restore-journal.jsonl"))
	updateJournal := supervisor.OpenUpdateJournal(filepath.Join(cfg.DataDir, "update-journal.jsonl"))
	outbox := supervisor.OpenOutbox(filepath.Join(cfg.MailOutboxDir, supervisor.MailOutboxFile))
	coreFiles := supervisor.CoreFiles{Upstream: supervisor.UpstreamFrom(cfg.UpstreamFile), Token: cfg.Token}
	store := &supervisor.Store{
		Dir:            cfg.BackupDir,
		Dump:           supervisor.DumpCommand("pg_dump", cfg.DatabaseURL),
		DumpSnapshot:   supervisor.SnapshotDumpCommand("psql", "pg_dump", cfg.DatabaseURL),
		FileBytes:      coreFiles.Export,
		FieldKey:       supervisor.DatabaseFieldKey("psql", cfg.DatabaseURL, cfg.FieldKey),
		Book:           &supervisor.DestinationBook{Path: filepath.Join(cfg.DataDir, "destinations.json"), Key: cfg.FieldKey},
		Outbox:         outbox,
		MaxImportBytes: cfg.RestoreMaxBytes,
		// Before a backup pauses a module it asks the core to have the module finish
		// its in-flight work, and after the copy to let it go on.
		Quiesce: supervisor.CoreQuiesce{Upstream: supervisor.UpstreamFrom(cfg.UpstreamFile), Token: cfg.Token},
	}
	if err := store.RecoverPlaintext(); err != nil {
		return nil, nil, err
	}
	docker := &supervisor.DockerRuntime{
		Client:               supervisor.DockerSocketClient(cfg.DockerSocket),
		Network:              cfg.DockerNetwork,
		ModuleNetwork:        cfg.ModuleNetwork,
		Project:              cfg.Project,
		CategoryModelNetwork: cfg.CategoryModelNetwork,
		Env:                  supervisor.CoreEnv(),
		LogDir:               cfg.LogDir,
		Volumes: supervisor.CoreVolumes{AppSecrets: cfg.AppSecretsVolume, AdminSecrets: cfg.AdminSecretsVolume,
			BackupKey: cfg.BackupKeyVolume, Data: cfg.CoreDataVolume, MailOutbox: cfg.MailOutboxVolume},
	}
	// Every backup, the safety backup a restore takes included, copies each
	// module data volume; a restore writes them back after the database.
	store.ModuleData = docker
	// A supervisor that stopped mid-copy may have left a module paused or stopped;
	// Operations.Recover settles that once the restore journal is recovered.
	// The admin page settings, reread before each scheduling decision. The
	// first read that works saves the environment values as settings.
	fallback, err := cfg.ScheduleSettings()
	if err != nil {
		return nil, nil, err
	}
	live := supervisor.NewLiveSettings(fallback, supervisor.DatabaseSettings("psql", cfg.DatabaseURL))
	live.Seed = supervisor.DatabaseSeeder("psql", cfg.DatabaseURL)
	demoCheck := func(ctx context.Context) (bool, error) { return supervisor.PublicDemoCore(ctx, docker) }
	updater := &supervisor.Updater{
		PublicDemo: demoCheck,
		Window:     fallback.Schedule.Window,
		Paused:     fallback.Paused,
		Live:       live.Settings,
		Registry:   supervisor.IndexRegistry{URL: cfg.ReleaseIndexURL, HTTP: &http.Client{Timeout: 30 * time.Second}},
		Verifier:   supervisor.CLIVerifier{Cosign: cfg.CosignBin, KeyPath: cfg.CosignKey, Flags: cfg.CosignFlags},
		Runtime:    docker,
		Migrator:   supervisor.DockerMigrator{Docker: docker},
		Backup: func(ctx context.Context, reason string) (supervisor.BackupMeta, error) {
			pass, err := cfg.ReloadPassphrase()
			if err != nil {
				return supervisor.BackupMeta{}, err
			}
			store.Passphrase = pass
			return store.Create(ctx, reason)
		},
		// A failed update undoes its migrations in place; Restore (set below,
		// once ops exists) is the fallback when a migration can't be undone.
		Reverter: supervisor.DockerMigrator{Docker: docker},
		Proxy:    &supervisor.CaddyProxy{AdminURL: "http://localhost", AdminSocket: cfg.CaddyAdminSocket, UpstreamFile: cfg.UpstreamFile},
		Notify: func(ctx context.Context, subject, body string) {
			_ = outbox.Notify(ctx, subject, body)
		},
		Ledger:        ledger,
		HealthTimeout: time.Minute,
		Journal:       updateJournal,
		UpstreamFile:  cfg.UpstreamFile,
	}
	ops := &supervisor.Operations{
		PublicDemo:    demoCheck,
		Store:         store,
		Updater:       updater,
		Runtime:       docker,
		Gate:          &supervisor.Gate{},
		Ledger:        ledger,
		Journal:       journal,
		UpdateJournal: updateJournal,
		Catalog:       supervisor.PostgresCatalog{Bin: "psql", AdminURL: cfg.AdminDatabaseURL},
		Outbox:        outbox,
		Passphrase:    cfg.ReloadPassphrase,
		RestoreFiles:  coreFiles.Import,
		ApplyRestore: func(ctx context.Context, payload supervisor.RestorePayload) error {
			return supervisor.ApplyProductRestore(ctx, "psql", cfg.AdminDatabaseURL, cfg.DatabaseURL, cfg.FieldKey, payload)
		},
		Measure: supervisor.MeasureCommand("psql", cfg.AdminDatabaseURL),
	}
	// A restore rolls back the transactions Togavsu prepared for two-phase commit in the
	// core database before its safety backup. It needs the admin role on that database.
	if cfg.AdminDatabaseURL != "" {
		ops.ClearPrepared = supervisor.ClearPreparedCommand("psql", cfg.AdminDatabaseURL, cfg.DatabaseURL)
	}
	// Carry-over needs the admin role on the core database. Without it a restore still
	// runs; the work saved after the backup stays in the safety backup.
	carryURL, err := supervisor.CarryDatabaseURL(cfg.AdminDatabaseURL, cfg.DatabaseURL)
	var carryApp, carryAppURL string
	if err == nil {
		// Carry-over writes a sealed ledger table as the core's role, as the core does.
		carryApp, err = supervisor.CarryAppRole(cfg.AdminDatabaseURL, cfg.DatabaseURL)
	}
	if err == nil {
		// The write and the reads that can run a module's code log in as the core's role,
		// never as the admin ("" when the core logs in as the admin).
		carryAppURL, err = supervisor.CarryAppURL(cfg.AdminDatabaseURL, cfg.DatabaseURL)
	}
	if err != nil {
		slog.Warn("carry-over is off: work saved after a restored backup won't be listed", "error", err)
	} else {
		ops.Carryover = &supervisor.Carryover{
			Store: &supervisor.CarryStore{Dir: supervisor.CarryDir(cfg.BackupDir), Passphrase: cfg.ReloadPassphrase,
				Key: cfg.FieldKey, Outbox: outbox},
			Backups: store,
			DB: supervisor.PsqlCarry{Bin: "psql", URL: carryURL, App: carryApp, AppURL: carryAppURL,
				FieldKey: supervisor.DatabaseFieldKey("psql", carryURL, cfg.FieldKey)},
			FieldKey: supervisor.DatabaseFieldKey("psql", carryURL, cfg.FieldKey),
			Objects:  coreFiles,
			Runtime:  docker,
			Outbox:   outbox,
			Gate:     ops.Gate,
		}
		// A bring-back waits for a restore or an update its journal still holds open.
		ops.Carryover.Unresolved = ops.Unresolved
	}
	updater.Restore = ops.RestoreForUpdate
	updater.RestoreBegun = ops.UpdateRestoreStatus
	return ops, live, nil
}

func schedule(ctx context.Context, cfg supervisor.Config, ops *supervisor.Operations, live *supervisor.LiveSettings) {
	// Scheduled work yields the operation gate to admin requests.
	ctx = supervisor.Scheduled(ctx)
	runner := &supervisor.Scheduler{Ops: ops, Settings: live.Current, Log: slog.Default()}
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			if err := runner.Tick(ctx, now); err != nil {
				slog.Error("scheduled tasks were not run because the ledger could not be read", "err", err)
				continue
			}
			cur := runner.Current()
			_, _ = supervisor.PruneLogFiles(cfg.LogDir, now, cur.LogRetention)
			_ = ops.Prune(ctx, cur.LocalRetention)
			if err := ops.Carryover.RetryRestarts(ctx); err != nil {
				slog.Warn("carry-over: a core that stopped for a bring-back is still not healthy", "error", supervisor.Scrub(err.Error()))
			}
		}
	}
}
