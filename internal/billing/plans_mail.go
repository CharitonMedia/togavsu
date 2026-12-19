package billing

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// Plan mail goes out once through system mail after the write commits. A failed send is
// logged; nothing retries it, as with the missed-charge email.

// planLink is the plan's (or its payment method page's) portal address. It is "" without
// a host, and "" when the payer couldn't open the plan because the matter is walled and
// no portal user of theirs is on the wall.
func (s *Service) planLink(ctx context.Context, plan PaymentPlan, method bool) string {
	if s.plans.PortalLink == nil || !s.payerSees(ctx, plan) {
		return ""
	}
	return s.plans.PortalLink(ctx, plan.ID, method)
}

// walled reports whether matter has a wall. An error counts as walled, so a failed read
// never sends matter details out.
func (s *Service) walled(ctx context.Context, matter domain.ID) bool {
	v, err := s.d.Walls.View(ctx, domain.Principal{}, matter)
	return err != nil || v.Walled
}

// payerSees reports whether the plan's payer may see the plan and its matter. On a matter
// with no wall that's always so, as before. On a walled matter it needs an active portal
// user of the payer's contact who is on the wall and may read the plan.
func (s *Service) payerSees(ctx context.Context, plan PaymentPlan) bool {
	if !s.walled(ctx, plan.MatterID) {
		return true
	}
	if s.lawpay.Users == nil || plan.PayerContactID.IsZero() {
		return false
	}
	users, err := s.lawpay.Users(ctx)
	if err != nil {
		logPlan("users: %v", err)
		return false
	}
	for _, u := range users {
		if !u.Active || u.ContactID != plan.PayerContactID {
			continue
		}
		roles, err := domain.ParseRoles(u.Roles)
		if err != nil {
			continue
		}
		p := domain.Principal{UserID: u.ID, Roles: roles}
		if ClientOnly(p) && s.readPlan(ctx, p, plan) == nil {
			return true
		}
	}
	return false
}

// errPayerOutsideWall refuses a plan the payer couldn't open: no link or email may name a
// walled matter to someone outside its wall.
var errPayerOutsideWall = domain.Conflict("This matter is walled and the payer isn't on the wall, so they couldn't open the plan. Add the payer's portal user to the matter's wall first.")

func (s *Service) firmName(ctx context.Context) string {
	if v := s.setting(ctx, "firm.name"); v != "" {
		return v
	}
	return "Your law firm"
}

func (s *Service) mailPlan(ctx context.Context, to []string, subject, text string) {
	if s.d.Mail == nil || len(to) == 0 {
		logPlan("no mail route or recipient for %q", subject)
		return
	}
	if err := s.d.Mail.Send(ctx, Message{To: to, Subject: subject, Text: text}); err != nil {
		logPlan("mail %q failed: %v", subject, err)
	}
}

// planSchedule lists the down payment and each installment date for an email.
func (s *Service) planScheduleText(plan PaymentPlan) string {
	var b strings.Builder
	if positive(int64(plan.DownPaymentCents)) {
		fmt.Fprintf(&b, "Down payment when you authorize: %s\n", planMoney(plan.DownPaymentCents))
	}
	for i, d := range planDates(plan.FirstOn, plan.Interval, plan.InstallmentCount) {
		fmt.Fprintf(&b, "Installment %d on %s: %s\n", i+1, d, planMoney(plan.InstallmentCents))
	}
	return b.String()
}

// sendPlanOffer emails the payer the plan and the portal link to review and authorize it.
func (s *Service) sendPlanOffer(ctx context.Context, plan PaymentPlan) {
	ctx = context.WithoutCancel(ctx)
	to := s.contactEmail(ctx, plan.PayerContactID)
	if to == "" {
		return
	}
	if !s.payerSees(ctx, plan) {
		logPlan("plan %s: the payer isn't on the matter's wall, so no offer email was sent", plan.ID)
		return
	}
	plan = s.viewPlan(ctx, plan, nil)
	link := s.planLink(ctx, plan, false)
	text := fmt.Sprintf("%s has set up a payment plan for matter %s, %s.\n\nTotal: %s\n%s\nWhere the money goes: %s\n",
		s.firmName(ctx), plan.MatterNumber, plan.MatterName, planMoney(plan.TotalCents), s.planScheduleText(plan), PlanDestinationWords(plan))
	if plan.Note != "" {
		text += "\nNote from the firm: " + plan.Note + "\n"
	}
	if link != "" {
		text += "\nTo review and authorize the plan, sign in to your client portal here:\n" + link + "\n"
	} else {
		text += "\nTo review and authorize the plan, sign in to your client portal and open Payment plans.\n"
	}
	text += "\nNothing is charged until you authorize the plan.\n"
	s.mailPlan(ctx, []string{to}, "Payment plan from "+s.firmName(ctx), text)
}

// planStaff lists the email addresses and user ids of the plan's responsible attorney and
// admins, as who says, leaving out anyone a walled matter's wall keeps out (admins pass).
func (s *Service) planStaff(ctx context.Context, matter domain.ID, who string) ([]string, []domain.ID) {
	if s.lawpay.Users == nil {
		return nil, nil
	}
	m, _ := s.d.Practice.Matter(ctx, matter)
	users, err := s.lawpay.Users(ctx)
	if err != nil {
		logPlan("users: %v", err)
		return nil, nil
	}
	var to []string
	var ids []domain.ID
	seen := map[string]bool{}
	for _, u := range users {
		if !u.Active && u.ID != m.ResponsibleAttorneyID {
			continue
		}
		roles, _ := domain.ParseRoles(u.Roles)
		admin := (domain.Principal{Roles: roles}).HasRole(domain.RoleAdmin)
		// The matter's people: its lead attorney and the staff member assigned to it.
		attorney := u.ID == m.ResponsibleAttorneyID || s.assignedStaffGets(ctx, m, u.ID, roles, u.Active)
		pick := attorney && who != settings.PlanNotifyAdmins || admin && who != settings.PlanNotifyAttorney
		if !pick {
			continue
		}
		// A walled matter's mail and notices go only to people on its wall and to admins.
		who := domain.Principal{UserID: u.ID, Roles: roles}
		if v, err := s.d.Walls.View(ctx, who, matter); err != nil || v.Blocks(who) {
			continue
		}
		ids = append(ids, u.ID)
		key := strings.ToLower(strings.TrimSpace(u.Email))
		if key != "" && !seen[key] {
			seen[key] = true
			to = append(to, strings.TrimSpace(u.Email))
		}
	}
	return to, ids
}

// sendPlanSetupEmail tells the responsible attorney and admins that LawPay charged the down
// payment but set up no installments (PLN-04), or that Togavsu couldn't record a set up plan.
// It carries both outcomes, and nothing is charged again.
func (s *Service) sendPlanSetupEmail(ctx context.Context, plan PaymentPlan, transaction, recurring string, unrecorded bool) {
	plan = s.viewPlan(ctx, plan, nil)
	subject := "Payment plan set up failed in LawPay"
	text := "LawPay charged the down payment but didn't set up the installments, so the plan is marked setup failed. Togavsu recorded the down payment and won't charge again. Contact the client to agree what happens next."
	if unrecorded {
		subject = "LawPay payment plan could not be recorded"
		text = "LawPay set up this payment plan, but Togavsu couldn't record it, and nothing retries it. Before you record anything by hand, compare the transaction and the recurring charge in the LawPay console with this client's payments in Togavsu."
	}
	if transaction == "" {
		transaction = "none (no down payment)"
	}
	if recurring == "" {
		recurring = "none"
	}
	who := fmt.Sprintf("Client: %s\nMatter: %s, %s\n", plan.PayerName, plan.MatterNumber, plan.MatterName)
	rest := fmt.Sprintf("Plan total: %s\nDown payment: %s, LawPay transaction id %s\nInstallments: %s, LawPay recurring charge id %s\nTime: %s\n",
		planMoney(plan.TotalCents), planMoney(plan.DownPaymentCents), transaction,
		planMoney(plan.InstallmentCents)+" x "+fmt.Sprint(plan.InstallmentCount), recurring, s.now().UTC().Format(time.RFC3339))
	s.mailPlanStaff(ctx, plan, settings.PlanNotifyAttorneyAndAdmins, subject, text+"\n\n"+who+rest, text+"\n\n"+rest)
}

// sendPlanMissedCharge is the missed-charge email for a plan payment LawPay took that
// Togavsu couldn't record. It goes where the missed-charge email goes, inside the wall.
func (s *Service) sendPlanMissedCharge(ctx context.Context, plan PaymentPlan, amount domain.Cents, transaction string) {
	plan = s.viewPlan(ctx, plan, nil)
	text := "LawPay approved this payment plan charge, but Togavsu couldn't record it, and nothing retries it. Before you record anything by hand, compare the transaction in the LawPay console with this client's payments in Togavsu, so the money isn't entered twice."
	who := fmt.Sprintf("Client: %s\nMatter: %s, %s\n", plan.PayerName, plan.MatterNumber, plan.MatterName)
	rest := fmt.Sprintf("Amount: %s\nGoes to: %s\nLawPay transaction id: %s\nTime: %s\n", planMoney(amount), plan.Destination, transaction, s.now().UTC().Format(time.RFC3339))
	s.mailPlanStaff(ctx, plan, settings.PlanNotifyAttorneyAndAdmins, "LawPay charge could not be recorded", text+"\n\n"+who+rest, text+"\n\n"+rest)
}

// mailPlanStaff sends full to the plan's staff (as who says, inside the wall) and to the
// extra missed-charge addresses. Those addresses are on no wall, so for a walled matter
// they get short instead, which names no client or matter.
func (s *Service) mailPlanStaff(ctx context.Context, plan PaymentPlan, who, subject, full, short string) {
	to, _ := s.planStaff(ctx, plan.MatterID, who)
	var extra []string
	for _, addr := range strings.FieldsFunc(s.setting(ctx, "lawpay.missed_charge_email_extra"), func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\n' || r == '\t' }) {
		extra = append(extra, addr)
	}
	if s.walled(ctx, plan.MatterID) {
		s.mailPlan(ctx, to, subject, full)
		if len(extra) > 0 {
			s.mailPlan(ctx, extra, subject, short+"\nThe matter is walled. Someone on its wall can open the plan in Togavsu.\n")
		}
		return
	}
	s.mailPlan(ctx, append(to, extra...), subject, full)
}

// sendPlanFailure emails the client the link to update the card or bank account, and
// tells the firm by notice and email, as payments.plan_failure_notify says (PLN-06).
func (s *Service) sendPlanFailure(ctx context.Context, plan PaymentPlan, occ PlanOccurrence) {
	ctx = context.WithoutCancel(ctx)
	plan = s.viewPlan(ctx, plan, nil)
	if to := s.contactEmail(ctx, plan.PayerContactID); to != "" {
		text := fmt.Sprintf("The installment of %s due %s on your payment plan with %s didn't go through.\n\n", planMoney(occ.AmountCents), occ.DueOn, s.firmName(ctx))
		if link := s.planLink(ctx, plan, true); link != "" {
			text += "To use a different card or bank account for the rest of the plan, sign in to your client portal here:\n" + link + "\n"
		} else {
			text += "To use a different card or bank account for the rest of the plan, sign in to your client portal and open Payment plans.\n"
		}
		text += "\nThe missed installment isn't charged again on its own. Contact the firm to pay it.\n"
		s.mailPlan(ctx, []string{to}, "A payment plan installment didn't go through", text)
	}
	to, ids := s.planStaff(ctx, plan.MatterID, s.setting(ctx, "payments.plan_failure_notify"))
	title := fmt.Sprintf("Plan installment of %s failed on %s", planMoney(occ.AmountCents), plan.MatterNumber)
	take := "Staff can take the installment as a one-time payment from the plan page."
	if onModule(plan) {
		take = "The plan's payment module charges it on its own dates; Togavsu never asks it to try again."
	}
	s.mailPlan(ctx, to, title, fmt.Sprintf("%s.\n\nClient: %s\nMatter: %s, %s\nDue: %s\nThe plan is past due. The client was emailed a link to change the card or bank account. %s\n",
		title, plan.PayerName, plan.MatterNumber, plan.MatterName, occ.DueOn, take))
	if s.plans.Notify != nil && len(ids) > 0 {
		if err := s.plans.Notify(ctx, ids, "payment_plan_failed", title, "/billing/plans/"+string(plan.ID), plan.MatterID); err != nil {
			logPlan("notice: %v", err)
		}
	}
}

// sendMethodUnknown tells the firm, by notice and email as payments.plan_failure_notify
// says, that a client's card or bank account change may or may not have gone through.
func (s *Service) sendMethodUnknown(ctx context.Context, plan PaymentPlan) {
	plan = s.viewPlan(ctx, plan, nil)
	to, ids := s.planStaff(ctx, plan.MatterID, s.setting(ctx, "payments.plan_failure_notify"))
	title := "Check a plan's card change in LawPay on " + plan.MatterNumber
	s.mailPlan(ctx, to, title, fmt.Sprintf("%s's change to the card or bank account on their payment plan may or may not have gone through. LawPay's answer was unclear.\n\nClient: %s\nMatter: %s, %s\nLawPay recurring charge id: %s\n\nCheck the recurring charge in LawPay. The plan stays as it was in Togavsu, and Togavsu won't try the change again. The client was asked to contact the firm before trying again.\n",
		plan.PayerName, plan.PayerName, plan.MatterNumber, plan.MatterName, plan.RecurringID))
	if s.plans.Notify != nil && len(ids) > 0 {
		if err := s.plans.Notify(ctx, ids, "payment_plan_method_unknown", title, "/billing/plans/"+string(plan.ID), plan.MatterID); err != nil {
			logPlan("notice: %v", err)
		}
	}
}

// assignedStaffGets reports whether user is the matter's assigned staff member and
// should get its payment notices with the lead attorney: an active person at the firm
// whom the matter's wall doesn't keep out.
func (s *Service) assignedStaffGets(ctx context.Context, m domain.Matter, user domain.ID, roles []domain.Role, active bool) bool {
	if !active || m.AssignedStaffID.IsZero() || user != m.AssignedStaffID {
		return false
	}
	who := domain.Principal{UserID: user, Roles: roles}
	if !domain.FirmPerson(who) || s.d.Walls == nil {
		return false
	}
	v, err := s.d.Walls.View(ctx, who, m.ID)
	return err == nil && !v.Blocks(who)
}
