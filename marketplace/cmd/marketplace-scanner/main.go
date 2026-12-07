package main

import (
	"context"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/CharitonMedia/togavsu/marketplace/scanner"
)

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
func main() {
	settings := scanner.DefaultSettings()
	listen := flag.String("listen", env("LISTEN", ":8091"), "HTTP listen address")
	flag.StringVar(&settings.TokenFile, "token-file", env("TOKEN_FILE", settings.TokenFile), "bearer token file (at least 32 bytes)")
	flag.StringVar(&settings.WorkDir, "work-dir", env("WORK_DIR", settings.WorkDir), "per-scan temporary directory parent")
	flag.StringVar(&settings.ClamDBDir, "clamav-db", env("CLAMAV_DB_DIR", settings.ClamDBDir), "ClamAV database directory")
	flag.StringVar(&settings.TrivyCacheDir, "trivy-cache", env("TRIVY_CACHE_DIR", settings.TrivyCacheDir), "Trivy cache directory")
	interval, err := time.ParseDuration(env("DB_REFRESH_INTERVAL", settings.RefreshInterval.String()))
	if err != nil {
		log.Fatal(err)
	}
	flag.DurationVar(&settings.RefreshInterval, "db-refresh-interval", interval, "database refresh interval")
	flag.StringVar(&settings.Clamscan, "clamscan", env("CLAMSCAN", settings.Clamscan), "clamscan executable")
	flag.StringVar(&settings.Freshclam, "freshclam", env("FRESHCLAM", settings.Freshclam), "freshclam executable")
	flag.StringVar(&settings.Trivy, "trivy", env("TRIVY", settings.Trivy), "trivy executable")
	flag.StringVar(&settings.Crane, "crane", env("CRANE", settings.Crane), "crane executable")
	flag.StringVar(&settings.MaxFileSize, "max-filesize", env("CLAMAV_MAX_FILESIZE", settings.MaxFileSize), "ClamAV maximum file size")
	flag.StringVar(&settings.MaxScanSize, "max-scansize", env("CLAMAV_MAX_SCANSIZE", settings.MaxScanSize), "ClamAV maximum expanded archive scan size")
	flag.StringVar(&settings.MaxExportSize, "max-export-size", env("MAX_EXPORT_SIZE", ""), "maximum image export bytes (defaults to ClamAV max scan size)")
	maxFiles, err := strconv.Atoi(env("CLAMAV_MAX_FILES", strconv.Itoa(settings.MaxFiles)))
	if err != nil {
		log.Fatal(err)
	}
	recursion, err := strconv.Atoi(env("CLAMAV_MAX_RECURSION", strconv.Itoa(settings.MaxRecursion)))
	if err != nil {
		log.Fatal(err)
	}
	flag.IntVar(&settings.MaxFiles, "max-files", maxFiles, "ClamAV maximum archive members")
	flag.IntVar(&settings.MaxRecursion, "max-recursion", recursion, "ClamAV maximum archive depth")
	allowed := flag.String("allowed-insecure-registries", env("ALLOWED_INSECURE_REGISTRIES", ""), "allowed_insecure_registries: comma-separated exact registry hosts for tests/dev only")
	flag.Parse()
	if *allowed != "" {
		settings.AllowedInsecureRegistries = strings.Split(*allowed, ",")
		log.Print("WARNING: allowed_insecure_registries is for tests/dev only")
	}
	service, err := scanner.New(settings, nil)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go service.RunRefresh(ctx, func(err error) { log.Printf("database refresh: %v", err) })
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	defer listener.Close()
	server := &http.Server{Handler: service}
	go func() { <-ctx.Done(); _ = server.Shutdown(context.Background()) }()
	log.Printf("marketplace scanner listening on %s", *listen)
	if err = server.Serve(scanner.APIListener(listener)); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
