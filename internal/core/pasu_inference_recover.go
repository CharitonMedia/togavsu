package core

import (
	"context"
	"log"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

const pasuInterruptedBotError = "this assistant run was interrupted before it finished"

// recoverPasuInterruptedInference settles turns that a previous process left
// in a live state. Chat pending replies and bot runs marked running have no
// in-memory worker after Open, so they become failed terminal results.
// Queued bot runs stay queued for the next kick. D06 may later resume from
// checkpoints; D05 only clears the stale running banner.
func (a *App) recoverPasuInterruptedInference(ctx context.Context) {
	if err := a.recoverPasuStaleBotRuns(ctx); err != nil {
		log.Printf("core: could not settle interrupted assistant runs: %v", err)
	}
	if err := a.recoverPasuPendingChat(ctx); err != nil {
		log.Printf("core: could not settle interrupted chat replies: %v", err)
	}
	if a.PasuAssistant != nil {
		if err := a.PasuAssistant.RecoverInterrupted(ctx); err != nil {
			log.Printf("core: could not settle interrupted assistant stages: %v", err)
		}
	}
}

func (a *App) recoverPasuStaleBotRuns(ctx context.Context) error {
	rows, err := a.pasuBotRows()
	if err != nil {
		return err
	}
	entries, err := rows.getRunIndex(ctx)
	if err != nil {
		return err
	}
	at := domain.UnixMicroUTC(a.now())
	for _, entry := range entries {
		if entry.State != "running" {
			continue
		}
		rec, found, getErr := rows.getRun(ctx, entry.ID)
		if getErr != nil {
			return getErr
		}
		if !found || rec.State != "running" {
			continue
		}
		_, mutErr := rows.mutateRun(ctx, rec.ActorID, rec.ID, func(cur *pasuBotRunRecord) error {
			if cur.State != "running" {
				return errPasuBotSkip
			}
			cur.State = "failed"
			cur.Error = pasuInterruptedBotError
			cur.CompletedAt = at
			cur.UpdatedAt = at
			for i := range cur.Stages {
				if cur.Stages[i].Status == "running" {
					cur.Stages[i].Status = "failed"
					cur.Stages[i].CompletedAt = at
				}
			}
			return nil
		})
		if mutErr != nil {
			return mutErr
		}
	}
	return nil
}

func (a *App) recoverPasuPendingChat(ctx context.Context) error {
	rows, err := a.pasuChatRows()
	if err != nil {
		return err
	}
	entries, err := rows.getIndex(ctx)
	if err != nil {
		return err
	}
	at := domain.UnixMicroUTC(a.now())
	for _, entry := range entries {
		rec, found, getErr := rows.getConv(ctx, entry.ID)
		if getErr != nil {
			return getErr
		}
		if !found {
			continue
		}
		pending := false
		for _, msg := range rec.Messages {
			if msg.Role == "assistant" && msg.State == "pending" {
				pending = true
				break
			}
		}
		if !pending {
			continue
		}
		_, mutErr := rows.mutate(ctx, rec.OwnerID, rec.ID, func(c *pasuChatRecord) ([]domain.ID, error) {
			changed := false
			for i := range c.Messages {
				if c.Messages[i].Role == "assistant" && c.Messages[i].State == "pending" {
					c.Messages[i].State = "failed"
					c.Messages[i].Body = ""
					c.Messages[i].UpdatedAt = at
					changed = true
				}
			}
			if !changed {
				return nil, errPasuChatSkip
			}
			c.UpdatedAt = at
			return nil, nil
		})
		if mutErr != nil {
			return mutErr
		}
	}
	return nil
}

// pasuInferencePublicError keeps persisted bot errors free of prompt text.
// Known route and provider failures already use stable messages; any error
// that echoes the submitted prompt is replaced with the provider failure.
func pasuInferencePublicError(err error, prompt string) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if prompt != "" && strings.Contains(msg, prompt) {
		return inference.ErrProvider.Error()
	}
	return msg
}
