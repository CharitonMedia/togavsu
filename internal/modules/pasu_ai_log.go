package modules

import (
	"encoding/json"

	"github.com/CharitonMedia/togavsu/internal/doctender"
)

func reported(v *bool) bool { return v == nil || *v }

// Legacy rows have no presence flags and keep their existing numeric shape.
func (c AICall) KnownInputCount() bool  { return reported(c.inputReported) }
func (c AICall) KnownOutputCount() bool { return reported(c.outputReported) }

func usageValue[T int | int64](value T, known bool) *T {
	if known {
		return &value
	}
	return nil
}

func (c AICall) MarshalJSON() ([]byte, error) {
	type alias AICall
	in, out, priced := c.KnownInputCount(), c.KnownOutputCount(), reported(c.costEstimated)
	if in && out && priced {
		return json.Marshal(alias(c))
	}
	return json.Marshal(struct {
		alias
		TokensIn     *int   `json:"tokens_in"`
		TokensOut    *int   `json:"tokens_out"`
		CostMicroUSD *int64 `json:"cost_micro_usd"`
	}{alias(c), usageValue(c.TokensIn, in), usageValue(c.TokensOut, out), usageValue(c.CostMicroUSD, priced)})
}

func (c AIAttempt) MarshalJSON() ([]byte, error) {
	type alias AIAttempt
	in, out, priced := reported(c.inputReported), reported(c.outputReported), reported(c.costEstimated)
	if in && out && priced {
		return json.Marshal(alias(c))
	}
	return json.Marshal(struct {
		alias
		TokensIn     *int   `json:"tokens_in"`
		TokensOut    *int   `json:"tokens_out"`
		CostMicroUSD *int64 `json:"cost_micro_usd"`
	}{alias(c), usageValue(c.TokensIn, in), usageValue(c.TokensOut, out), usageValue(c.CostMicroUSD, priced)})
}

func pasuAttempt(provider, model string, state doctender.PasuUsageAttempt) AIAttempt {
	in, out, priced := state.PromptTokens != nil, state.CompletionTokens != nil, state.CostCents != nil
	full := in && out
	a := AIAttempt{Provider: provider, Model: model, Status: "failed",
		UsageReported: &full, inputReported: &in, outputReported: &out, costEstimated: &priced}
	if state.Succeeded {
		a.Status = "succeeded"
	}
	if in {
		a.TokensIn = *state.PromptTokens
	}
	if out {
		a.TokensOut = *state.CompletionTokens
	}
	if priced {
		a.CostMicroUSD = *state.CostCents * microUSDPerCent
	}
	return a
}

func (c *AICall) applyPasuUsage(raw, firstProvider, firstModel string) {
	var metered doctender.PasuUsageLog
	if json.Unmarshal([]byte(raw), &metered) != nil {
		metered = doctender.PasuUsageLog{}
	}
	last := pasuAttempt(c.Provider, c.Model, metered.Last)
	in, out, priced := reported(last.inputReported), reported(last.outputReported), reported(last.costEstimated)
	c.TokensIn, c.TokensOut, c.CostMicroUSD = last.TokensIn, last.TokensOut, last.CostMicroUSD
	if c.FellBack {
		var p doctender.PasuUsageAttempt
		if metered.Prior != nil {
			p = *metered.Prior
		}
		first := pasuAttempt(firstProvider, firstModel, p)
		in, out, priced = in && reported(first.inputReported), out && reported(first.outputReported), priced && reported(first.costEstimated)
		c.TokensIn += first.TokensIn
		c.TokensOut += first.TokensOut
		c.CostMicroUSD += first.CostMicroUSD
		c.Attempts = append(c.Attempts, first)
	}
	full := in && out
	c.inputReported, c.outputReported, c.costEstimated, c.UsageReported = &in, &out, &priced, &full
	c.Attempts = append(c.Attempts, last)
}
