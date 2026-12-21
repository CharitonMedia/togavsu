package modules

import (
	"encoding/json"

	"github.com/CharitonMedia/togavsu/internal/doctender"
)

func reported(v *bool) bool { return v == nil || *v }

// KnownUsage stays true for the existing legacy response shape. Named calls
// can explicitly mark unavailable counters, not convert them into JSON zeros.
func (c AICall) KnownUsage() bool { return reported(c.UsageReported) }

func usageValue[T int | int64](value T, known bool) *T {
	if known {
		return &value
	}
	return nil
}

func (c AICall) MarshalJSON() ([]byte, error) {
	type alias AICall
	if c.KnownUsage() && reported(c.costEstimated) {
		return json.Marshal(alias(c))
	}
	return json.Marshal(struct {
		alias
		TokensIn     *int   `json:"tokens_in"`
		TokensOut    *int   `json:"tokens_out"`
		CostMicroUSD *int64 `json:"cost_micro_usd"`
	}{alias(c), usageValue(c.TokensIn, c.KnownUsage()), usageValue(c.TokensOut, c.KnownUsage()), usageValue(c.CostMicroUSD, reported(c.costEstimated))})
}

func (c AIAttempt) MarshalJSON() ([]byte, error) {
	type alias AIAttempt
	known := reported(c.UsageReported)
	estimated := reported(c.costEstimated)
	if known && estimated {
		return json.Marshal(alias(c))
	}
	return json.Marshal(struct {
		alias
		TokensIn     *int   `json:"tokens_in"`
		TokensOut    *int   `json:"tokens_out"`
		CostMicroUSD *int64 `json:"cost_micro_usd"`
	}{alias(c), usageValue(c.TokensIn, known), usageValue(c.TokensOut, known), usageValue(c.CostMicroUSD, estimated)})
}

func (c *AICall) applyPasuUsage(raw, firstProvider, firstModel string) {
	var known doctender.PasuUsageLog
	if json.Unmarshal([]byte(raw), &known) != nil {
		known = doctender.PasuUsageLog{}
	}
	usable, priced := known.Reported, known.CostCents != nil
	selected := AIAttempt{Provider: c.Provider, Model: c.Model, Status: "succeeded", TokensIn: c.TokensIn, TokensOut: c.TokensOut, UsageReported: &usable, costEstimated: &priced}
	if priced {
		selected.CostMicroUSD = *known.CostCents * microUSDPerCent
	}
	totalUsage, totalCost := usable, priced
	if c.FellBack {
		var firstUsable, firstPriced bool
		first := AIAttempt{Provider: firstProvider, Model: firstModel, Status: "failed", UsageReported: &firstUsable, costEstimated: &firstPriced}
		if p := known.Prior; p != nil {
			firstUsable, firstPriced = p.PromptTokens != nil && p.CompletionTokens != nil, p.CostCents != nil
			if firstUsable {
				first.TokensIn, first.TokensOut = *p.PromptTokens, *p.CompletionTokens
			}
			if firstPriced {
				first.CostMicroUSD = *p.CostCents * microUSDPerCent
			}
		}
		totalUsage, totalCost = usable && firstUsable, priced && firstPriced
		c.TokensIn += first.TokensIn
		c.TokensOut += first.TokensOut
		c.Attempts = append(c.Attempts, first)
	}
	c.UsageReported, c.costEstimated = &totalUsage, &totalCost
	c.Attempts = append(c.Attempts, selected)
}
