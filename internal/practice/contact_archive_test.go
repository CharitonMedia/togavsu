package practice

import (
	"context"
	"strings"
	"testing"
)

func TestContactArchiveFilter(t *testing.T) {
	f := newContactFixture(t)
	ctx := context.Background()
	active, err := f.svc.CreateContact(ctx, f.attorney, ContactInput{Kind: KindPerson, GivenName: "Active", FamilyName: "Redwood"})
	if err != nil {
		t.Fatal(err)
	}
	old, err := f.svc.CreateContact(ctx, f.attorney, ContactInput{Kind: KindOrganization, FullName: "Redwood Holdings"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.svc.ArchiveContact(ctx, f.attorney, old.ID); err != nil {
		t.Fatal(err)
	}
	for _, filter := range []string{"", "archived=false", "archived=true"} {
		archived := filter == "archived=true"
		for _, q := range []string{"", "q=redwood&"} {
			path := "/api/v1/contacts?" + q + filter
			status, body := getAPI(t, f.svc, f.attorney, path)
			if status != 200 || strings.Contains(body, string(old.ID)) != archived || strings.Contains(body, string(active.ID)) == archived {
				t.Errorf("%s returned wrong contacts (%d)", path, status)
			}
		}
		html, _ := getHTMLWithCSRF(t, f.svc, f.attorney, "/practice/contacts?"+filter)
		if strings.Contains(html, old.FullName) != archived || strings.Contains(html, active.FullName) == archived {
			t.Errorf("wrong page for %q", filter)
		}
	}
	if code, _ := getAPI(t, f.svc, f.attorney, "/api/v1/contacts?archived=invalid"); code != 400 {
		t.Errorf("invalid filter got %d", code)
	}
	if code, _ := getAPI(t, f.svc, f.attorney, "/api/v1/contacts/"+string(old.ID)); code != 200 {
		t.Errorf("archived detail got %d", code)
	}
}
