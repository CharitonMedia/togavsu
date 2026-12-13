package modules

import (
	"context"
	"log"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

type relinkGateKey struct{ schemas *Schemas }

// EnterRelinkGate fences the serving core's reads and event pump against its
// merge writer. The decision table keeps the fence closed after a failed
// settlement, including after a process restart.
func (s *Schemas) EnterRelinkGate(ctx context.Context, write bool) (context.Context, func(), error) {
	pending := &domain.APIError{Code: domain.CodeMergePending, Message: "Togavsu is checking or finishing a merge. Try again shortly."}
	key := relinkGateKey{s}
	if held, ok := ctx.Value(key).(bool); ok {
		if write && !held {
			return ctx, nil, pending
		}
		return ctx, func() {}, nil
	}
	unlock := s.relinkGate.RUnlock
	if write {
		if !s.relinkGate.TryLock() {
			return ctx, nil, pending
		}
		unlock = s.relinkGate.Unlock
	} else if !s.relinkGate.TryRLock() {
		return ctx, nil, pending
	}
	var open bool
	err := audit.Conn(ctx, s.DB).QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM core.module_two_phase WHERE kind = 'relink')`).Scan(&open)
	if err != nil || open {
		unlock()
		if err != nil {
			log.Printf("modules: check relink settlement: %v", err)
		}
		return ctx, nil, pending
	}
	return context.WithValue(ctx, key, write), unlock, nil
}
