package trust

import (
	"encoding/csv"
	"html"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestPGReportPageAccountFilters(t *testing.T) {
	e := newEnv(t)
	other, err := e.svc.CreateAccount(e.ctx, e.admin, AccountInput{Bank: "Synthetic Bank", Name: "Other account", LastFour: "5555"}, "")
	if err != nil {
		t.Fatal(err)
	}
	empty, err := e.svc.CreateAccount(e.ctx, e.admin, AccountInput{Bank: "Synthetic Bank", Name: "Empty account", LastFour: "6666"}, "")
	if err != nil {
		t.Fatal(err)
	}
	e.post(e.staff, e.in(TypeDeposit, 10000))
	in := e.in(TypeDeposit, 20000)
	in.TrustAccountID = other.ID
	e.post(e.staff, in)
	today := e.svc.now().Format("2006-01-02")
	for _, account := range []domain.ID{e.account, other.ID} {
		var zero int64
		if _, err := e.svc.Reconcile(e.ctx, e.attorney, ReconcileInput{TrustAccountID: account, StatementOn: today, StatementBalanceCents: &zero}, ""); err != nil {
			t.Fatal(err)
		}
	}
	srv := e.server(t)
	c := e.as(t, srv, "accountant")
	for _, page := range []struct{ path, report string }{{"balances", "trust-balances"}, {"reconciliation", "reconciliations"}} {
		t.Run(page.path, func(t *testing.T) {
			for _, account := range []string{string(other.ID), string(empty.ID)} {
				q := url.Values{"trust_account_id": {account}}
				code, body, _ := c.do("GET", "/trust/"+page.path+"?"+q.Encode(), nil)
				if code != 200 {
					t.Fatalf("screen: %d %s", code, body)
				}
				if !strings.Contains(string(body), `<option value="`+account+`" selected`) {
					t.Error("form lost the applied account")
				}
				link := regexp.MustCompile(`href="([^"]+)">Download CSV`).FindSubmatch(body)
				if len(link) != 2 {
					t.Fatal("no CSV link")
				}
				u, _ := url.Parse(html.UnescapeString(string(link[1])))
				if u.Path != "/api/v1/reports/"+page.report || u.Query().Get("trust_account_id") != account {
					t.Errorf("export lost account: %s", u)
				}
				code, data, _ := c.do("GET", u.String(), nil)
				if code != 200 {
					t.Fatalf("CSV: %d %s", code, data)
				}
				records, err := csv.NewReader(strings.NewReader(string(data))).ReadAll()
				if err != nil {
					t.Fatal(err)
				}
				want := 1
				if account == string(empty.ID) {
					want = 0
				}
				if len(records)-1 != want || strings.Contains(string(body), ">100.00<") || strings.Contains(string(data), ",100.00") {
					t.Errorf("screen/CSV leaked another account: screen %s CSV %s", body, data)
				}
				if want == 1 && (!strings.Contains(string(body), ">200.00<") || !strings.Contains(string(data), ",200.00")) {
					t.Errorf("screen/CSV lost filtered balance: screen %s CSV %s", body, data)
				}
				tbody := regexp.MustCompile(`(?s)<tbody>(.*?)</tbody>`).FindSubmatch(body)[1]
				if want == 0 {
					if !strings.Contains(string(tbody), "No ") {
						t.Error("empty account still has screen rows")
					}
				} else if len(records) == 2 {
					row := map[string]string{}
					for i, col := range records[0] {
						row[col] = records[1][i]
					}
					expected := []string{row["client"], row["matter"], row["balance"]}
					if page.path == "reconciliation" {
						expected = []string{row["statement_on"], "Other account ****5555", row["statement_balance"], row["ledger_total"], row["client_balances_sum"], row["statement_difference"], row["adjusted_difference"], row["signoff"]}
					}
					var cells []string
					for _, cell := range regexp.MustCompile(`(?s)<td[^>]*>(.*?)</td>`).FindAllSubmatch(tbody, -1) {
						text := regexp.MustCompile(`<[^>]*>`).ReplaceAllString(string(cell[1]), "")
						cells = append(cells, html.UnescapeString(text))
					}
					if !reflect.DeepEqual(cells, expected) {
						t.Errorf("screen cells %v; CSV cells %v", cells, expected)
					}
				}
			}
			anonymous := e.as(t, srv, "nobody")
			for _, path := range []string{"/trust/" + page.path, "/api/v1/reports/" + page.report + "?format=csv"} {
				if code, _, _ := anonymous.do("GET", path, nil); code != http.StatusUnauthorized {
					t.Errorf("anonymous report: %d", code)
				}
			}
		})
	}
}
