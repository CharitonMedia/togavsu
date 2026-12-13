package core

import (
	"slices"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/modules"
)

// TestPLN58ProviderSetup: a processor module runs plans only while it meets
// payment.plans.v1's setup: enabled, payment_processor declared, all five operations
// provided and contracts:provide and payments:write approved. start_autopay_payment is
// optional: without it the module keeps its plans and only the autopay box is off.
func TestPLN58ProviderSetup(t *testing.T) {
	ops := func(names ...string) []modules.ContractOperation {
		var out []modules.ContractOperation
		for _, n := range names {
			out = append(out, modules.ContractOperation{Name: n, Path: "/contracts/" + n})
		}
		return out
	}
	full := func() *modules.Installed {
		return &modules.Installed{ID: "pay-proc", Enabled: true,
			Manifest: modules.Manifest{PaymentProcessor: &modules.PaymentProcessor{Destinations: []string{"trust"}},
				Provides: []modules.ContractProvide{{Contract: plansContract, Operations: ops(append(slices.Clone(modules.PaymentPlansOperations), modules.AutopayCheckoutOperation)...)}}},
			Approved: map[string]bool{"contracts:provide": true, "payments:write": true}}
	}
	if !plansProvider(full()) || !modules.AutopayCheckoutReady(full()) {
		t.Fatal("a module meeting the setup should run plans and offer autopay")
	}
	// A v1 provider with only the five operations keeps its plans; only autopay checkout is off.
	five := full()
	five.Manifest.Provides[0].Operations = ops(modules.PaymentPlansOperations...)
	if !plansProvider(five) || modules.AutopayCheckoutReady(five) {
		t.Fatal("a five-operation provider should run plans without the autopay box")
	}
	cases := map[string]func(*modules.Installed){
		"disabled":             func(in *modules.Installed) { in.Enabled = false },
		"no payment_processor": func(in *modules.Installed) { in.Manifest.PaymentProcessor = nil },
		"no contracts:provide": func(in *modules.Installed) { delete(in.Approved, "contracts:provide") },
		"no payments:write":    func(in *modules.Installed) { delete(in.Approved, "payments:write") },
		"no cancel_plan":       func(in *modules.Installed) { in.Manifest.Provides[0].Operations = ops("create_plan", "update_method") },
		"no schedule_invoice": func(in *modules.Installed) {
			in.Manifest.Provides[0].Operations = ops("create_plan", "update_method", "cancel_plan", "cancel_scheduled", "start_autopay_payment")
		},
		"no cancel_scheduled": func(in *modules.Installed) {
			in.Manifest.Provides[0].Operations = ops("create_plan", "update_method", "cancel_plan", "schedule_invoice", "start_autopay_payment")
		},
		"other contract": func(in *modules.Installed) { in.Manifest.Provides[0].Contract = "payment.plans.v2" },
	}
	for name, change := range cases {
		in := full()
		change(in)
		if plansProvider(in) || modules.AutopayCheckoutReady(in) {
			t.Errorf("%s: plans shown", name)
		}
	}
}
