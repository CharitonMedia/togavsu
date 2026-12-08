// Package demo holds the compile-time public-demo policy.
package demo

import (
	"context"
	"strings"
)

const Unavailable = "Not available in the public demo"
const Locked = "Locked in the public demo"
const MaxUploadBytes int64 = 10 << 20

type setupKey struct{}

// WithSetup is for the host-only first-run/sample commands. HTTP handlers must
// never attach this capability to a visitor's context.
func WithSetup(ctx context.Context) context.Context { return context.WithValue(ctx, setupKey{}, true) }
func IsSetup(ctx context.Context) bool              { ok, _ := ctx.Value(setupKey{}).(bool); return ok }

// ClientPortal is the one module a demo build runs.
const ClientPortal = "client-portal"

// PreloadedModule reports a module the demo build runs. The host's hourly reset
// installs it from a signed package file with the load-demo-module command; visitors
// can't install, enable, disable, update or remove it or any other module. A release
// build runs no preloaded module.
func PreloadedModule(id string) bool { return Enabled && id == ClientPortal }

func LockedSetting(key string) bool {
	if !Enabled {
		return false
	}
	switch key {
	case "lawpay.consult_fee_cents", "lawpay.emergency_fee_cents", "lawpay.min_deposit_cents", "lawpay.max_deposit_cents", "files.default_folders", "files.max_upload_bytes", "files.upload_chunk_bytes", "files.drop_steady_seconds":
		return false
	}
	switch key {
	case "editor.max_runs", "editor.run_timeout", "editor.run_memory_bytes":
		return true
	}
	for _, prefix := range []string{"mail.", "lawpay.", "payments.processor", "ai.", "marketplace.", "modules.", "updates.", "security.", "install.", "backups.", "api.webhook", "files."} {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}
