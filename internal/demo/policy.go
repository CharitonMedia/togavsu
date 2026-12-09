// Package demo holds the compile-time public-demo policy.
package demo

import (
	"context"
	"slices"
	"strings"
)

const Unavailable = "Not available in the public demo"
const Locked = "Locked in the public demo"

// ModulesBrowseOnly heads the Modules tab on the demo.
const ModulesBrowseOnly = "Public demo: the modules below are preinstalled and stay on. You can browse the marketplace; most listings need an outside account and can't be installed here."
const MaxUploadBytes int64 = 10 << 20

type setupKey struct{}

// WithSetup is for the host-only first-run/sample commands. HTTP handlers must
// never attach this capability to a visitor's context.
func WithSetup(ctx context.Context) context.Context { return context.WithValue(ctx, setupKey{}, true) }
func IsSetup(ctx context.Context) bool              { ok, _ := ctx.Value(setupKey{}).(bool); return ok }

// ClientPortal is one of the modules a demo build runs.
const ClientPortal = "client-portal"

// preloaded are the modules a demo build runs from the start. The host's hourly reset
// installs each from its signed package file with the load-demo-module command.
var preloaded = []string{ClientPortal, "documents", "intake", "discovery", "workflows", "matter-wiki"}

// visitorInstallable is the one marketplace listing a visitor may install, turn on, turn
// off and remove on the demo, so they can see how a marketplace install goes. Its signed
// package comes from the demo's own catalog folder; until the host puts it there, the
// listing doesn't show.
var visitorInstallable = []string{"quick-notes"}

// PreloadedModules lists the modules the host's reset preloads, in install order.
func PreloadedModules() []string {
	if !Enabled {
		return nil
	}
	return append([]string(nil), preloaded...)
}

// PreloadedModule reports a module the demo build runs from the start. Visitors can't
// install, enable, disable, update or remove it, or change its settings. A release build
// runs no preloaded module.
func PreloadedModule(id string) bool { return Enabled && slices.Contains(preloaded, id) }

// VisitorInstallable reports the module a visitor may install from the demo
// marketplace. Every other listing is browse only. A release build has none.
func VisitorInstallable(id string) bool { return Enabled && slices.Contains(visitorInstallable, id) }

// RunsModule reports a module the demo build may run: a preloaded one or the one a
// visitor may install.
func RunsModule(id string) bool { return PreloadedModule(id) || VisitorInstallable(id) }

func LockedSetting(key string) bool {
	if !Enabled {
		return false
	}
	switch key {
	case "lawpay.consult_fee_enabled", "lawpay.consult_fee_cents", "lawpay.emergency_fee_cents", "lawpay.min_deposit_cents", "lawpay.max_deposit_cents", "files.default_folders", "files.max_upload_bytes", "files.upload_chunk_bytes", "files.drop_steady_seconds":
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
