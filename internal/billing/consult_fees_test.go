package billing

import (
	"errors"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestConsultFeesAcrossMethods(t *testing.T) {
	f, _, _, matter, contact, _ := pmsFixture(t)
	for _, method := range []string{"cash", "check", "card"} {
		for _, state := range []string{"off", "unset", "set"} {
			t.Run(method+"/"+state, func(t *testing.T) {
				reg := f.svc.d.Settings
				enabled, fee := "true", "15000"
				if state == "off" {
					enabled = "false"
				}
				if state == "unset" {
					fee = ""
				}
				for k, v := range map[string]string{"lawpay.consult_fee_enabled": enabled, "lawpay.consult_fee_cents": fee} {
					if _, err := reg.Set(f.ctx, k, v, f.admin); err != nil {
						t.Fatal(err)
					}
				}
				pay, err := f.svc.CreatePayment(f.ctx, f.staff, PaymentInput{ContactID: contact, MatterID: matter, AmountCents: 1, Destination: DestOperating, Method: method, FeeType: "standard_consultation"})
				if state == "set" {
					if err != nil || pay.AmountCents != domain.Cents(15000) {
						t.Fatal(pay, err)
					}
					return
				}
				var problem *PaymentError
				want := "consult_fee_off"
				if state == "unset" {
					want = "consult_fee_unset"
				}
				if !errors.As(err, &problem) || problem.Code != want {
					t.Fatal(err)
				}
			})
		}
	}
}
