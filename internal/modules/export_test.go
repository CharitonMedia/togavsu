package modules

import "context"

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
