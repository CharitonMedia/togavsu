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

// SetPreparedSetting makes s read max_prepared_transactions as value, or from Postgres
// again when value is "", for tests of a database that still needs its restart.
func SetPreparedSetting(s *Schemas, value string) {
	if value == "" {
		s.setting = nil
		return
	}
	s.setting = func(context.Context) (string, error) { return value, nil }
}

// SetRelinkFinish makes a merge finish its module parts with finish instead of
// committing or rolling them back itself, or as usual again when finish is nil.
func SetRelinkFinish(s *Schemas, finish func(ctx context.Context, gid, owner string, commit bool) error) {
	s.relinkFinish = finish
}

// TwoPhaseKey is the advisory lock a relink's core transaction holds shared for module.
func TwoPhaseKey(module string) int64 { return twoPhaseKey(module) }

// GID is the name of a prepared transaction that is one part of a two-phase change.
func GID(kind, nonce, side, tag, module string) string {
	return gidParts{Kind: kind, Nonce: nonce, Side: side, Tag: tag, Module: module}.String()
}
