package modules

import "encoding/json"

// KnownUsage stays true for the existing legacy response shape. Named calls
// can explicitly mark unavailable counters, not convert them into JSON zeros.
func (c AICall) KnownUsage() bool { return c.UsageReported == nil || *c.UsageReported }

func (c AICall) MarshalJSON() ([]byte, error) {
	type alias AICall
	if c.KnownUsage() {
		return json.Marshal(alias(c))
	}
	return json.Marshal(struct {
		alias
		TokensIn     *int   `json:"tokens_in"`
		TokensOut    *int   `json:"tokens_out"`
		CostMicroUSD *int64 `json:"cost_micro_usd"`
	}{alias: alias(c)})
}

func (c AIAttempt) MarshalJSON() ([]byte, error) {
	type alias AIAttempt
	if c.UsageReported == nil || *c.UsageReported {
		return json.Marshal(alias(c))
	}
	return json.Marshal(struct {
		alias
		TokensIn     *int   `json:"tokens_in"`
		TokensOut    *int   `json:"tokens_out"`
		CostMicroUSD *int64 `json:"cost_micro_usd"`
	}{alias: alias(c)})
}
