package core

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/harness"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

// aiDecision is the firm's own decision model: a small model inside this install that picks
// a document's folder before any language model is asked.
type aiDecision struct {
	// Address is its service; empty means it is off and the language model decides alone.
	Address string `json:"address"`
	// Own is the address of the one that comes with Togavsu.
	Own string `json:"own"`
	// Answers reports whether it answered just now, and Model is the name it gave.
	Answers bool   `json:"answers"`
	Model   string `json:"model"`
	// Confidence is how sure it must be, from 0 to 1; below that the language model decides.
	Confidence string `json:"confidence"`
}

const ownDecisionModel = "http://laya:8000"

func (a *App) aiDecisionModel(ctx context.Context) (aiDecision, error) {
	v := aiDecision{Own: ownDecisionModel}
	var err error
	if v.Address, err = a.Settings.Get(ctx, "doctender.laya_url"); err != nil {
		return v, err
	}
	if v.Confidence, err = a.Settings.Get(ctx, "doctender.review_confidence"); err != nil {
		return v, err
	}
	if v.Address = strings.TrimSpace(v.Address); v.Address != "" {
		v.Model, v.Answers = (&doctender.Router{Settings: a.Settings}).DecisionModel(ctx)
	}
	return v, nil
}

func (a *App) putAIDecision(w http.ResponseWriter, r *http.Request) {
	actor, err := a.aiAdmin(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Address    *string `json:"address"`
		Confidence *string `json:"confidence"`
	}
	raw, err := strictPasuJSON(r, &in)
	if err != nil {
		writeErr(w, err)
		return
	}
	a.onceAI(w, r, actor, "chooseDecisionModel", raw, func(ctx context.Context) (any, error) {
		for key, value := range map[string]*string{"doctender.laya_url": in.Address, "doctender.review_confidence": in.Confidence} {
			if value == nil {
				continue
			}
			if _, err := a.Settings.Set(ctx, key, strings.TrimSpace(*value), actor); err != nil {
				return nil, err
			}
		}
		return aiSaved(""), nil
	})
}

// tryAIDecision puts one made-up letter to the chosen decision model, so an administrator
// sees whether the account behind it covers the model before a real document needs it.
func (a *App) tryAIDecision(w http.ResponseWriter, r *http.Request) {
	if _, err := a.aiAdmin(r); err != nil {
		writeErr(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), domain.PasuInferenceTryLimit)
	defer cancel()
	resp, err := a.aiRouter().Decide(ctx, doctender.Request{Task: doctender.TaskCategorizing, System: "Which category does this law firm document belong in?",
		Parts:   []doctender.Part{{Text: "Dear Ms. Sample, this made-up letter confirms our meeting on Tuesday at ten. Sincerely, Alex Example"}},
		Choices: []harness.Choice{{Key: "correspondence", About: "Letters and email"}, {Key: "financial_record", About: "Bank statements, bills and pay stubs"}}})
	var pick doctender.CategoryAnswer
	switch {
	case errors.Is(err, doctender.ErrNoAI):
		writeErr(w, domain.Conflict("Choose a decision model first."))
		return
	case err == nil:
		if pick, err = doctender.ReadPick(resp.Text); err != nil {
			writeErr(w, domain.Conflict("It answered, but didn't pick one and say how sure it is. Pick another model."))
			return
		}
	}
	if err != nil {
		log.Printf("core: the decision model did not answer a test: %v", err)
		var why doctender.Refusal
		if errors.As(err, &why) {
			writeErr(w, domain.Conflict("It didn't answer. "+why.Error()))
			return
		}
		writeErr(w, domain.Conflict("It didn't answer. The account behind this connection may not cover it. Pick another model or connection."))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"category": pick.Category, "confidence": pick.Confidence})
}

// aiNoSpeech says why a connection has no model for recordings, and what would help.
func aiNoSpeech(c inference.Connection, name string) string {
	own, _ := harness.ForEndpoint(c.EndpointID)
	switch {
	case c.Provider == inference.Harness && own.Service == harness.Grok:
		return name + ": xAI doesn't let this sign-in transcribe. An xAI key does."
	case c.Provider == inference.Harness:
		return name + ": a sign-in here can't take recordings."
	case c.BaseURL == "https://integrate.api.nvidia.com/v1":
		return name + ": NVIDIA doesn't transcribe with this key."
	}
	return name + ": lists no model that transcribes with times."
}
