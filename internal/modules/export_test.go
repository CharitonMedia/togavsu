package modules

import (
	"context"
	"net/http"
	"time"
)

// SetAfterNoLogin runs f in Schemas.Lock between turning a module's login off and
// ending its sessions, until the returned func puts the hook back.
func SetAfterNoLogin(f func(module string)) func() {
	old := afterNoLogin
	afterNoLogin = f
	return func() { afterNoLogin = old }
}

// QuiesceTarget is one module for SendQuiesce: where to call it and the secret to
// sign with, or Skip, or Err for a module whose record couldn't be read.
type QuiesceTarget struct {
	Module, URL, Secret string
	Skip                bool
	Err                 error
}

// SendQuiesce runs Quiesce's calls on targets without the module records.
func SendQuiesce(ctx context.Context, c *http.Client, now func() time.Time, action, backup string, targets []QuiesceTarget) []QuiesceResult {
	ts := make([]quiesceTarget, len(targets))
	for i, t := range targets {
		ts[i] = quiesceTarget{module: t.Module, url: t.URL, secret: t.Secret, skip: t.Skip, err: t.Err}
	}
	return sendQuiesce(ctx, c, now, action, backup, ts)
}
