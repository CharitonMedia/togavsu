package core

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/access"
	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
	"github.com/CharitonMedia/togavsu/internal/pasuassist"
	"github.com/CharitonMedia/togavsu/internal/pasutasks"
)

// pasu_assistant.go wires the PASU-08 assistant: one bounded office objective
// becomes a reviewable scoped plan, and its specialist stages run through the
// already approved bot-stage inference routes. Core supplies the two hooks the
// leaf service needs — the approved-route projection and the single model
// dispatch — and links the assistant's stage verifier into Pasu tasks.

func (a *App) requirePasuBots(ctx context.Context) error {
	if tx := audit.Tx(ctx, a.Pool); tx != nil {
		if err := db.LockSettingRead(ctx, tx, string(pasu.Bots)); err != nil {
			return err
		}
		return pasu.Require(db.SettingsReadInTx(ctx, a.Pool, tx), a.Settings, pasu.Bots)
	}
	return pasu.Require(ctx, a.Settings, pasu.Bots)
}

func (a *App) openPasuAssistant() {
	a.PasuAssistant = &pasuassist.Service{
		Pool: a.Pool, Audit: a.Audit, Access: access.Gate{Policy: a.Practice.Policy}, Now: a.now,
		RequireNewMatter: a.requireNewPasuMatter,
		RequireBots:      a.requirePasuBots,
		RevalidateCommit: func(ctx context.Context, p domain.Principal, matterID *domain.ID, hasTask bool) (domain.Principal, error) {
			needed := []string{"pasu_assistant:write", "files:write"}
			if hasTask {
				needed = append(needed, "pasu_assistant:read")
			}
			current, err := a.revalidatePasuAssistantActor(ctx, p, needed)
			if err != nil {
				return domain.Principal{}, domain.Forbidden("caller write authorization was revoked before commit")
			}
			if err := a.PasuAssistant.RevalidateDispatch(ctx, current, matterID, nil, nil); err != nil {
				return domain.Principal{}, err
			}
			return current, nil
		},
		Files: a.Files,
		Tasks: a.PasuTasks,
		// The projection rechecks the registry, the bot switch and the exact
		// route's data-class approval on every read; the assistant service
		// has already authorized the caller for this plan.
		ApprovedModels: func(ctx context.Context, p domain.Principal, class inference.DataClass) ([]pasuassist.ModelOption, error) {
			approved, err := a.pasuApprovedModels(ctx, p, inference.BotStage, class,
				func(context.Context, inference.Key, inference.DataClass) error { return nil })
			if err != nil {
				return nil, err
			}
			out := make([]pasuassist.ModelOption, 0, len(approved))
			for _, m := range approved {
				out = append(out, pasuassist.ModelOption{
					ConnectionID:       m.ConnectionID,
					ConnectionRevision: m.ConnectionRevision,
					Model:              m.Model,
					Availability:       string(m.Availability),
				})
			}
			return out, nil
		},
		// Dispatch performs exactly one approved bot-stage call for one fenced
		// stage attempt. The authorize callback rebinds the exact selected key
		// to this attempt; a drifted key is refused, never re-routed.
		Dispatch: func(ctx context.Context, p domain.Principal, in pasuassist.DispatchInput) (string, error) {
			readCtx, botRows, err := a.pasuBotReadRows(ctx)
			if err != nil {
				return "", err
			}
			pol, err := botRows.getPolicy(readCtx)
			if err != nil {
				return "", err
			}
			runCtx, release, err := a.acquirePasuBotSlot(ctx, pol, in.ConnectionID, pol.MaxRunSeconds)
			if err != nil {
				return "", err
			}
			defer release()
			key := inference.Key{
				ConnectionID:       in.ConnectionID,
				ConnectionRevision: in.ConnectionRevision,
				Model:              in.Model,
				Operation:          inference.BotStage,
			}
			prompt := doctender.Request{
				Task:      "pasu_assistant",
				System:    assistantWorkerSystem,
				Parts:     []doctender.Part{{Text: assistantStagePrompt(in)}},
				MaxTokens: pol.MaxTokensPerRun,
			}
			if in.MatterID != nil {
				prompt.MatterID = *in.MatterID
			}
			res, _, err := a.callPasuInference(runCtx, p, inference.Request{Primary: key, Class: in.Class}, prompt,
				func(authCtx context.Context, k inference.Key, c inference.DataClass) error {
					if k != key || c != in.Class {
						return inference.ErrDenied
					}
					needed := []string{"pasu_assistant:write", "files:write"}
					if in.InputFileID != nil {
						needed = append(needed, "files:read")
					}
					current, err := a.revalidatePasuAssistantActor(authCtx, p, needed)
					if err != nil {
						return inference.ErrDenied
					}
					if err := a.PasuAssistant.RevalidateDispatch(authCtx, current, in.MatterID, in.InputFileID, in.InputVersionID); err != nil {
						return inference.ErrDenied
					}
					return nil
				})
			if err != nil {
				return "", err
			}
			return res.Text, nil
		},
	}
	// A stage reference on a Kanban task is only real while either a PASU-08
	// assistant plan checkpoint or a PASU-07 bot run checkpoint binds it inside
	// the task's own matter.
	a.PasuTasks.VerifyStage = func(ctx context.Context, p domain.Principal, matter *domain.ID, ref pasutasks.Stage) error {
		if err := a.PasuAssistant.VerifyStage(ctx, p, matter, ref); err == nil {
			return nil
		}
		return a.verifyPasuBotStage(ctx, p, matter, ref)
	}
}

// revalidatePasuAssistantActor reloads live user status, active roles, and
// bearer token scopes before provider dispatch and before final stage commits.
func (a *App) revalidatePasuAssistantActor(ctx context.Context, p domain.Principal, neededScopes []string) (domain.Principal, error) {
	user, err := a.Users.Get(ctx, p.UserID)
	if err != nil || !user.Active || user.MustChangePassword {
		return domain.Principal{}, inference.ErrDenied
	}
	liveRoles, err := domain.ParseRoles(user.Roles)
	if err != nil {
		return domain.Principal{}, inference.ErrDenied
	}
	roles := make([]domain.Role, none, len(p.Roles))
	for _, role := range p.Roles {
		if slices.Contains(liveRoles, role) {
			roles = append(roles, role)
		}
	}
	current := domain.Principal{
		UserID:  p.UserID,
		Roles:   roles,
		Source:  p.Source,
		TokenID: p.TokenID,
		Scopes:  slices.Clone(p.Scopes),
	}
	if pasutasks.RequireStaff(current) != nil {
		return domain.Principal{}, inference.ErrDenied
	}
	if current.Source == domain.SourceAPIToken {
		for _, scope := range neededScopes {
			held := false
			for _, role := range []domain.Role{domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff} {
				if current.HasRole(role) && a.Identity.StillHolds(ctx, current, role, scope) == nil {
					held = true
					break
				}
			}
			if !held {
				return domain.Principal{}, inference.ErrDenied
			}
		}
	}
	return current, nil
}

// assistantWorkerSystem bounds one specialist worker: exactly one stage of
// one plan, from the given material only, with no outside effect.
const assistantWorkerSystem = "You are a Pasu assistant specialist worker. Complete exactly one bounded " +
	"stage of the approved plan described in the user message. Stay inside the stage's scope: work only " +
	"from the objective, the stage instructions and the pinned input. Never file documents, send " +
	"messages, move money or take any external action. Answer with the stage's output text only."

func assistantStagePrompt(in pasuassist.DispatchInput) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Office objective: %s\n", in.Objective)
	fmt.Fprintf(&b, "Stage kind: %s\n", in.StageKind)
	fmt.Fprintf(&b, "Stage title: %s\n", in.Title)
	if in.Instructions != "" {
		fmt.Fprintf(&b, "Stage instructions: %s\n", in.Instructions)
	}
	fmt.Fprintf(&b, "Attempt: %d\n", in.Attempt)
	if in.Input != nil {
		fmt.Fprintf(&b, "Pinned input %q (%s):\n%s\n", in.Input.Name, in.Input.MediaType, in.Input.Text)
	}
	b.WriteString("Produce the stage's output as plain text.")
	return b.String()
}

func (a *App) pasuAssistantRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/pasu/assistant/plans", a.pasuAssistantPlanList)
	m.HandleFunc("POST /api/v1/pasu/assistant/plans", a.pasuAssistantPropose)
	m.HandleFunc("GET /api/v1/pasu/assistant/plans/{plan_id}", a.pasuAssistantPlanGet)
	m.HandleFunc("PATCH /api/v1/pasu/assistant/plans/{plan_id}", a.pasuAssistantPlanEdit)
	m.HandleFunc("POST /api/v1/pasu/assistant/plans/{plan_id}/decision", a.pasuAssistantDecide)
	m.HandleFunc("POST /api/v1/pasu/assistant/plans/{plan_id}/runs", a.pasuAssistantStartRun)
	m.HandleFunc("GET /api/v1/pasu/assistant/runs/{run_id}", a.pasuAssistantRunGet)
	m.HandleFunc("GET /api/v1/pasu/assistant/runs/{run_id}/stages/{stage_id}/orientation", a.pasuAssistantOrientation)
	m.HandleFunc("POST /api/v1/pasu/assistant/stages/{stage_id}/execute", a.pasuAssistantStageExecute)
	m.HandleFunc("POST /api/v1/pasu/assistant/stages/{stage_id}/resume", a.pasuAssistantStageResume)
	m.HandleFunc("POST /api/v1/pasu/assistant/stages/{stage_id}/review", a.pasuAssistantStageReview)
}

func (a *App) pasuAssistantPlanList(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	size, err := a.pasuLimit(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	v, err := a.PasuAssistant.List(r.Context(), p, domain.ID(r.URL.Query().Get("cursor")), size)
	pasuResult(w, v, err)
}

func (a *App) pasuAssistantPropose(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in pasuassist.ProposeInput
	if _, err := decodePasu(r, &in, "matter_id", "input_file_id", "input_version_id"); err != nil {
		writeErr(w, err)
		return
	}
	pasuWrite(a, w, r, p, "proposePasuAssistantPlan", in, func(ctx context.Context) (int, pasuassist.Plan, error) {
		value, err := a.PasuAssistant.Propose(ctx, p, in)
		return http.StatusCreated, value, err
	})
}

func (a *App) pasuAssistantPlanGet(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	v, err := a.PasuAssistant.Get(r.Context(), p, pasuID(r, "plan_id"))
	pasuResult(w, v, err)
}

func (a *App) pasuAssistantPlanEdit(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in pasuassist.EditInput
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	pasuWrite(a, w, r, p, "editPasuAssistantPlan", in, func(ctx context.Context) (int, pasuassist.Plan, error) {
		value, err := a.PasuAssistant.Edit(ctx, p, pasuID(r, "plan_id"), in)
		return http.StatusOK, value, err
	})
}

func (a *App) pasuAssistantDecide(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in pasuassist.DecisionInput
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	pasuWrite(a, w, r, p, "decidePasuAssistantPlan", in, func(ctx context.Context) (int, pasuassist.Plan, error) {
		value, err := a.PasuAssistant.Decide(ctx, p, pasuID(r, "plan_id"), in)
		return http.StatusOK, value, err
	})
}

func (a *App) pasuAssistantStartRun(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	// The run takes no input: one run per accepted plan, opened empty.
	var in struct{}
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	pasuWrite(a, w, r, p, "startPasuAssistantRun", in, func(ctx context.Context) (int, pasuassist.RunView, error) {
		value, err := a.PasuAssistant.StartRun(ctx, p, pasuID(r, "plan_id"))
		return http.StatusCreated, value, err
	})
}

func (a *App) pasuAssistantRunGet(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	v, err := a.PasuAssistant.GetRun(r.Context(), p, pasuID(r, "run_id"))
	pasuResult(w, v, err)
}

// pasuAssistantOrientation reads what a fresh worker needs before its first
// attempt. The run id in the path must actually own the stage; the service
// then re-derives everything from the stage itself.
func (a *App) pasuAssistantOrientation(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	run, err := a.PasuAssistant.GetRun(r.Context(), p, pasuID(r, "run_id"))
	if err != nil {
		pasuResult(w, nil, err)
		return
	}
	stageID := pasuID(r, "stage_id")
	owned := false
	for _, sr := range run.Stages {
		if sr.StageID == stageID {
			owned = true
			break
		}
	}
	if !owned {
		writeErr(w, domain.NotFound("stage"))
		return
	}
	v, err := a.PasuAssistant.Orientation(r.Context(), p, stageID)
	pasuResult(w, v, err)
}

// pasuAssistantStageExecute and pasuAssistantStageReview are fenced by the
// stage's own state machine, not by an idempotency receipt: a duplicate call
// conflicts on the stage state, and execute's provider call may never run
// inside the idempotency transaction. Both therefore refuse a key outright.
func pasuAssistantFenced(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Idempotency-Key") == "" {
		return false
	}
	writeErr(w, domain.Invalid("idempotency_key", "this operation is fenced by the stage state; do not send an idempotency key"))
	return true
}

func (a *App) pasuAssistantStageExecute(w http.ResponseWriter, r *http.Request) {
	if pasuAssistantFenced(w, r) {
		return
	}
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in pasuassist.ExecuteInput
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	v, err := a.PasuAssistant.ExecuteStage(r.Context(), p, pasuID(r, "stage_id"), in)
	pasuResult(w, v, err)
}

func (a *App) pasuAssistantStageResume(w http.ResponseWriter, r *http.Request) {
	if pasuAssistantFenced(w, r) {
		return
	}
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in pasuassist.ExecuteInput
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	v, err := a.PasuAssistant.ResumeStage(r.Context(), p, pasuID(r, "stage_id"), in)
	pasuResult(w, v, err)
}

func (a *App) pasuAssistantStageReview(w http.ResponseWriter, r *http.Request) {
	if pasuAssistantFenced(w, r) {
		return
	}
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in pasuassist.ReviewInput
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	v, err := a.PasuAssistant.ReviewStage(r.Context(), p, pasuID(r, "stage_id"), in)
	pasuResult(w, v, err)
}
