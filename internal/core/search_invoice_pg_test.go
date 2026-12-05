package core

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

func TestInvoiceSearchOpensEachInvoice(t *testing.T) {
	f := newFin(t)
	matter, _ := f.matter("Search invoices", "invoice-search@example.test", nil)
	numbers := map[string]string{}
	for i := 0; i < 2; i++ {
		f.timeEntry(matter, 2, 12000)
		inv := items(t, f.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": matter}))[0]
		id := inv["id"].(string)
		numbers[id] = inv["number"].(string)
		f.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+id+"/approve", nil)
		f.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+id+"/send", map[string]any{"deliver": "file"})
	}
	for _, tc := range []struct {
		c    *client
		role domain.Role
	}{{f.staff, domain.RoleStaff}, {f.acct, domain.RoleAccountant}} {
		who := tc.c.must(http.StatusOK, "GET", "/api/v1/me", nil)
		p := domain.Principal{UserID: domain.ID(str(t, who.json, "id")), Roles: []domain.Role{tc.role}, Source: domain.SourceUI}
		seen := map[string]bool{}
		for id, number := range numbers {
			result, err := f.app.Practice.Search(context.Background(), p, number, practice.ScopeInvoices)
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Groups) != 1 || len(result.Groups[0].Hits) != 1 {
				t.Fatalf("search %s: %+v", number, result)
			}
			hit := result.Groups[0].Hits[0]
			want := "/billing/invoices/" + id
			if hit.TargetPath != want || seen[hit.TargetPath] {
				t.Errorf("%s target %q, want distinct %q", number, hit.TargetPath, want)
			}
			seen[hit.TargetPath] = true
			page := tc.c.must(http.StatusOK, "GET", hit.TargetPath, nil)
			if !strings.Contains(page.body, number) {
				t.Errorf("target page missing invoice %s", number)
			}
		}
	}
	// A wall removes the same hits for this staff viewer, including All.
	f.admin.must(http.StatusOK, "PUT", "/api/v1/matters/"+matter+"/wall", map[string]any{"user_ids": []string{f.attyID}})
	for _, scope := range []string{"invoices", "all"} {
		for _, number := range numbers {
			r := f.staff.must(http.StatusOK, "GET", "/api/v1/search?q="+number+"&scope="+scope, nil)
			if strings.Contains(r.body, number) && strings.Contains(r.body, `"record_type":"invoice"`) {
				t.Errorf("wall leaked invoice: %s", r.body)
			}
		}
	}
}
