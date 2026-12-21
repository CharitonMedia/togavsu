// Package pasu defines the firm switches shared by Pasu's native services.
package pasu

import (
	"context"
	"errors"
	"fmt"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Surface identifies a Pasu switch in the settings registry.
type Surface string

const (
	KanbanInbox Surface = "pasu.kanban_inbox_enabled"
	Bots        Surface = "pasu.bots_enabled"
	Chat        Surface = "pasu.chat_enabled"
)

// Reader reads the current value or the registered default.
type Reader interface {
	Get(context.Context, string) (string, error)
}

// Enabled reads one current switch, without granting any actor permission.
func Enabled(ctx context.Context, reader Reader, surface Surface) (bool, error) {
	switch surface {
	case KanbanInbox, Bots, Chat:
	default:
		return false, errors.New("unknown Pasu surface")
	}
	if reader == nil {
		return false, errors.New("Pasu settings are unavailable")
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	raw, err := reader.Get(ctx, string(surface))
	if err != nil {
		return false, fmt.Errorf("read Pasu setting: %w", err)
	}
	switch raw {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, errors.New("invalid Pasu switch value")
	}
}

// Require stops a disabled or unavailable surface before admission or effects.
// Callers still enforce current actor, record and operation authorization.
func Require(ctx context.Context, reader Reader, surface Surface) error {
	on, err := Enabled(ctx, reader, surface)
	if err != nil {
		return err
	}
	if !on {
		return domain.Forbidden("This Pasu surface is turned off.")
	}
	return nil
}
