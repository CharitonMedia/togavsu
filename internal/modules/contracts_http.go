package modules

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func scopeDenied(scope string) error {
	return &domain.APIError{Code: "scope_denied", Message: "this token lacks the " + scope + " scope"}
}

// listContractProviders is GET /api/v1/modules/contracts/{contract}/providers (CORE-31).
// Returns provider module ids the caller is linked to — never addresses.
func (h *Handler) listContractProviders(w http.ResponseWriter, r *http.Request, c Caller) {
	if c.Bearer && !hasScope(c.Scopes, "contracts:call") {
		writeErr(w, scopeDenied("contracts:call"))
		return
	}
	if !c.Bearer || c.Principal.ModuleID == "" {
		writeErr(w, domain.Forbidden("only a module token may list linked providers"))
		return
	}
	list, err := h.Svc.ListLinkedProviders(r.Context(), c.Principal, r.PathValue("contract"))
	h.writePaged(w, r, list, func(id string) string { return id }, err)
}

// callContract is POST /api/v1/modules/contracts/{contract}/{operation} (CORE-31).
func (h *Handler) callContract(w http.ResponseWriter, r *http.Request, c Caller) {
	if strings.TrimSpace(r.PathValue("contract")) == ProcessorPaymentContract {
		if len(r.Header.Get("Idempotency-Key")) > limits().IdemKeyChars {
			writeErr(w, invalid("Idempotency-Key", "an Idempotency-Key is at most 200 characters"))
			return
		}
		if !hasScope(c.Scopes, "payments:write") {
			writeErr(w, scopeDenied("payments:write"))
			return
		}
	}
	if c.Bearer && !hasScope(c.Scopes, "contracts:call") {
		writeErr(w, scopeDenied("contracts:call"))
		return
	}
	if !c.Bearer || c.Principal.ModuleID == "" {
		writeErr(w, domain.Forbidden("only a module token may call a contract"))
		return
	}
	maxBytes, err := h.Svc.intSetting(r.Context(), contractCallMaxBytesKey)
	if err != nil {
		writeErr(w, err)
		return
	}
	if maxBytes <= 0 {
		maxBytes = domain.ContractCallMaxBytes
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, int64(maxBytes)+1))
	if err != nil {
		writeErr(w, domain.Invalid("body", "could not read the request body"))
		return
	}
	if len(body) > maxBytes {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = w.Write([]byte(`{"code":"payload_too_large","message":"request body exceeds modules.contract_call_max_bytes"}`))
		return
	}
	status, header, resp, err := h.Svc.CallContract(r.Context(), c.Principal,
		r.PathValue("contract"), r.PathValue("operation"), body, r.Header.Get(ContextHeader), r.Header.Get(ContractProviderHeader))
	if err != nil {
		writeErr(w, err)
		return
	}
	for k, vs := range header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	_, _ = w.Write(resp)
}

// pushContractEvent is POST /api/v1/modules/contracts/{contract}/events (CORE-31).
func (h *Handler) pushContractEvent(w http.ResponseWriter, r *http.Request, c Caller) {
	if c.Bearer && !hasScope(c.Scopes, "contracts:provide") {
		writeErr(w, scopeDenied("contracts:provide"))
		return
	}
	var raw json.RawMessage
	if err := decode(r, &raw); err != nil {
		writeErr(w, err)
		return
	}
	var fields map[string]json.RawMessage
	if err := uniqueEventKeys(raw); err != nil {
		writeErr(w, err)
		return
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		writeErr(w, domain.Invalid("body", "send a contract event object"))
		return
	}
	if _, binding := fields["event"]; binding || fields["event_id"] != nil || fields["data"] != nil {
		var in BindingContractEvent
		if err := strictProcessorJSON(raw, &in); err != nil {
			writeErr(w, err)
			return
		}
		if strings.TrimSpace(r.PathValue("contract")) == PaymentPlansContract {
			// payment.plans.v1: the core is the consumer and records the event itself.
			if err := h.Svc.pushPlanEvent(r.Context(), c, in); err != nil {
				writeErr(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if err := h.Svc.pushBindingContractEvent(r.Context(), c.Principal, r.PathValue("contract"), in, raw); err != nil {
			writeErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if strings.TrimSpace(r.PathValue("contract")) == PaymentPlansContract {
		writeErr(w, domain.Invalid("body", "send payment.plans.v1 events in the broadcast envelope: contract, event, event_id, occurred_at and data"))
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	var in ContractEventWrite
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if err := h.Svc.PushContractEvent(r.Context(), c.Principal, r.PathValue("contract"), in); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// listContractLinks is GET /api/v1/modules/contract-links.
func (h *Handler) listContractLinks(w http.ResponseWriter, r *http.Request, c Caller) {
	list, err := h.Svc.ListContractLinks(r.Context(), c.Principal)
	h.writePaged(w, r, list, func(row ContractLink) string { return row.ID }, err)
}

// listContractLinkOptions is GET /api/v1/modules/contract-link-options.
func (h *Handler) listContractLinkOptions(w http.ResponseWriter, r *http.Request, c Caller) {
	list, err := h.Svc.ContractLinkOptions(r.Context(), c.Principal)
	h.writePaged(w, r, list, func(row ContractLinkOption) string {
		return row.Contract + "/" + row.ConsumerID + "/" + row.ProviderID
	}, err)
}

// linkContract is POST /api/v1/modules/contract-links.
func (h *Handler) linkContract(w http.ResponseWriter, r *http.Request, c Caller) {
	var in ContractLinkWrite
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	out, err := h.Svc.LinkContract(r.Context(), c.Principal, in)
	writeResult(w, http.StatusCreated, out, err)
}

// unlinkContract is DELETE /api/v1/modules/contract-links/{link_id}.
func (h *Handler) unlinkContract(w http.ResponseWriter, r *http.Request, c Caller) {
	if err := h.Svc.UnlinkContract(r.Context(), c.Principal, r.PathValue("link_id")); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// putBannerOrder is PUT /api/v1/modules/banner-order.
func (h *Handler) putBannerOrder(w http.ResponseWriter, r *http.Request, c Caller) {
	var in struct {
		Order []string `json:"order"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if err := h.Svc.SetStaffBannerOrder(r.Context(), c.Principal, in.Order); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
