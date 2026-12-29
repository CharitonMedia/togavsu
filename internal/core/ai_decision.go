package core

import (
	"context"
	"net/http"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/doctender"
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
