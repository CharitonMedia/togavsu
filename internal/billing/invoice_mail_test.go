package billing

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A routing mailer may discover unset SMTP only after its module declines mail.
// That typed error is wrapped by SendInvoice; the staff handler must still redirect.
func TestInvoiceEmailConfigurationErrorAfterRouting(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	m, _ := f.matter("Routed invoice", "hourly", 0, 0)
	f.logTime(f.attorney, m.ID, "2026-06-01", 10, nil)
	drafts, err := f.svc.DraftInvoices(f.ctx, f.staff, DraftRequest{MatterID: m.ID})
	if err != nil {
		t.Fatal(err)
	}
	id := drafts[0].ID
	if _, err := f.svc.ApproveInvoice(f.ctx, f.attorney, id); err != nil {
		t.Fatal(err)
	}
	path := "/billing/invoices/" + string(id)
	f.mail.fail = domain.MailNotConfigured()
	code, loc := a.form(f.attorney, path+"/send", url.Values{"deliver": {"email"}}, true)
	if code != http.StatusSeeOther || !strings.HasPrefix(loc, path+"?") {
		t.Fatalf("routed missing mail: %d %s", code, loc)
	}
	if code, body := a.page(f.attorney, loc); code != http.StatusOK || !strings.Contains(body, "An administrator can set it up under Settings.") {
		t.Fatalf("message: %d %s", code, body)
	}
	inv, err := f.svc.Invoice(f.ctx, f.attorney, id)
	if err != nil || inv.Status != StatusDraft || inv.SentAt != 0 || len(inv.SentTo) != 0 {
		t.Fatalf("failed email left delivery fields: %+v %v", inv, err)
	}
	f.mail.fail = nil
	code, loc = a.form(f.attorney, path+"/send", url.Values{"deliver": {"email"}}, true)
	if code != http.StatusSeeOther || !strings.Contains(loc, "notice=") {
		t.Fatalf("configured send: %d %s", code, loc)
	}
	if len(f.mail.sent) != 1 {
		t.Fatalf("sent %d messages", len(f.mail.sent))
	}
}
