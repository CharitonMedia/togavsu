package core

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// plansContract is the module contract a processor module provides to run payment plans
// (batch 3 PRD 5.8).
const plansContract = modules.PaymentPlansContract

// plansProvider reports whether an installed module has payment.plans.v1's setup.
func plansProvider(in *modules.Installed) bool { return modules.PaymentPlansReady(in) }

// planOne is the smallest page size and installment count.
const (
	planNoCount = iota
	planOne
)

// planPoll remembers when the plan check last read LawPay, so the minute tick reads it
// every payments.plan_poll_minutes.
type planPoll struct {
	mu   sync.Mutex
	last time.Time
}

// openPlans wires payment plans into billing, the portal links and the close screen.
func (a *App) openPlans() {
	a.Billing.SetPlans(billing.PlanDeps{
		Module: func(ctx context.Context, module string) billing.PlanModule {
			if a.ext == nil || a.ext.Modules == nil {
				return billing.PlanModule{}
			}
			in, err := a.ext.Modules.Installed(ctx, module)
			if err != nil || in == nil {
				return billing.PlanModule{}
			}
			out := billing.PlanModule{Name: in.Manifest.Name, Ready: plansProvider(in), Checkout: modules.AutopayCheckoutReady(in)}
			if in.Manifest.PaymentProcessor != nil {
				out.Destinations = in.Manifest.PaymentProcessor.Destinations
			}
			return out
		},
		CallProvider: func(ctx context.Context, module, operation string, body []byte) (int, []byte, error) {
			if a.ext == nil || a.ext.Modules == nil {
				return 0, nil, billing.ErrModuleUnreachable
			}
			status, answer, err := a.ext.Modules.CallPlanProvider(ctx, module, operation, body)
			switch {
			case errors.Is(err, modules.ErrPlanModuleUnreachable):
				err = billing.ErrModuleUnreachable
			case errors.Is(err, modules.ErrPlanNoAnswer):
				err = billing.ErrModuleNoAnswer
			}
			return status, answer, err
		},
		ReturnURL: func(_ context.Context, plan domain.ID, staff bool) string {
			if staff {
				return domain.PortalURL(a.portalHost(), "/billing/plans/"+string(plan))
			}
			return domain.PortalURL(a.portalHost(), domain.PortalPlanPath(plan))
		},
		PayReturnURL: func(context.Context) string {
			return domain.PortalURL(a.portalHost(), "/portal")
		},
		PortalLink: func(_ context.Context, plan domain.ID, method bool) string {
			path := domain.PortalPlanPath(plan)
			if method {
				path = domain.PortalPlanMethodPath(plan)
			}
			return domain.PortalURL(a.portalHost(), path)
		},
		Notify: a.planNotify,
	})
	if a.ext != nil && a.ext.Modules != nil {
		a.ext.Modules.SetPlanEvents(func(ctx context.Context, ev modules.PlanEvent) error {
			return a.Billing.RecordModulePlanEvent(ctx, ev.Module, ev.Event, ev.EventID, ev.Data)
		})
	}
	a.SetPortalPlanCheck(a.Billing.CheckPlanLink)
	a.Practice.SetPlanWarnings(a.Billing.RunningPlanNames)
}

// planNotify raises one in-app notice for each user who may see the matter.
func (a *App) planNotify(ctx context.Context, users []domain.ID, kind, title, link string, matter domain.ID) error {
	at := domain.UnixMicroUTC(time.Now())
	for _, user := range users {
		who := domain.Principal{UserID: user}
		var raw string
		if err := a.Pool.QueryRowContext(ctx, `SELECT roles FROM users WHERE id = $1`, string(user)).Scan(&raw); err != nil {
			continue
		}
		who.Roles, _ = domain.ParseRoles(raw)
		v, err := a.Practice.Policy.Walls.View(ctx, who, matter)
		if err != nil || v.Blocks(who) {
			continue
		}
		id, err := domain.NewID()
		if err != nil {
			return err
		}
		if _, err := a.Pool.ExecContext(ctx, `INSERT INTO notifications (id, created_at, updated_at, created_by, user_id, kind, title, link, matter_id, read_at)
VALUES ($1,$2,$2,$3,$4,$5,$6,$7,$8,0)`, string(id), at, string(domain.SystemUserID), string(user), kind, title, link, string(matter)); err != nil {
			return err
		}
	}
	return nil
}

// runPlanPoll reads running plans from LawPay once every payments.plan_poll_minutes. It
// rides the minute tick, so a missed tick waits for the next one.
func (a *App) runPlanPoll(ctx context.Context) {
	if a.Billing == nil {
		return
	}
	minutes, err := a.intSetting(ctx, "payments.plan_poll_minutes")
	if err != nil {
		log.Printf("core: payment plan check: %v", err)
		return
	}
	a.planPoll.mu.Lock()
	defer a.planPoll.mu.Unlock()
	now := time.Now()
	every, err := time.ParseDuration(strconv.Itoa(minutes) + "m")
	if err != nil {
		log.Printf("core: payment plan check: %v", err)
		return
	}
	if !a.planPoll.last.IsZero() && now.Sub(a.planPoll.last) < every {
		return
	}
	a.planPoll.last = now
	if _, err := a.Billing.PollPlans(ctx); err != nil && ctx.Err() == nil {
		log.Printf("core: payment plan check: %v", err)
	}
}

func (a *App) planRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/payment-plans", a.listPlansJSON)
	m.HandleFunc("POST /api/v1/payment-plans", a.createPlanJSON)
	m.HandleFunc("POST /api/v1/payment-plans/preview", a.previewPlanJSON)
	m.HandleFunc("GET /api/v1/payment-plans/{plan_id}", a.getPlanJSON)
	m.HandleFunc("PATCH /api/v1/payment-plans/{plan_id}", a.updatePlanJSON)
	m.HandleFunc("POST /api/v1/payment-plans/{plan_id}/withdraw", a.withdrawPlanJSON)
	m.HandleFunc("POST /api/v1/payment-plans/{plan_id}/cancel", a.cancelPlanJSON)
	m.HandleFunc("GET /api/v1/payment-plans/{plan_id}/occurrences", a.planOccurrencesJSON)
	m.HandleFunc("POST /api/v1/payment-plans/{plan_id}/authorize", a.authorizePlanJSON)
	m.HandleFunc("POST /api/v1/payment-plans/{plan_id}/method", a.planMethodJSON)
	m.HandleFunc("POST /api/v1/payment-plans/{plan_id}/take-installment", a.takeInstallmentJSON)
	m.HandleFunc("POST /api/v1/payment-plans/{plan_id}/checked", a.markPlanCheckedJSON)
	a.planPageRoutes(m)
}

// requestIP is the client's address, as the plan's authorization records it (PLN-03).
// Behind the reverse proxy it is the right-most X-Forwarded-For hop, trusted only
// when the peer is loopback, private or link-local, the same rule the public pages use.
func requestIP(r *http.Request) string { return modules.ClientIP(r) }

func planID(r *http.Request) domain.ID { return domain.ID(r.PathValue("plan_id")) }

// planPageArgs is the list's limit and plan-id cursor.
func (a *App) planPageArgs(ctx context.Context, r *http.Request) (string, int, error) {
	most, err := a.intSetting(ctx, "api.max_page_size")
	if err != nil {
		return "", 0, err
	}
	limit, err := a.intSetting(ctx, "api.page_size")
	if err != nil {
		return "", 0, err
	}
	if limit > most {
		limit = most
	}
	q := r.URL.Query()
	if v := q.Get("limit"); v != "" {
		n, convErr := strconv.Atoi(v)
		if convErr != nil || n < planOne || n > most {
			return "", 0, domain.Invalid("limit", "limit is a positive integer up to api.max_page_size ("+strconv.Itoa(most)+")")
		}
		limit = n
	}
	cursor := q.Get("cursor")
	if cursor != "" {
		if _, err := domain.ParseID(cursor); err != nil {
			return "", 0, domain.Invalid("cursor", "cursor is not from this list")
		}
	}
	return cursor, limit, nil
}

func (a *App) listPlansJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentCaller(r, "payments:read")
	if err != nil {
		writeErr(w, err)
		return
	}
	cursor, limit, err := a.planPageArgs(r.Context(), r)
	if err != nil {
		writeErr(w, err)
		return
	}
	q := r.URL.Query()
	f := billing.PlanFilter{MatterID: domain.ID(q.Get("matter_id")), Cursor: cursor, Limit: limit}
	if s := q.Get("status"); s != "" {
		if billing.PlanStatusLabel(s) == s {
			writeErr(w, domain.Invalid("status", "status is offered, active, past_due, completed, cancelled, setup_failed or withdrawn"))
			return
		}
		f.Status = []string{s}
	}
	plans, next, err := a.Billing.ListPlans(r.Context(), p, f)
	if err != nil {
		writeErr(w, err)
		return
	}
	if plans == nil {
		plans = []billing.PaymentPlan{}
	}
	var nextCursor any
	if next != "" {
		nextCursor = next
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": plans, "page": map[string]any{"limit": limit, "next_cursor": nextCursor}})
}

// planWrite runs one plan write once per Idempotency-Key and answers with its result.
func (a *App) planWrite(w http.ResponseWriter, r *http.Request, op string, status int, body any, write func(ctx context.Context, p domain.Principal) (billing.PaymentPlan, error)) {
	p, err := a.paymentCaller(r, "payments:write")
	if err != nil {
		writeErr(w, err)
		return
	}
	var raw []byte
	if body != nil {
		if raw, err = readStrict(w, r, body); err != nil {
			writeErr(w, err)
			return
		}
	}
	res, _, err := a.idempotentTx(r.Context(), p, op, r.Header.Get("Idempotency-Key"), raw, func(ctx context.Context) (idemResult, error) {
		plan, err := write(ctx, p)
		if err != nil {
			return idemResult{}, err
		}
		return idemResult{Status: status, Body: plan}, nil
	})
	if err != nil {
		// A plan on a payment module answers a refused or unanswered call with its code.
		writePaymentError(w, err)
		return
	}
	writeJSON(w, res.Status, res.Body)
}

func (a *App) createPlanJSON(w http.ResponseWriter, r *http.Request) {
	var in billing.PlanInput
	a.planWrite(w, r, "createPaymentPlan", http.StatusCreated, &in, func(ctx context.Context, p domain.Principal) (billing.PaymentPlan, error) {
		return a.Billing.CreatePlan(ctx, p, in)
	})
}

func (a *App) previewPlanJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentCaller(r, "payments:write")
	if err != nil {
		writeErr(w, err)
		return
	}
	var in billing.PlanInput
	if _, err := readStrict(w, r, &in); err != nil {
		writeErr(w, err)
		return
	}
	plan, err := a.Billing.PreviewPlan(r.Context(), p, in)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (a *App) getPlanJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentCaller(r, "payments:read")
	if err != nil {
		writeErr(w, err)
		return
	}
	plan, err := a.Billing.GetPlan(r.Context(), p, planID(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, billing.PlanFor(p, plan))
}

func (a *App) updatePlanJSON(w http.ResponseWriter, r *http.Request) {
	var in billing.PlanInput
	id := planID(r)
	a.planWrite(w, r, "updatePaymentPlan/"+string(id), http.StatusOK, &in, func(ctx context.Context, p domain.Principal) (billing.PaymentPlan, error) {
		return a.Billing.UpdatePlan(ctx, p, id, in)
	})
}

func (a *App) withdrawPlanJSON(w http.ResponseWriter, r *http.Request) {
	id := planID(r)
	a.planWrite(w, r, "withdrawPaymentPlan/"+string(id), http.StatusOK, nil, func(ctx context.Context, p domain.Principal) (billing.PaymentPlan, error) {
		return a.Billing.WithdrawPlan(ctx, p, id)
	})
}

func (a *App) cancelPlanJSON(w http.ResponseWriter, r *http.Request) {
	id := planID(r)
	a.planWrite(w, r, "cancelPaymentPlan/"+string(id), http.StatusOK, nil, func(ctx context.Context, p domain.Principal) (billing.PaymentPlan, error) {
		return a.Billing.CancelPlan(ctx, p, id)
	})
}

func (a *App) planOccurrencesJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentCaller(r, "payments:read")
	if err != nil {
		writeErr(w, err)
		return
	}
	rows, err := a.Billing.PlanOccurrences(r.Context(), p, planID(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	from, limit, err := a.directoryPageArgs(r.Context(), r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if rows == nil {
		rows = []billing.PlanOccurrence{}
	}
	if from > len(rows) {
		from = len(rows)
	}
	to := from + limit
	if to > len(rows) {
		to = len(rows)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": rows[from:to], "page": directoryPageInfo(limit, to, to < len(rows))})
}

// planCharge runs one Hosted Fields plan call once per Idempotency-Key. A lost answer
// replays as payment_outcome_unknown, never as a second LawPay call.
func (a *App) planCharge(w http.ResponseWriter, r *http.Request, op string, body any, charge func(ctx context.Context, p domain.Principal) (billing.PaymentPlan, error)) {
	p, err := a.paymentCaller(r, "payments:write")
	if err != nil {
		writeErr(w, err)
		return
	}
	raw, err := readStrict(w, r, body)
	if err != nil {
		writeErr(w, err)
		return
	}
	run := func(w http.ResponseWriter) {
		plan, err := charge(r.Context(), p)
		if err != nil {
			writePaymentError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, plan)
	}
	// A plan on a payment module answers with the module's authorization_url, which
	// must never be stored, so its answer isn't kept for replay. The module call is
	// itself repeat-safe: an unanswered call is sent again with the same request_id.
	if a.Billing.PlanRunsOnModule(r.Context(), planID(r)) {
		run(w)
		return
	}
	a.idempotentCharge(w, r, p, op, raw, run)
}

// markPlanCheckedJSON clears a module plan's attention flag once staff have checked
// the plan with its payment module.
func (a *App) markPlanCheckedJSON(w http.ResponseWriter, r *http.Request) {
	id := planID(r)
	a.planWrite(w, r, "markPaymentPlanChecked/"+string(id), http.StatusOK, nil, func(ctx context.Context, p domain.Principal) (billing.PaymentPlan, error) {
		return a.Billing.MarkPlanChecked(ctx, p, id)
	})
}

func (a *App) authorizePlanJSON(w http.ResponseWriter, r *http.Request) {
	var in billing.AuthorizeInput
	id := planID(r)
	a.planCharge(w, r, "authorizePaymentPlan/"+string(id), &in, func(ctx context.Context, p domain.Principal) (billing.PaymentPlan, error) {
		return a.Billing.AuthorizePlan(ctx, p, id, in, requestIP(r))
	})
}

func (a *App) planMethodJSON(w http.ResponseWriter, r *http.Request) {
	var in billing.AuthorizeInput
	id := planID(r)
	a.planCharge(w, r, "updatePaymentPlanMethod/"+string(id), &in, func(ctx context.Context, p domain.Principal) (billing.PaymentPlan, error) {
		return a.Billing.UpdatePlanMethod(ctx, p, id, in)
	})
}

func (a *App) takeInstallmentJSON(w http.ResponseWriter, r *http.Request) {
	var in billing.TakeInstallmentInput
	id := planID(r)
	a.planCharge(w, r, "takePaymentPlanInstallment/"+string(id), &in, func(ctx context.Context, p domain.Principal) (billing.PaymentPlan, error) {
		return a.Billing.TakeInstallment(ctx, p, id, in)
	})
}
