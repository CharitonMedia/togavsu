//go:build !demo

package core

import "net/http"

// localTestInstall: the host-only demo setup routes exist only in demo builds.
func (a *App) localTestInstall(http.ResponseWriter, *http.Request) bool { return false }
