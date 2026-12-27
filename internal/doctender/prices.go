package doctender

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// modelPricesKey is the AI tab's price table, read on every call so a price change
// applies to the next call.
const modelPricesKey = domain.ModelPricesKey

// modelPrices is the price table keyed by the model name the provider is called with.
type modelPrices map[string]domain.ModelPrice

// parseModelPrices reads the price table (domain.ParseModelPrices, the setting's check).
func parseModelPrices(raw string) (modelPrices, error) {
	return domain.ParseModelPrices(raw)
}

// Pricing kinds for a logged call. Unpriced is a model missing from the price table.
// Free is a listed price of zero. Priced is a listed price above zero.
const (
	PricingPriced   = "priced"
	PricingFree     = "free"
	PricingUnpriced = "unpriced"
)

// costCents is the cost of one call at model's price, rounded to the nearest cent. A
// model with no price costs 0.
func (p modelPrices) costCents(model string, promptTokens, completionTokens int) int64 {
	mp := p[model] // the zero price when the model has none
	return int64(math.Round((float64(promptTokens)*mp.Input + float64(completionTokens)*mp.Output) / 1e6))
}

// kind reports whether model is priced, free or unpriced in this table.
func (p modelPrices) kind(model string) string {
	mp, ok := p[model]
	if !ok {
		return PricingUnpriced
	}
	if mp.Input == float64(zero) && mp.Output == float64(zero) {
		return PricingFree
	}
	return PricingPriced
}

// PriceCall reads the AI tab price table and returns the logged cost and pricing kind.
func PriceCall(raw, model string, promptTokens, completionTokens int) (int64, string, error) {
	if raw == "" {
		raw = "{}"
	}
	p, err := parseModelPrices(raw)
	if err != nil {
		return int64(zero), PricingUnpriced, err
	}
	return p.costCents(model, promptTokens, completionTokens), p.kind(model), nil
}

// LegacyCallPricing is the rate-independent kind for a log row recorded before
// call-time pricing was stored. A positive persisted cost is priced; a zero cost
// is unpriced, even if a later price table lists a zero rate.
func LegacyCallPricing(costCents int64) string {
	if costCents > int64(zero) {
		return PricingPriced
	}
	return PricingUnpriced
}

// ResolveCallPricing returns the stored call-time kind when present. Legacy rows
// with an empty kind use LegacyCallPricing so Spend and the AI call log agree.
func ResolveCallPricing(storedPricing string, costCents int64) string {
	switch storedPricing {
	case PricingPriced, PricingFree, PricingUnpriced:
		return storedPricing
	}
	return LegacyCallPricing(costCents)
}

// microUSDPerCent converts the API's cost_micro_usd to cents: a dollar is a million
// micro-dollars and a hundred cents. Not a setting.
const microUSDPerCent = drawingSizeUnit * drawingSizeUnit

// CallCostLabel is the HTML call-log cost cell. Priced amounts are labeled in cents
// so they reconcile with the Doc Tender spend page's Cost (cents) column.
func CallCostLabel(kind string, costMicroUSD int64) string {
	switch kind {
	case PricingPriced:
		cents := costMicroUSD / int64(microUSDPerCent)
		if cents == int64(one) {
			return "1 cent"
		}
		return fmt.Sprintf("%d cents", cents)
	case PricingFree:
		return PricingFree
	default:
		return PricingUnpriced
	}
}

// prices reads the price table. A registry without the setting (a test's) reads empty.
func (s *Service) prices(ctx context.Context) (modelPrices, error) {
	raw, err := s.setting(ctx, modelPricesKey)
	if errors.Is(err, settings.ErrUnknown) {
		return modelPrices{}, nil
	}
	if err != nil {
		return nil, err
	}
	return parseModelPrices(raw)
}

// costTarget is the job and unit a model call's cost is added to (PRD 8.21: each
// step is recorded with its cost).
type costTarget struct{ job, unit domain.ID }

type costKey struct{}

// withCost returns ctx whose model calls add their cost to job and, when unit is set,
// to that unit.
func withCost(ctx context.Context, job, unit domain.ID) context.Context {
	return context.WithValue(ctx, costKey{}, costTarget{job: job, unit: unit})
}

// addCost adds cost to the job and unit ctx names, if any.
func (s *Service) addCost(ctx context.Context, cost int64) error {
	t, ok := ctx.Value(costKey{}).(costTarget)
	if !ok || cost == int64(zero) {
		return nil
	}
	if t.unit != "" {
		if _, err := s.exec(ctx, `UPDATE doc_tender_units SET cost_cents = cost_cents + ? WHERE id = ?`, cost, t.unit); err != nil {
			return err
		}
	}
	if t.job == "" {
		return nil
	}
	_, err := s.exec(ctx, `UPDATE doc_tender_jobs SET cost_cents = cost_cents + ? WHERE id = ?`, cost, t.job)
	return err
}
