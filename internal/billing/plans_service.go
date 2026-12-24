package billing

import (
	"context"
	"slices"
	"sort"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// PlanDeps is what the core wires into payment plans.
type PlanDeps struct {
	// Module describes a processor module: its name, whether it has its payment.plans.v1
	// setup (PRD 5.8), and the destinations it charges.
	Module func(ctx context.Context, module string) PlanModule
	// CallProvider posts one payment.plans.v1 request envelope to module's operation, as
	// the core, and returns the provider's HTTP status and body. It answers
	// ErrModuleUnreachable when the module lacks its setup and ErrModuleNoAnswer when no
	// answer came back.
	CallProvider func(ctx context.Context, module, operation string, body []byte) (int, []byte, error)
	// ReturnURL is the core page a payment module sends the browser back to: the portal
	// plan page, or the staff plan page.
	ReturnURL func(ctx context.Context, plan domain.ID, staff bool) string
	// PayReturnURL is the core page a payment module sends the client's browser back to
	// after the first payment of an autopay (start_autopay_payment): the client portal.
	PayReturnURL func(ctx context.Context) string
	// PortalLink is the plan's (or its payment method page's) client portal address
	// (CORE-42), "" when the firm has no public host.
	PortalLink func(ctx context.Context, plan domain.ID, method bool) string
	// Notify raises an in-app notice for each user.
	Notify func(ctx context.Context, users []domain.ID, kind, title, link string, matter domain.ID) error
}

// SetPlans wires payment plans.
func (s *Service) SetPlans(d PlanDeps) { s.plans = d }

// PlansAvailable reports whether the firm's processor runs payment plans (PRD 5.8): built-in
// LawPay, or a processor module that provides payment.plans.v1. When it doesn't, the reason
// is the Billing tab's line.
func (s *Service) PlansAvailable(ctx context.Context) (bool, string) {
	if _, err := s.planDB(); err != nil {
		return false, PlansNeedProcessor
	}
	return s.processorRunsPlans(ctx, s.setting(ctx, "payments.processor"))
}

// processorRunsPlans reports whether processor runs plans now.
func (s *Service) processorRunsPlans(ctx context.Context, processor string) (bool, string) {
	if processor == BuiltinLawPay || processor == "" {
		return true, ""
	}
	if s.planModule(ctx, processor).Ready {
		return true, ""
	}
	return false, PlansNeedProcessor
}

// PlanInput is the New payment plan form and the create and update bodies.
type PlanInput struct {
	MatterID         domain.ID    `json:"matter_id"`
	PayerContactID   domain.ID    `json:"payer_contact_id"`
	TotalCents       domain.Cents `json:"total_cents"`
	DownPaymentCents domain.Cents `json:"down_payment_cents"`
	InstallmentCents domain.Cents `json:"installment_cents"`
	InstallmentCount int          `json:"installment_count"`
	Interval         string       `json:"interval"`
	FirstOn          string       `json:"first_on"`
	Destination      string       `json:"destination"`
	InvoiceIDs       []domain.ID  `json:"invoice_ids"`
	Note             string       `json:"note"`
}

// readPlan checks p may read plan: staff by role, a client only their own plan
// on a matter shared with them, never a withdrawn one.
func (s *Service) readPlan(ctx context.Context, p domain.Principal, plan PaymentPlan) error {
	if ClientOnly(p) {
		if plan.Status == PlanWithdrawn {
			return domain.NotFound("payment_plan")
		}
		if err := s.gate.Allow(ctx, p, domain.ResourceRef{Resource: domain.ResMatter, Action: domain.ActionRead, MatterID: plan.MatterID, SharedWithClient: true}); err != nil {
			return domain.NotFound("payment_plan")
		}
		u, err := s.d.Practice.User(ctx, p.UserID)
		if err != nil || u.ContactID != plan.PayerContactID {
			return domain.NotFound("payment_plan")
		}
		return nil
	}
	return s.allow(ctx, p, domain.ResPayment, domain.ActionRead, plan.MatterID)
}

// writePlan checks a staff write on plan's matter: billing write access.
func (s *Service) writePlan(ctx context.Context, p domain.Principal, matter domain.ID) error {
	if ClientOnly(p) {
		return domain.Forbidden("Only firm staff can change a payment plan here.")
	}
	return s.allow(ctx, p, domain.ResPayment, domain.ActionWrite, matter)
}

// PreviewPlan works out a plan without saving it, so the form shows the installments and
// down payment first (PLN-02).
func (s *Service) PreviewPlan(ctx context.Context, p domain.Principal, in PlanInput) (PaymentPlan, error) {
	if err := s.writePlan(ctx, p, in.MatterID); err != nil {
		return PaymentPlan{}, err
	}
	plan, err := s.buildPlan(ctx, in, s.setting(ctx, "payments.processor"))
	if err != nil {
		return PaymentPlan{}, err
	}
	return s.viewPlan(ctx, plan, nil), nil
}

// errPlanPayer refuses a payer who isn't on the matter. It is checked again in the write
// that saves the plan, under the lock HoldMoney takes, since the payer may have been taken
// off the matter meanwhile.
func errPlanPayer() error {
	return domain.Invalid("payer_contact_id", "Pick a payer who is a contact on this matter.")
}

// buildPlan checks a plan's terms. processor is payments.processor for a new plan, or the
// module recorded on a plan being changed; changing the setting never moves a plan.
func (s *Service) buildPlan(ctx context.Context, in PlanInput, processor string) (PaymentPlan, error) {
	if processor == "" {
		processor = BuiltinLawPay
	}
	if ok, why := s.processorRunsPlans(ctx, processor); !ok {
		if processor != s.setting(ctx, "payments.processor") {
			why = moduleUnreachable(s.planModule(ctx, processor).Name)
		}
		return PaymentPlan{}, domain.Conflict(why)
	}
	m, err := s.matter(ctx, in.MatterID)
	if err != nil {
		return PaymentPlan{}, err
	}
	if in.PayerContactID.IsZero() {
		if clients := s.clientParties(m.ID); len(clients) > 0 {
			in.PayerContactID = clients[0]
		}
	}
	if in.PayerContactID.IsZero() || !s.isParty(m.ID, in.PayerContactID) {
		return PaymentPlan{}, errPlanPayer()
	}
	if s.contactEmail(ctx, in.PayerContactID) == "" {
		return PaymentPlan{}, domain.Invalid("payer_contact_id", "The payer needs an email address on their contact, so the plan can be sent.")
	}
	down, installment, count, err := planAmounts(in.TotalCents, in.DownPaymentCents, in.InstallmentCents, in.InstallmentCount)
	if err != nil {
		return PaymentPlan{}, err
	}
	if _, _, err := planUnit(in.Interval); err != nil {
		return PaymentPlan{}, err
	}
	first := strings.TrimSpace(in.FirstOn)
	if _, err := parseDate("first_on", first); err != nil {
		return PaymentPlan{}, err
	}
	if first <= s.today(ctx) {
		return PaymentPlan{}, domain.Invalid("first_on", "The first installment must be tomorrow or later.")
	}
	plan := PaymentPlan{MatterID: m.ID, PayerContactID: in.PayerContactID, TotalCents: in.TotalCents, DownPaymentCents: down,
		InstallmentCents: installment, InstallmentCount: count, Interval: in.Interval, FirstOn: first, Destination: in.Destination,
		Note: trimNote(in.Note), Status: PlanOffered, Processor: processor, InvoiceIDs: []domain.ID{}}
	if onModule(plan) {
		if !slices.Contains(s.planModule(ctx, processor).Destinations, in.Destination) {
			return PaymentPlan{}, domain.Invalid("destination", "The firm's payment module doesn't take payments to "+in.Destination+". Pick the other destination.")
		}
		if in.Destination == DestTrust && s.planTrustID(ctx).IsZero() {
			return PaymentPlan{}, domain.Invalid("destination", "Trust plans need the Togavsu trust account that records deposits. An admin can pick it in Administrative > Payments.")
		}
	}
	switch in.Destination {
	case DestTrust:
		if len(in.InvoiceIDs) > 0 {
			return PaymentPlan{}, domain.Invalid("invoice_ids", "A trust plan is deposited to trust and pays no invoice directly.")
		}
	case DestOperating:
		if s.setting(ctx, "payments.plan_allow_operating") != "true" {
			return PaymentPlan{}, domain.Invalid("destination", "This firm's plans go to trust. An admin can allow operating plans in Administrative > Payments.")
		}
		if len(in.InvoiceIDs) == 0 {
			return PaymentPlan{}, domain.Invalid("invoice_ids", "Pick the invoices an operating plan pays.")
		}
		seen := map[domain.ID]bool{}
		for _, id := range in.InvoiceIDs {
			inv, err := s.invoice(ctx, id)
			if err != nil || inv.MatterID != m.ID {
				return PaymentPlan{}, domain.Invalid("invoice_ids", "Each invoice must be on this matter.")
			}
			if !inv.Open() {
				return PaymentPlan{}, domain.Invalid("invoice_ids", "Invoice "+inv.Number+" isn't sent with a balance due.")
			}
			if !seen[id] {
				seen[id] = true
				plan.InvoiceIDs = append(plan.InvoiceIDs, id)
			}
		}
	default:
		return PaymentPlan{}, domain.Invalid("destination", "Pick where the money goes: trust or operating.")
	}
	return plan, nil
}

// CreatePlan saves an offered plan and emails the payer the portal link (PLN-01).
func (s *Service) CreatePlan(ctx context.Context, p domain.Principal, in PlanInput) (PaymentPlan, error) {
	if err := s.writePlan(ctx, p, in.MatterID); err != nil {
		return PaymentPlan{}, err
	}
	plan, err := s.buildPlan(ctx, in, s.setting(ctx, "payments.processor"))
	if err != nil {
		return PaymentPlan{}, err
	}
	meta, err := s.meta(p)
	if err != nil {
		return PaymentPlan{}, err
	}
	plan.ID, plan.CreatedBy, plan.CreatedAt, plan.UpdatedAt = meta.ID, actor(p), meta.CreatedAt, meta.CreatedAt
	err = s.write(ctx, p, func(t *txn) error {
		if !s.isParty(plan.MatterID, plan.PayerContactID) {
			return errPlanPayer()
		}
		if err := t.insertPlan(plan); err != nil {
			return err
		}
		if err := t.created(RecordPlan, plan.ID, plan, ""); err != nil {
			return err
		}
		return t.event(EventPlanOffered, RecordPlan, plan.ID, plan.MatterID, "Payment plan of "+planMoney(plan.TotalCents)+" offered", false)
	})
	if err != nil {
		return PaymentPlan{}, err
	}
	s.sendPlanOffer(ctx, plan)
	return s.GetPlan(ctx, p, plan.ID)
}

// UpdatePlan changes an offered plan. It's sent again with the new terms.
func (s *Service) UpdatePlan(ctx context.Context, p domain.Principal, id domain.ID, in PlanInput) (PaymentPlan, error) {
	unlock := lockPlan(id)
	defer unlock()
	before, err := s.loadPlan(ctx, id)
	if err != nil {
		return PaymentPlan{}, err
	}
	if err := s.writePlan(ctx, p, before.MatterID); err != nil {
		return PaymentPlan{}, err
	}
	if before.Status != PlanOffered {
		return PaymentPlan{}, domain.Conflict("Only an offered plan can be changed. Once a plan is active, the client can change the card or bank account, and anyone can cancel it.")
	}
	in.MatterID = before.MatterID
	next, err := s.buildPlan(ctx, in, before.Processor)
	if err != nil {
		return PaymentPlan{}, err
	}
	if onModule(before) {
		if before.AttentionCode == attentionAuthorization {
			return PaymentPlan{}, domain.Conflict("Check this plan with the payment module and mark it as checked before you change it.")
		}
		if err := s.endModuleSessions(ctx, p, before); err != nil {
			return PaymentPlan{}, err
		}
	}
	next.ID, next.CreatedBy, next.CreatedAt, next.Processor = before.ID, before.CreatedBy, before.CreatedAt, before.Processor
	next.AttentionCode = keptAttention(before.AttentionCode)
	err = s.write(ctx, p, func(t *txn) error {
		if !s.isParty(next.MatterID, next.PayerContactID) {
			return errPlanPayer()
		}
		if err := t.updatePlan(next); err != nil {
			return err
		}
		if err := t.putPlanInvoices(next); err != nil {
			return err
		}
		if err := t.event(EventPlanUpdated, RecordPlan, id, next.MatterID, "Payment plan of "+planMoney(next.TotalCents)+" changed and sent again", false); err != nil {
			return err
		}
		return t.diff(RecordPlan, id, before, next, "")
	})
	if err != nil {
		return PaymentPlan{}, err
	}
	s.sendPlanOffer(ctx, next)
	return s.GetPlan(ctx, p, id)
}

// WithdrawPlan takes back an offered plan before the client authorizes it.
func (s *Service) WithdrawPlan(ctx context.Context, p domain.Principal, id domain.ID) (PaymentPlan, error) {
	unlock := lockPlan(id)
	defer unlock()
	before, err := s.loadPlan(ctx, id)
	if err != nil {
		return PaymentPlan{}, err
	}
	if err := s.writePlan(ctx, p, before.MatterID); err != nil {
		return PaymentPlan{}, err
	}
	if before.Status != PlanOffered {
		return PaymentPlan{}, domain.Conflict("Only an offered plan can be withdrawn. Cancel an active plan instead.")
	}
	if onModule(before) {
		// End any open session first, and cancel a schedule an unclear setup may have made.
		if err := s.endModuleSessions(ctx, p, before); err != nil {
			return PaymentPlan{}, err
		}
		if before, err = s.loadPlan(ctx, id); err != nil {
			return PaymentPlan{}, err
		}
	}
	next := before
	next.Status, next.AttentionCode = PlanWithdrawn, keptAttention(before.AttentionCode)
	err = s.write(ctx, p, func(t *txn) error {
		if err := t.updatePlan(next); err != nil {
			return err
		}
		if err := t.event(EventPlanWithdrawn, RecordPlan, id, next.MatterID, "Payment plan of "+planMoney(next.TotalCents)+" withdrawn", false); err != nil {
			return err
		}
		return t.diff(RecordPlan, id, before, next, "withdrawn")
	})
	if err != nil {
		return PaymentPlan{}, err
	}
	return s.GetPlan(ctx, p, id)
}

// GetPlan is one plan with its installments.
func (s *Service) GetPlan(ctx context.Context, p domain.Principal, id domain.ID) (PaymentPlan, error) {
	plan, err := s.loadPlan(ctx, id)
	if err != nil {
		return PaymentPlan{}, err
	}
	if err := s.readPlan(ctx, p, plan); err != nil {
		return PaymentPlan{}, err
	}
	occ, err := s.planOccurrences(ctx, id)
	if err != nil {
		return PaymentPlan{}, err
	}
	return s.viewPlan(ctx, plan, occ), nil
}

// PlanNotice is what a module's own token, with no viewer, reads of a plan: who pays it and
// where it stands, enough to word a plan notice. Amounts, dates, linked invoices, the
// authorization record and LawPay ids stay with staff and the paying client.
type PlanNotice struct {
	ID             domain.ID `json:"id"`
	MatterID       domain.ID `json:"matter_id"`
	PayerContactID domain.ID `json:"payer_contact_id"`
	Status         string    `json:"status"`
}

// PlanFor is the plan as p may see it: the whole plan, or for a module's own token with
// no viewer, the PlanNotice.
func PlanFor(p domain.Principal, plan PaymentPlan) any {
	if moduleServiceCall(p) {
		return PlanNotice{ID: plan.ID, MatterID: plan.MatterID, PayerContactID: plan.PayerContactID, Status: plan.Status}
	}
	return plan
}

// CheckPlanLink is CORE-42's check before the core hands out a plan's portal address. The
// caller must be able to read the plan.
func (s *Service) CheckPlanLink(ctx context.Context, p domain.Principal, id domain.ID) error {
	plan, err := s.loadPlan(ctx, id)
	if err != nil {
		return err
	}
	return s.readPlan(ctx, p, plan)
}

// ListPlans lists the plans p may read, oldest first, a page at a time.
func (s *Service) ListPlans(ctx context.Context, p domain.Principal, f PlanFilter) ([]PaymentPlan, string, error) {
	if err := s.plansOnRead(); err != nil {
		return nil, "", err
	}
	if !f.MatterID.IsZero() {
		if ClientOnly(p) {
			if err := s.checkBillingMatterFilter(ctx, p, f.MatterID); err != nil {
				return nil, "", err
			}
		} else if err := s.allow(ctx, p, domain.ResPayment, domain.ActionRead, f.MatterID); err != nil {
			return nil, "", err
		}
	}
	limit := f.Limit
	if !positive(int64(limit)) {
		limit = s.settingInt(ctx, "api.page_size")
	}
	var out []PaymentPlan
	cursor := f.Cursor
	for {
		rows, err := s.planRows(ctx, PlanFilter{MatterID: f.MatterID, Status: f.Status, Cursor: cursor})
		if err != nil {
			return nil, "", err
		}
		if len(rows) == 0 {
			return out, "", nil
		}
		for _, plan := range rows {
			cursor = string(plan.ID)
			if s.readPlan(ctx, p, plan) != nil {
				continue
			}
			occ, err := s.planOccurrences(ctx, plan.ID)
			if err != nil {
				return nil, "", err
			}
			out = append(out, s.viewPlan(ctx, plan, occ))
			if len(out) == limit {
				return out, cursor, nil
			}
		}
	}
}

func (s *Service) plansOnRead() error {
	_, err := s.planDB()
	return err
}

// PlanOccurrences lists what LawPay reported for each installment of a plan.
func (s *Service) PlanOccurrences(ctx context.Context, p domain.Principal, id domain.ID) ([]PlanOccurrence, error) {
	plan, err := s.loadPlan(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := s.readPlan(ctx, p, plan); err != nil {
		return nil, err
	}
	return s.planOccurrences(ctx, id)
}

// MatterPlans lists the plans on a matter that are offered, running or failed to set up,
// for the Billing tab and the closing warning.
func (s *Service) MatterPlans(ctx context.Context, p domain.Principal, matter domain.ID) ([]PaymentPlan, error) {
	plans, _, err := s.ListPlans(ctx, p, PlanFilter{MatterID: matter, Limit: s.settingInt(ctx, "api.max_page_size")})
	return plans, err
}

// RunningPlanNames names the matter's active or past due plans for the closing warning
// (PLN-08). It checks no access: the caller already checked the matter.
func (s *Service) RunningPlanNames(ctx context.Context, matter domain.ID) ([]string, error) {
	if _, err := s.planDB(); err != nil {
		return nil, nil
	}
	rows, err := s.planRows(ctx, PlanFilter{MatterID: matter, Status: []string{PlanActive, PlanPastDue}})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, plan := range rows {
		out = append(out, planName(plan, s.contactName(ctx, plan.PayerContactID)))
	}
	return out, nil
}

// autopayHolds names each invoice charge a processor still holds, or was asked for and
// hasn't answered, for contact's autopay on matter. It would run on their card after they left the matter or the client role, so
// it keeps them there until the autopay is stopped, which cancels it.
func (s *Service) autopayHolds(ctx context.Context, matter, contact domain.ID) ([]string, error) {
	if !s.autopayOn() {
		return nil, nil
	}
	charges, err := s.queryCharges(ctx, `WHERE matter_id = $1 AND status = 'scheduled'
 AND autopay_id IN (SELECT id FROM invoice_autopay WHERE contact_id = $2) ORDER BY scheduled_for, id`, matter, contact)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range charges {
		out = append(out, "an autopay charge of "+planMoney(c.AmountCents)+" scheduled for "+c.ScheduledFor+" (stop the autopay first)")
	}
	rows, err := s.apConn(ctx).QueryContext(ctx, `SELECT c.amount_cents, to_char(c.scheduled_for, 'YYYY-MM-DD') FROM invoice_autopay_module_calls c JOIN invoice_autopay a ON a.id = c.autopay_id
 WHERE a.matter_id = $1 AND a.contact_id = $2 AND c.operation = 'schedule_invoice' AND c.status = 'waiting' ORDER BY c.scheduled_for, c.request_id`, string(matter), string(contact))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var amount int64
		var on string
		if err := rows.Scan(&amount, &on); err != nil {
			return nil, err
		}
		out = append(out, "an autopay charge of "+planMoney(domain.Cents(amount))+" being scheduled for "+on+" (stop the autopay first)")
	}
	return out, rows.Err()
}

// PartyHolds names the pending payments, scheduled autopay charges, running plans and any
// charge being made right now that keep contact on matter. A plan the client is setting up
// on a payment module's page counts too: the module can start it at any moment. It checks no access: the caller already checked the matter.
func (s *Service) PartyHolds(ctx context.Context, matter, contact domain.ID) ([]string, error) {
	pays, _, err := findOf[Payment](ctx, s.d.Store, kindPayment, Where{MatterID: matter, Status: []string{PayPending}})
	if err != nil {
		return nil, err
	}
	var out []string
	if s.isCharging(matter, contact) {
		out = append(out, "a payment being made right now")
	}
	for _, pay := range pays {
		if pay.ContactID == contact {
			out = append(out, "a pending payment of "+planMoney(pay.AmountCents))
		}
	}
	scheduled, err := s.autopayHolds(ctx, matter, contact)
	if err != nil {
		return nil, err
	}
	out = append(out, scheduled...)
	if _, err := s.planDB(); err != nil {
		return out, nil
	}
	plans, err := s.planRows(ctx, PlanFilter{MatterID: matter, Status: []string{PlanActive, PlanPastDue, PlanOffered}})
	if err != nil {
		return nil, err
	}
	for _, plan := range plans {
		if plan.PayerContactID == contact && (plan.Status != PlanOffered || onModule(plan) && plan.AuthorizedAt != nil) {
			out = append(out, planName(plan, s.contactName(ctx, contact)))
		}
	}
	return out, nil
}

// planName is how a warning or email names a plan.
func planName(plan PaymentPlan, payer string) string {
	name := "the " + planMoney(plan.TotalCents) + " payment plan"
	if payer != "" {
		name += " for " + payer
	}
	return name + " (" + strings.ToLower(planStatusLabel(plan.Status)) + ")"
}

func (s *Service) contactName(ctx context.Context, id domain.ID) string {
	if c, err := s.d.Practice.Contact(ctx, id); err == nil {
		return c.FullName
	}
	return ""
}

// contactEmail is the contact's current email, primary first.
func (s *Service) contactEmail(ctx context.Context, contact domain.ID) string {
	today := s.today(ctx)
	var pick string
	for _, e := range s.d.Practice.Emails(contact) {
		if e.Email == "" || e.EffectiveTo != "" && e.EffectiveTo < today || e.EffectiveFrom != "" && e.EffectiveFrom > today {
			continue
		}
		if pick == "" || e.Primary {
			pick = e.Email
		}
		if e.Primary {
			break
		}
	}
	return pick
}

// viewPlan adds names and the installment list. Recorded occurrences come first by date;
// the dates LawPay hasn't reached yet follow as upcoming.
func (s *Service) viewPlan(ctx context.Context, plan PaymentPlan, occ []PlanOccurrence) PaymentPlan {
	if m, err := s.d.Practice.Matter(ctx, plan.MatterID); err == nil {
		plan.MatterNumber, plan.MatterName = m.Number, m.Name
	}
	plan.PayerName = s.contactName(ctx, plan.PayerContactID)
	if plan.InvoiceIDs == nil {
		plan.InvoiceIDs = []domain.ID{}
	}
	plan.Invoices = nil
	for _, id := range plan.InvoiceIDs {
		label := PlanInvoiceLabel{ID: id}
		if inv, err := s.invoice(ctx, id); err == nil {
			label.Number = inv.Number
		}
		plan.Invoices = append(plan.Invoices, label)
	}
	plan.Attention = s.planAttention(ctx, plan)
	plan.Installments = []PlanInstallment{}
	plan.PaidCents = noCents
	if !plan.DownPaymentID.IsZero() {
		plan.PaidCents += plan.DownPaymentCents
	}
	sort.SliceStable(occ, func(i, j int) bool { return occ[i].DueOn < occ[j].DueOn })
	for i, o := range occ {
		plan.Installments = append(plan.Installments, PlanInstallment{Number: i + 1, OccurrenceID: o.OccurrenceID, DueOn: o.DueOn,
			AmountCents: o.AmountCents, Status: o.Status, Attempts: o.Attempts, TransactionID: o.TransactionID, PaymentID: o.PaymentID})
		if o.Status == InstallmentPaid || o.Status == InstallmentTaken {
			plan.PaidCents += o.AmountCents
		}
	}
	if plan.Status == PlanCancelled || plan.Status == PlanWithdrawn || plan.Status == PlanSetupFailed || plan.Status == PlanCompleted {
		return plan
	}
	dates := planDates(plan.FirstOn, plan.Interval, plan.InstallmentCount)
	for i := len(occ); i < len(dates); i++ {
		plan.Installments = append(plan.Installments, PlanInstallment{Number: i + 1, DueOn: dates[i], AmountCents: plan.InstallmentCents, Status: InstallmentUpcoming})
	}
	return plan
}

// PlanAuthorizationText is the firm's authorization words with the firm's name filled in.
func (s *Service) PlanAuthorizationText(ctx context.Context) string {
	text := s.setting(ctx, "payments.plan_authorization_text")
	if strings.TrimSpace(text) == "" {
		text = settings.PlanAuthorizationText
	}
	firm := s.setting(ctx, "firm.name")
	if firm == "" {
		firm = "the firm"
	}
	return strings.ReplaceAll(text, "{firm_name}", firm)
}

// PlanDestinationWords says where a plan's money goes, in plain words (PRD 5.5).
func PlanDestinationWords(plan PaymentPlan) string {
	if plan.Destination == DestTrust {
		return "Deposited to your trust account with the firm"
	}
	var nums []string
	for _, inv := range plan.Invoices {
		if inv.Number != "" {
			nums = append(nums, inv.Number)
		}
	}
	switch len(nums) {
	case planZero:
	case planOne:
		return "Applied to invoice " + nums[planZero]
	default:
		return "Applied to invoices " + strings.Join(nums, ", ")
	}
	return "Applied to the firm's invoices"
}
