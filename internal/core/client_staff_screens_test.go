package core

import "testing"

func TestClientStaffScreenPath(t *testing.T) {
	staff := []string{
		"/practice/matters",
		"/practice/matters/m1",
		"/practice/areas",
		"/practice/contacts/new",
		"/practice/contacts",
		"/billing",
		"/billing/invoices",
		"/billing/time",
		"/billing/plans/p1",
		"/calendar",
		"/trust/ledger",
		"/pasu/notices/n1",
		"/files/admin/storage",
		"/modules/matter-clock/tabs/unfiled",
		"/modules/email/tabs/unfiled",
		"/admin",
		"/admin/settings",
		"/matters/m1/pleadings/new",
		"/doc-tender",
	}
	for _, path := range staff {
		if !clientStaffScreenPath(path) {
			t.Errorf("%s should be a staff screen", path)
		}
	}
	open := []string{
		"/portal",
		"/portal/security",
		"/portal/plans/p1",
		"/m/matter-clock/tab",
		"/api/v1/matters",
		"/api/v1/invoices/inv1",
		"/practice/static/practice.css",
		"/practice/matters/m1/files",
		"/billing/invoices/inv1",
		"/billing/invoices/inv1/pdf",
		"/files/f1",
		"/files/f1/edit",
		"/files/static/files.js",
		"/modules/navigation-phone/navigate",
		"/login",
		"/healthz",
	}
	for _, path := range open {
		if clientStaffScreenPath(path) {
			t.Errorf("%s should stay open to a client", path)
		}
	}
	if clientStaffScreenPath("/pasu/notices") {
		t.Error("/pasu/notices should keep the archive handler's 403")
	}
}
