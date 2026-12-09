package billing

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

func setConsultSettings(t *testing.T, f *fx, values map[string]string) {
	t.Helper()
	if f.svc.d.Settings == nil {
		t.Cleanup(overrideSettings(f.svc, nil))
	}
	for k, v := range values {
		if v == "" && (k == "lawpay.consult_fee_cents" || k == "lawpay.emergency_fee_cents") {
			// Simulate an old saved blank, before fee validation existed.
			store := settings.NewMemory()
			for _, def := range settings.Definitions() {
				old, err := f.svc.d.Settings.Get(f.ctx, def.Key)
				if err != nil {
					t.Fatal(err)
				}
				if err := store.Put(f.ctx, def.Key, old, f.now, f.admin.UserID); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.Put(f.ctx, k, v, f.now, f.admin.UserID); err != nil {
				t.Fatal(err)
			}
			reg, err := settings.New(store, quiet{})
			if err != nil {
				t.Fatal(err)
			}
			f.svc.d.Settings = reg
			continue
		}
		if _, err := f.svc.d.Settings.Set(f.ctx, k, v, f.admin); err != nil {
			t.Fatal(err)
		}
	}
}

func TestManualConsultPaymentsKeepEnteredAmount(t *testing.T) {
	for _, feeType := range []string{"standard_consultation", "emergency_consultation"} {
		for _, method := range []string{"cash", "check", "card"} {
			for _, state := range []string{"off", "unset", "set"} {
				for _, entry := range []string{"manual", "bulk"} {
					t.Run(feeType+"/"+method+"/"+state+"/"+entry, func(t *testing.T) {
						f := newFx(t)
						matter, contact := f.matter("Discounted consultation", "hourly", 0, 0)
						enabled, fee := "true", "15000"
						if state == "off" {
							enabled = "false"
						}
						if state == "unset" {
							fee = ""
						}
						setConsultSettings(t, f, map[string]string{"lawpay.consult_fee_enabled": enabled, "lawpay.consult_fee_cents": fee, "lawpay.emergency_fee_cents": fee})
						in := PaymentInput{ContactID: contact, MatterID: matter.ID, AmountCents: 10000, Destination: DestOperating, Method: method, FeeType: feeType}
						var pay Payment
						var err error
						if entry == "manual" {
							pay, err = f.svc.CreatePayment(f.ctx, f.staff, in)
						} else {
							var rows []Payment
							rows, err = f.svc.BulkPayments(f.ctx, f.staff, []PaymentInput{in, in})
							if err == nil {
								if len(rows) != 2 || rows[1].AmountCents != 10000 {
									t.Fatalf("bulk payments: %+v", rows)
								}
								pay = rows[0]
							}
						}
						if err != nil || pay.AmountCents != 10000 {
							t.Fatalf("payment: %+v, %v", pay, err)
						}
						saved, err := f.svc.Payment(f.ctx, f.staff, pay.ID)
						if err != nil || saved.AmountCents != 10000 || saved.FeeType != feeType {
							t.Fatalf("saved payment: %+v, %v", saved, err)
						}
					})
				}
			}
		}
	}
}

func TestProcessorConsultPaymentKeepsAuthorizedAmount(t *testing.T) {
	for _, feeType := range []string{"standard_consultation", "emergency_consultation"} {
		for _, actor := range []string{"staff", "client"} {
			for _, change := range []string{"fee changed", "fees off"} {
				t.Run(feeType+"/"+actor+"/"+change, func(t *testing.T) {
					f := newFx(t)
					matter, contact := f.matter("Authorized consultation", "hourly", 0, 0)
					capture := &grantCapture{}
					f.svc.SetProcessors(capture)
					setConsultSettings(t, f, map[string]string{"payments.processor": "alternate-pay", "lawpay.consult_fee_enabled": "true", "lawpay.consult_fee_cents": "15000", "lawpay.emergency_fee_cents": "15000"})
					p := f.staff
					if actor == "client" {
						p = f.clientUser(contact)
					}
					auth, err := f.svc.InitiateProcessorPayment(f.ctx, p, ProcessorInput{ProcessorModuleID: "alternate-pay", ContactID: contact, MatterID: matter.ID, AmountCents: 1, Destination: DestOperating, FeeType: feeType})
					if err != nil || auth.AmountCents != 15000 || len(capture.creds) != 1 {
						t.Fatalf("authorization: %+v, %v", auth, err)
					}
					if change == "fee changed" {
						setConsultSettings(t, f, map[string]string{"lawpay.consult_fee_cents": "20000", "lawpay.emergency_fee_cents": "20000"})
					} else {
						setConsultSettings(t, f, map[string]string{"lawpay.consult_fee_enabled": "false"})
					}
					module := domain.Principal{Source: domain.SourceModule, ModuleID: "alternate-pay"}
					in := PaymentInput{ContactID: contact, MatterID: matter.ID, AmountCents: auth.AmountCents, Destination: DestOperating, Method: "card", Status: PayCompleted, FeeType: feeType}
					for i := 0; i < 2; i++ {
						pay, err := f.svc.CreateProcessorPayment(f.ctx, module, capture.creds[0], in)
						if err != nil || pay.ID != auth.PaymentID || pay.AmountCents != auth.AmountCents || pay.Status != PayCompleted {
							t.Fatalf("completion %d: %+v, %v", i, pay, err)
						}
					}
					saved, err := f.svc.Payment(f.ctx, f.staff, auth.PaymentID)
					if err != nil || saved.AmountCents != auth.AmountCents || countKind(t, f, kindPayment) != 1 {
						t.Fatalf("saved payment: %+v, %v", saved, err)
					}
				})
			}
		}
	}
}

func TestConsultChargesRequireEnabledFee(t *testing.T) {
	for _, feeType := range []string{"standard_consultation", "emergency_consultation"} {
		for _, state := range []string{"off", "unset"} {
			t.Run(feeType+"/"+state, func(t *testing.T) {
				f, gateway, client, matter, contact, _ := pmsFixture(t)
				capture := &grantCapture{}
				f.svc.SetProcessors(capture)
				values := map[string]string{"lawpay.consult_fee_cents": "", "lawpay.emergency_fee_cents": ""}
				want := "consult_fee_unset"
				if state == "off" {
					values = map[string]string{"lawpay.consult_fee_enabled": "false"}
					want = "consult_fee_off"
				}
				setConsultSettings(t, f, values)
				_, err := f.svc.CreateOperatingCharge(f.ctx, f.staff, fake.CardToken, feeType)
				var problem *PaymentError
				if !errors.As(err, &problem) || problem.Code != want || gateway.ChargeCalls != 0 {
					t.Fatalf("charge: %v, calls=%d", err, gateway.ChargeCalls)
				}
				setConsultSettings(t, f, map[string]string{"payments.processor": "alternate-pay"})
				for _, p := range []domain.Principal{f.staff, client} {
					_, err := f.svc.InitiateProcessorPayment(f.ctx, p, ProcessorInput{ProcessorModuleID: "alternate-pay", ContactID: contact, MatterID: matter, AmountCents: 10000, Destination: DestOperating, FeeType: feeType})
					if !errors.As(err, &problem) || problem.Code != want || len(capture.creds) != 0 {
						t.Fatalf("authorization: %v, grants=%d", err, len(capture.creds))
					}
				}
			})
		}
	}
}

// Firm staff choose pro bono before authorization. The processor keeps that choice and
// the entered amount, including when the firm is not charging consultation fees.
func TestProcessorProBonoConsultKeepsEnteredAmount(t *testing.T) {
	for _, feeType := range []string{"standard_consultation", "emergency_consultation"} {
		for _, actor := range []string{"admin", "attorney", "staff", "client", "accountant"} {
			for _, state := range []string{"configured", "off", "unset"} {
				t.Run(feeType+"/"+actor+"/"+state, func(t *testing.T) {
					f := newFx(t)
					matter, contact := f.matter("Pro bono consultation", "hourly", 0, 0)
					capture := &grantCapture{}
					f.svc.SetProcessors(capture)
					values := map[string]string{"payments.processor": "alternate-pay", "lawpay.consult_fee_enabled": "true", "lawpay.consult_fee_cents": "15000", "lawpay.emergency_fee_cents": "40000"}
					if state == "off" {
						values["lawpay.consult_fee_enabled"] = "false"
					}
					if state == "unset" {
						values["lawpay.consult_fee_cents"] = ""
						values["lawpay.emergency_fee_cents"] = ""
					}
					setConsultSettings(t, f, values)
					p := map[string]domain.Principal{"admin": f.admin, "attorney": f.attorney, "staff": f.staff, "accountant": f.accountant}[actor]
					if actor == "client" {
						p = f.clientUser(contact)
					}
					api := newAPI(t, f)
					api.who[p.UserID] = p
					status, body, _ := api.do(p, http.MethodPost, "/api/v1/payments/processor-initializations", map[string]any{
						"processor_module_id": "alternate-pay", "contact_id": contact, "matter_id": matter.ID,
						"amount_cents": 10000, "destination": DestOperating, "fee_type": feeType, "is_pro_bono": true,
					})
					if actor == "client" || actor == "accountant" {
						if status != http.StatusForbidden || !strings.Contains(string(body), "Only firm staff can mark a payment pro bono.") || len(capture.creds) != 0 || countKind(t, f, kindProcessorInit) != 0 || countKind(t, f, kindPayment) != 0 {
							t.Fatalf("pro bono refusal: %d %s, grants=%d", status, body, len(capture.creds))
						}
						return
					}
					if status != http.StatusCreated {
						t.Fatalf("initialization: %d %s", status, body)
					}
					var auth ProcessorInit
					if err := json.Unmarshal(body, &auth); err != nil {
						t.Fatal(err)
					}
					if auth.AmountCents != 10000 || !auth.IsProBono || len(capture.creds) != 1 {
						t.Fatalf("authorization: %s", body)
					}
					// Completion omits the flag. The stored authorization must preserve it.
					module := domain.Principal{Source: domain.SourceModule, ModuleID: "alternate-pay"}
					in := PaymentInput{ContactID: contact, MatterID: matter.ID, AmountCents: auth.AmountCents, Destination: DestOperating, Method: "card", Status: PayCompleted, FeeType: feeType}
					for i := 0; i < 2; i++ {
						pay, err := f.svc.CreateProcessorPayment(f.ctx, module, capture.creds[0], in)
						if err != nil || pay.ID != auth.PaymentID || pay.AmountCents != 10000 || !pay.IsProBono {
							t.Fatalf("completion: %+v, %v", pay, err)
						}
					}
					saved, err := f.svc.Payment(f.ctx, f.staff, auth.PaymentID)
					if err != nil || saved.AmountCents != 10000 || !saved.IsProBono || countKind(t, f, kindPayment) != 1 {
						t.Fatalf("saved payment: %+v, %v", saved, err)
					}
				})
			}
		}
	}
}

func TestProcessorClientCannotChangeProBonoAfterAuthorization(t *testing.T) {
	for _, staleGrant := range []bool{false, true} {
		t.Run(fmt.Sprint(staleGrant), func(t *testing.T) {
			f := newFx(t)
			matter, contact := f.matter("Client consultation", "hourly", 0, 0)
			capture := &grantCapture{}
			f.svc.SetProcessors(capture)
			setConsultSettings(t, f, map[string]string{"payments.processor": "alternate-pay", "lawpay.consult_fee_cents": "17500"})
			auth, err := f.svc.InitiateProcessorPayment(f.ctx, f.clientUser(contact), ProcessorInput{ProcessorModuleID: "alternate-pay", ContactID: contact, MatterID: matter.ID, AmountCents: 1, Destination: DestOperating, FeeType: "standard_consultation"})
			if err != nil || auth.AmountCents != 17500 {
				t.Fatalf("authorization: %+v, %v", auth, err)
			}
			if staleGrant {
				// Simulate an authorization stored before the client pro bono bypass was fixed.
				auth.IsProBono, auth.AmountCents = true, 1
				if err := f.st.Put(f.ctx, kindProcessorInit, string(auth.ID), auth); err != nil {
					t.Fatal(err)
				}
			}
			module := domain.Principal{Source: domain.SourceModule, ModuleID: "alternate-pay"}
			in := PaymentInput{ContactID: contact, MatterID: matter.ID, AmountCents: auth.AmountCents, Destination: DestOperating, Method: "card", Status: PayCompleted, IsProBono: true}
			pay, err := f.svc.CreateProcessorPayment(f.ctx, module, capture.creds[0], in)
			if staleGrant {
				var problem *domain.APIError
				if !errors.As(err, &problem) || problem.Code != domain.CodeForbidden || countKind(t, f, kindPayment) != 0 {
					t.Fatalf("stale client grant: %+v, %v", pay, err)
				}
			} else if err != nil || pay.IsProBono || pay.AmountCents != 17500 {
				t.Fatalf("completion must keep server fee and authorized flag: %+v, %v", pay, err)
			}
		})
	}
}

func TestProcessorOtherPaymentsKeepEnteredAmount(t *testing.T) {
	for _, actor := range []string{"staff", "client"} {
		for _, enabled := range []string{"true", "false"} {
			for _, destination := range []string{DestTrust, DestOperating} {
				if actor == "client" && destination == DestOperating {
					continue
				}
				t.Run(actor+"/"+enabled+"/"+destination, func(t *testing.T) {
					f, gateway, client, matter, contact, _ := pmsFixture(t)
					capture := &grantCapture{}
					f.svc.SetProcessors(capture)
					setConsultSettings(t, f, map[string]string{"payments.processor": "alternate-pay", "lawpay.consult_fee_enabled": enabled, "lawpay.consult_fee_cents": "21200", "lawpay.emergency_fee_cents": "65400"})
					p := f.staff
					if actor == "client" {
						p = client
					}
					in := ProcessorInput{ProcessorModuleID: "alternate-pay", ContactID: contact, MatterID: matter, AmountCents: 12300, Destination: destination}
					if destination == DestTrust {
						in.TrustAccountID = f.account
					}
					auth, err := f.svc.InitiateProcessorPayment(f.ctx, p, in)
					if err != nil || auth.AmountCents != in.AmountCents || len(capture.creds) != 1 || gateway.Calls() != 0 {
						t.Fatalf("authorization: %+v %v", auth, err)
					}
					setConsultSettings(t, f, map[string]string{"lawpay.consult_fee_cents": "30000", "lawpay.emergency_fee_cents": "70000"})
					module := domain.Principal{Source: domain.SourceModule, ModuleID: "alternate-pay"}
					pay, err := f.svc.CreateProcessorPayment(f.ctx, module, capture.creds[0], PaymentInput{ContactID: contact, MatterID: matter, AmountCents: auth.AmountCents, Destination: destination, TrustAccountID: in.TrustAccountID, Method: "card", Status: PayCompleted})
					if err != nil || pay.AmountCents != in.AmountCents {
						t.Fatalf("completion: %+v %v", pay, err)
					}
				})
			}
		}
	}
}

func TestOperatingFeeExpectation(t *testing.T) {
	for _, fee := range []string{"standard_consultation", "emergency_consultation", "consult_standard", "consult_emergency"} {
		t.Run(fee, func(t *testing.T) {
			f, g, _, _, _, _ := pmsFixture(t)
			setConsultSettings(t, f, map[string]string{"lawpay.consult_fee_enabled": "true", "lawpay.consult_fee_cents": "19100", "lawpay.emergency_fee_cents": "65400"})
			want := domain.Cents(19100)
			if fee == "emergency_consultation" || fee == "consult_emergency" {
				want = 65400
			}
			if amount, err := f.svc.CheckedOperatingFee(f.ctx, fee, nil); err != nil || amount != want {
				t.Fatalf("omitted expectation: %d %v", amount, err)
			}
			for _, expected := range []domain.Cents{0, -1, want - 100, want + 100} {
				_, err := f.svc.CheckedOperatingFee(f.ctx, fee, &expected)
				var changed *PaymentError
				if !errors.As(err, &changed) || changed.Code != "consult_fee_changed" || changed.HTTPStatus != http.StatusConflict {
					t.Fatalf("expected %d: %v", expected, err)
				}
				raw, _ := json.Marshal(changed.Details)
				if string(raw) != fmt.Sprintf(`{"amount_cents":%d,"enabled":true}`, want) {
					t.Fatal(string(raw))
				}
			}
			amount, err := f.svc.CheckedOperatingFee(f.ctx, fee, &want)
			if err != nil || amount != want {
				t.Fatalf("match: %d %v", amount, err)
			}
			if g.ChargeCalls != 0 || countKind(t, f, kindPayment) != 0 || countKind(t, f, kindOperatingPayment) != 0 {
				t.Fatal("price check charged or wrote a payment")
			}
			// A later setting edit cannot change this checked request's charge.
			setConsultSettings(t, f, map[string]string{"lawpay.consult_fee_cents": "20100", "lawpay.emergency_fee_cents": "70100"})
			tx, err := f.svc.ChargeOperatingAmount(f.ctx, f.staff, fake.CardToken, amount)
			if err != nil || tx.AmountCents != int64(want) || g.ChargeCalls != 1 || g.Charges[0].AmountCents != int64(want) {
				t.Fatalf("charge: %+v %v %+v", tx, err, g.Charges)
			}
		})
	}
}
