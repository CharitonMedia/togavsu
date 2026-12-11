package modules

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/api"
	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// PaymentPlansContract is the contract a processor module provides to run payment plans
// and invoice autopay in place of built-in LawPay (batch 3 PRD 5.8). The core is its only
// consumer: it calls the provider itself and records the provider's events itself.
const PaymentPlansContract = "payment.plans.v1"

// PaymentPlansOperations are the five operations a provider declares to have its setup.
var PaymentPlansOperations = []string{"create_plan", "update_method", "cancel_plan", "schedule_invoice", "cancel_scheduled"}

// AutopayCheckoutOperation opens the provider's page for the payment an autopay starts
// from. It is optional: a provider with the five operations keeps its plans, its
// scheduled charges and its event intake without it, and only the pay page's autopay box
// needs it (AutopayCheckoutReady), since its page is the only place a client enters a card
// or bank account for a module.
const AutopayCheckoutOperation = "start_autopay_payment"

// AutopayCheckoutReady reports whether a provider with its payment.plans.v1 setup also
// provides start_autopay_payment, so a client can start an autopay on its page.
func AutopayCheckoutReady(in *Installed) bool {
	if !PaymentPlansReady(in) {
		return false
	}
	_, ok := in.Manifest.ProvideOperation(PaymentPlansContract, AutopayCheckoutOperation)
	return ok
}

// PaymentPlansReady reports whether an installed module has its setup for
// payment.plans.v1: enabled, payment_processor declared, every operation provided, and
// contracts:provide and payments:write approved by the admin.
func PaymentPlansReady(in *Installed) bool {
	if in == nil || !in.Enabled || in.Manifest.PaymentProcessor == nil || !in.Approved["contracts:provide"] || !in.Approved["payments:write"] {
		return false
	}
	for _, op := range PaymentPlansOperations {
		if _, ok := in.Manifest.ProvideOperation(PaymentPlansContract, op); !ok {
			return false
		}
	}
	return true
}

// ErrPlanModuleUnreachable is the answer when a plan's recorded module lacks its setup.
var ErrPlanModuleUnreachable = errors.New("modules: the payment module doesn't have its payment.plans.v1 setup")

// ErrPlanNoAnswer means the provider gave no answer the core could read. The core calls
// again only with the same request_id.
var ErrPlanNoAnswer = errors.New("modules: the payment module didn't answer")

// PlanEvent is one payment.plans.v1 event pushed by its provider.
type PlanEvent struct {
	Module  string
	Event   string
	EventID string
	Data    json.RawMessage
}

// SetPlanEvents wires the core's recorder of payment.plans.v1 events. Each event is
// recorded in the push's own request and forwarded to no module.
func (s *Service) SetPlanEvents(fn func(ctx context.Context, ev PlanEvent) error) { s.planEvents = fn }

// CallPlanProvider posts one payment.plans.v1 operation to moduleID as the core, the
// contract's only consumer: signed with the module's webhook secret and the core's own
// sender identity, with no context token. The core has already checked the staff user's
// role and walls, or the client's own session. Every call is audited as a contract call
// with consumer core.
func (s *Service) CallPlanProvider(ctx context.Context, moduleID, operation string, body []byte) (int, []byte, error) {
	in, err := s.Installed(ctx, moduleID)
	if err != nil || !PaymentPlansReady(in) {
		return 0, nil, ErrPlanModuleUnreachable
	}
	op, ok := in.Manifest.ProvideOperation(PaymentPlansContract, operation)
	if !ok {
		return 0, nil, ErrPlanModuleUnreachable
	}
	maxBytes, err := s.intSetting(ctx, contractCallMaxBytesKey)
	if err != nil {
		return 0, nil, err
	}
	if maxBytes <= zero {
		maxBytes = domain.ContractCallMaxBytes
	}
	system := domain.SystemPrincipal()
	if len(body) > maxBytes {
		return 0, nil, &domain.APIError{Code: "payload_too_large", Message: "request body exceeds modules.contract_call_max_bytes"}
	}
	if s.d.Runtime == nil {
		return 0, nil, domain.Conflict("module runtime is not available")
	}
	row, err := s.row(ctx, moduleID)
	if err != nil {
		return 0, nil, err
	}
	secret, err := s.open(row.WebhookSecret)
	if err != nil {
		return 0, nil, err
	}
	url := strings.TrimRight(s.d.Runtime.BaseURL(moduleID), "/") + op.Path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	headers := SignCoreWebhookHeaders(secret, s.now(), body)
	if headers == nil {
		return 0, nil, errors.New("modules: empty webhook secret")
	}
	for key, values := range headers {
		req.Header[key] = values
	}
	req.Header.Set("X-Togavsu-Contract", PaymentPlansContract)
	req.Header.Set("X-Togavsu-Contract-Operation", operation)
	req.Header.Set("X-Togavsu-Contract-Consumer", "core")
	resp, err := s.d.HTTP.Do(req)
	if err != nil {
		if aerr := s.auditContractCall(ctx, system, PaymentPlansContract, operation, "core", moduleID, zero, "provider_unreachable"); aerr != nil {
			return 0, nil, aerr
		}
		return 0, nil, ErrPlanNoAnswer
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxBytes)+1))
	if err != nil || len(answer) > maxBytes {
		if aerr := s.auditContractCall(ctx, system, PaymentPlansContract, operation, "core", moduleID, resp.StatusCode, "response_unreadable"); aerr != nil {
			return 0, nil, aerr
		}
		return 0, nil, ErrPlanNoAnswer
	}
	if err := s.auditContractCall(ctx, system, PaymentPlansContract, operation, "core", moduleID, resp.StatusCode, "ok"); err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, answer, nil
}

// pushPlanEvent takes a payment.plans.v1 event from its provider. The bearer must hold
// contracts:provide and payments:write, the module must have its setup, and the core's
// recorder decides whether the event names a plan recorded with this module. Nothing is
// forwarded to another module.
func (s *Service) pushPlanEvent(ctx context.Context, c Caller, in BindingContractEvent) error {
	p := c.Principal
	if p.ModuleID == "" || (p.Source != domain.SourceModule && p.Source != domain.SourceService) || !p.UserID.IsZero() {
		return domain.Forbidden("only a provider module service token may push a contract event")
	}
	for _, scope := range []string{"contracts:provide", "payments:write"} {
		if c.Bearer && !hasScope(c.Scopes, scope) {
			return scopeDenied(scope)
		}
	}
	if in.Contract != PaymentPlansContract {
		return domain.Invalid("contract", "body contract must equal route contract")
	}
	reserved, err := api.CoreEventNamespace(in.Event)
	if err != nil {
		return err
	}
	if strings.TrimSpace(in.Event) == "" || reserved {
		return domain.Invalid("event", "use a payment.plans.v1 event")
	}
	if !validEventUUID(in.EventID) {
		return domain.Invalid("event_id", "use a UUID")
	}
	if _, err := time.Parse(time.RFC3339Nano, in.OccurredAt); err != nil {
		return domain.Invalid("occurred_at", "use an RFC3339 timestamp")
	}
	if data := bytes.TrimSpace(in.Data); len(data) == zero || data[zero] != '{' || !json.Valid(data) {
		return domain.Invalid("data", "data must be a JSON object")
	}
	provider, err := s.Installed(ctx, p.ModuleID)
	if err != nil || !PaymentPlansReady(provider) {
		return domain.Forbidden("This module doesn't have its payment.plans.v1 setup, so its events aren't recorded. Retry the push once the admin restores it.")
	}
	if s.planEvents == nil {
		return domain.Conflict("payment plans aren't running")
	}
	if err := s.planEvents(ctx, PlanEvent{Module: p.ModuleID, Event: in.Event, EventID: strings.ToLower(in.EventID), Data: in.Data}); err != nil {
		return err
	}
	auditID, err := domain.NewID()
	if err != nil {
		return err
	}
	_, err = s.d.Audit.Record(ctx, p, audit.Change{Entity: "module_contract_event", EntityID: auditID, Field: "push",
		New: PaymentPlansContract + ":" + in.Event + " provider=" + p.ModuleID + " consumers=core", Reason: "module.contract_event"})
	return err
}
