package core

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/trust"
)

// denied reports a refusal that means the viewer may not read that area for this
// matter, so the matter page leaves its panel out instead of failing.
func denied(err error) bool {
	var api *domain.APIError
	return errors.As(err, &api) && (api.Code == domain.CodeForbidden || api.Code == domain.CodeNotFound)
}

// matterExtras is practice.Handler.Extras: the matter's time, invoices, trust activity
// and calendar events for the matter page, each read as the viewer through its own
// area's service, so walls and permissions apply exactly as on that area's pages.
func (app *App) matterExtras(r *http.Request, p domain.Principal, m domain.Matter) (practice.MatterExtras, error) {
	ctx := r.Context()
	var out practice.MatterExtras
	if app.Billing != nil {
		entries, err := app.Billing.TimeEntries(ctx, p, billing.TimeFilter{MatterID: m.ID, Newest: true, Max: domain.MatterPanelRows})
		switch {
		case err == nil:
			out.HasTime = true
			for _, e := range entries {
				// Billing's own amount and hours, so the matter page shows what the time
				// pages and invoices show.
				amount, err := e.Amount()
				if err != nil {
					return out, err
				}
				out.Time = append(out.Time, practice.TimeLine{
					WorkedOn: e.WorkedOn, UserID: e.UserID, Description: e.Description,
					Hours: e.Hours(), Billable: e.Billable, Amount: amount,
				})
			}
		case !denied(err):
			return out, err
		}
		invoices, err := app.Billing.Invoices(ctx, p, billing.InvoiceFilter{MatterID: m.ID, Heads: true, Newest: true, Max: domain.MatterPanelRows})
		switch {
		case err == nil:
			out.HasInvoices = true
			for _, inv := range invoices {
				out.Invoices = append(out.Invoices, practice.InvoiceLine{
					ID: inv.ID, Number: inv.Number, IssuedOn: inv.IssuedOn, Status: inv.Status,
					Total: inv.TotalCents, Balance: inv.BalanceDueCents,
				})
			}
		case !denied(err):
			return out, err
		}
		if out.HasInvoices {
			if err := app.matterPlans(ctx, p, m.ID, &out); err != nil {
				return out, err
			}
		}
	}
	if app.Trust != nil {
		// The newest rows only, newest first, like the time and invoice reads.
		rows, err := app.Trust.NewestEntries(ctx, p, trust.EntryFilter{MatterID: m.ID}, domain.MatterPanelRows)
		switch {
		case err == nil:
			out.HasTrust = true
			for _, e := range rows {
				out.Trust = append(out.Trust, practice.TrustLine{
					At: e.CreatedAt, Type: e.EntryType, Method: e.Method, Description: e.Description, Amount: e.Signed,
				})
			}
		case !denied(err):
			return out, err
		}
	}
	if app.Calendar != nil {
		now, zone := time.Now(), app.Calendar.Zone(ctx)
		lines := func(events []calendar.Event) []practice.EventLine {
			var out []practice.EventLine
			for _, e := range events {
				out = append(out, practice.EventLine{
					ID: e.ID, Title: e.Title, Kind: e.Kind, Starts: e.Start().In(zone), AllDay: e.AllDay, Location: e.Location,
				})
			}
			return out
		}
		events, err := app.Calendar.ListEvents(ctx, p, calendar.EventFilter{
			MatterID: m.ID, From: now.AddDate(none, -domain.MatterEventsMonthsBack, none), To: now.AddDate(domain.MatterEventsYearsAhead, none, none), Max: domain.MatterPanelRows,
		})
		switch {
		case err == nil:
			out.HasEvents = true
			out.Events = lines(events)
			// Upcoming dates are read on their own, from the start of today forward, so a
			// matter with many past events still shows what is coming.
			soon, err := app.Calendar.ListEvents(ctx, p, calendar.EventFilter{
				MatterID: m.ID, From: app.Calendar.TodayStart(ctx), To: now.AddDate(domain.MatterEventsYearsAhead, none, none), Max: domain.MatterUpcomingRows,
			})
			if err != nil {
				return out, err
			}
			out.Upcoming = lines(soon)
		case !denied(err):
			return out, err
		}
	}
	if app.Files != nil {
		// The count the Documents panel and At a glance show: the matter's live files the
		// viewer may read, through the files service's own wall and role checks.
		list, next, err := app.Files.List(ctx, p, files.ListQuery{MatterID: m.ID, Limit: domain.MatterFilesCountMax})
		switch {
		case err == nil:
			out.HasFiles, out.Files, out.FilesMore = true, len(list), next != ""
		case !denied(err):
			return out, err
		}
	}
	return out, nil
}

// matterStaff is practice.Handler.Staff: the active firm users a matter can name as
// lead attorney or paralegal, by name.
func (app *App) matterStaff(ctx context.Context) ([]practice.StaffChoice, error) {
	users, err := ListUsers(ctx, app)
	if err != nil {
		return nil, err
	}
	var out []practice.StaffChoice
	for _, u := range users {
		if u.ID == domain.SystemUserID || !u.Active {
			continue
		}
		roles, err := domain.ParseRoles(u.Roles)
		if err != nil {
			continue
		}
		p := domain.Principal{Roles: roles}
		if !p.HasRole(domain.RoleAttorney) && !p.HasRole(domain.RoleStaff) && !p.HasRole(domain.RoleAdmin) {
			continue
		}
		out = append(out, practice.StaffChoice{ID: u.ID, Name: u.Name, Attorney: p.HasRole(domain.RoleAttorney)})
	}
	return out, nil
}

// matterPlans fills the Billing tab's payment plans (batch 3 PRD 5.4, 5.8): the plans the
// viewer may read and New payment plan, or the line saying the processor can't run plans.
func (app *App) matterPlans(ctx context.Context, p domain.Principal, matter domain.ID, out *practice.MatterExtras) error {
	plans, err := app.Billing.MatterPlans(ctx, p, matter)
	if err != nil {
		if denied(err) {
			return nil
		}
		return err
	}
	out.HasPlans = true
	if ok, why := app.Billing.PlansAvailable(ctx); !ok {
		out.PlansOff = why
	}
	for _, plan := range plans {
		line := practice.PlanLine{ID: plan.ID, Payer: plan.PayerName, Total: plan.TotalCents, Paid: plan.PaidCents, Status: billing.PlanStatusLabel(plan.Status), Attention: plan.Attention}
		for _, inst := range plan.Installments {
			if inst.Status == billing.InstallmentUpcoming || inst.Status == billing.InstallmentPending {
				line.Next = inst.DueOn
				break
			}
		}
		out.Plans = append(out.Plans, line)
	}
	return nil
}
