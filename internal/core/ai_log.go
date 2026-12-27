package core

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// aiCallRow is one call-log line with the pricing kind distinguished from a zero cost.
type aiCallRow struct {
	modules.AICall
	Pricing   string
	CostLabel string
}

// aiCallLogPanel is the AI call log section of the AI and inference admin tab (PRD 8.7,
// AC-052): one page of the log, newest first, filtered by task and provider.
type aiCallLogPanel struct {
	Calls     []aiCallRow
	Task      string
	Provider  string
	Tasks     []string
	Providers []string
	// Older links to the next page; empty on the last page.
	Older string
}

// aiCallPanel reads the panel through the module runtime's AICalls, the same service
// call GET /api/v1/ai/calls makes, so the admin role is checked there.
// The page size is api.page_size.
func aiCallPanel(r *http.Request, p domain.Principal, svc *modules.Service, reg *settings.Registry) (any, error) {
	q := r.URL.Query()
	raw, err := reg.Get(r.Context(), "api.page_size")
	if err != nil {
		return nil, err
	}
	limit, err := strconv.Atoi(raw)
	if err != nil {
		return nil, err
	}
	v := aiCallLogPanel{Task: q.Get("task"), Provider: q.Get("provider"),
		Tasks: []string{doctender.TaskOCR, doctender.TaskPhoto, doctender.TaskGrouping, doctender.TaskTranscription,
			doctender.TaskLabeling, doctender.TaskCategorizing, "summaries"},
		Providers: []string{doctender.ProviderOpenAI, doctender.ProviderAnthropic, doctender.ProviderCompatible, doctender.ProviderLocal}}
	calls, next, err := svc.AICalls(r.Context(), p, modules.AICallQuery{Task: v.Task, Provider: v.Provider, Cursor: q.Get("cursor"), Limit: limit})
	if err != nil {
		return nil, err
	}
	prices, err := reg.Get(r.Context(), "ai.model_prices")
	if err != nil {
		return nil, err
	}
	v.Calls = make([]aiCallRow, 0, len(calls))
	for _, c := range calls {
		kind := c.Pricing
		if kind != doctender.PricingPriced && kind != doctender.PricingFree && kind != doctender.PricingUnpriced {
			_, kind, kerr := doctender.PriceCall(prices, c.Model, c.TokensIn, c.TokensOut)
			if kerr != nil {
				kind = doctender.PricingUnpriced
			}
			if c.CostMicroUSD > int64(0) {
				kind = doctender.PricingPriced
			} else if kind != doctender.PricingFree {
				kind = doctender.PricingUnpriced
			}
		}
		label := kind
		if kind == doctender.PricingPriced {
			label = fmt.Sprint(c.CostMicroUSD)
		} else if kind == doctender.PricingFree {
			label = "free"
		} else {
			label = "unpriced"
		}
		v.Calls = append(v.Calls, aiCallRow{AICall: c, Pricing: kind, CostLabel: label})
	}
	if next != "" {
		older := url.Values{"tab": {settings.TabAI}, "cursor": {next}}
		if v.Task != "" {
			older.Set("task", v.Task)
		}
		if v.Provider != "" {
			older.Set("provider", v.Provider)
		}
		v.Older = "/admin?" + older.Encode()
	}
	return v, nil
}

// effectiveStagePanel lists the Doc Tender routes processing will use.
func effectiveStagePanel(r *http.Request, _ domain.Principal, reg *settings.Registry) (any, error) {
	return (&doctender.Router{Settings: reg}).EffectiveStages(r.Context())
}
