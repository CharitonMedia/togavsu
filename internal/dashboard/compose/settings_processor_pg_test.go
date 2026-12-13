package compose

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestUIAdminSettingsKeepsUnofferedProcessor checks that a stored payment
// processor the dropdown no longer offers (its module was disabled or lost
// payments:write) stays selected, so saving another Payments field does not
// switch the firm to built-in LawPay.
func TestUIAdminSettingsKeepsUnofferedProcessor(t *testing.T) {
	e := newEnv(t)
	const proc, fee = "payments.processor", "lawpay.consult_fee_cents"
	// The module that was the processor is gone; nothing reset the setting.
	if err := (db.SettingsStore{DB: e.app.Pool, Dialect: "postgres"}).Put(context.Background(), proc, "gone-proc", time.Now(), domain.ID(e.admin.id)); err != nil {
		t.Fatal(err)
	}
	page := e.admin.must(http.StatusOK, "GET", "/admin?tab=payments", nil).body
	if !strings.Contains(page, `<option value="gone-proc" selected>gone-proc (not enabled)</option>`) {
		t.Fatalf("the stored processor is not drawn as the selected choice: %s", between(page, `name="`+proc+`:value"`, "</select>"))
	}
	v := settingsFormValues(page)
	v.Set(fee+":value", "18000")
	r := e.admin.form("/admin/settings", v)
	if notice := queryParam(r.loc, "notice"); !strings.Contains(notice, "Consultation fee") || strings.Contains(notice, "Payment processor") {
		t.Fatalf("save notice: %q (error %q)", notice, queryParam(r.loc, "error"))
	}
	if got := fmt.Sprint(e.admin.must(http.StatusOK, "GET", "/api/v1/settings/"+proc, nil).json["value"]); got != "gone-proc" {
		t.Fatalf("saving the consultation fee changed the payment processor to %s", got)
	}
}
