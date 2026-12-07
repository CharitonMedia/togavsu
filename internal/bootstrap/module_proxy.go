package bootstrap

import "os"

// ModuleHTTPSProxy reads the supervisor-provided proxy address for module clients.
// It is read at dial time so callers do not inherit a cached process environment.
func ModuleHTTPSProxy() string { return os.Getenv("HTTPS_PROXY") }
