package billing

import (
	"encoding/csv"
	"html"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestReportScreenCSVFilters(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	m, client := f.matter("Report filters", "hourly", 0, 0)
	f.logTime(f.staff, m.ID, "2026-06-02", 10, nil)
	inv := f.sent(m.ID)
	f.logTime(f.staff, m.ID, "2026-06-10", 5, nil)
	f.logTime(f.staff2, m.ID, "2002-06-10", 5, nil)
	if _, err := f.svc.CreatePayment(f.ctx, f.staff, PaymentInput{ContactID: client, MatterID: m.ID, InvoiceID: inv.ID,
		AmountCents: 100, Destination: DestOperating, Method: "check"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.WriteOff(f.ctx, f.attorney, inv.ID, 200, "Synthetic report write-off"); err != nil {
		t.Fatal(err)
	}
	f.now = time.Date(2026, 8, 20, 12, 0, 0, 0, time.UTC)
	for _, name := range reportNames {
		t.Run(name, func(t *testing.T) {
			for _, empty := range []bool{false, true} {
				q := url.Values{"from_date": {"2026-06-01"}, "to_date": {"2026-06-30"}, "matter_id": {string(m.ID)}}
				if name == "ar-aging" {
					q = url.Values{"as_of": {"2026-07-31"}, "matter_id": {string(m.ID)}}
				}
				if empty {
					if name == "ar-aging" {
						q.Set("as_of", "2001-01-31")
					} else {
						q.Set("from_date", "2001-01-01")
						q.Set("to_date", "2001-01-31")
					}
				}
				if name == "unbilled-time" || name == "time-by-user" {
					q.Set("user_id", string(f.staff.UserID))
				}
				q.Set("ignored", "must-not-reach-export")
				code, body := a.page(f.accountant, "/billing/reports/"+name+"?"+q.Encode())
				if code != 200 {
					t.Fatalf("screen: %d %s", code, body)
				}
				q.Del("ignored")
				for k, vs := range q {
					if !strings.Contains(body, `name="`+k+`" value="`+vs[0]+`"`) {
						t.Errorf("form lost %s=%s", k, vs[0])
					}
				}
				link := regexp.MustCompile(`href="([^"]+)">Export CSV`).FindStringSubmatch(body)
				if len(link) != 2 {
					t.Fatal("no CSV link")
				}
				u, err := url.Parse(html.UnescapeString(link[1]))
				if err != nil {
					t.Fatal(err)
				}
				q.Set("format", "csv")
				if !reflect.DeepEqual(u.Query(), q) {
					t.Errorf("CSV query %v; want %v", u.Query(), q)
				}
				code, data, _ := a.do(f.accountant, "GET", u.String(), nil)
				if code != 200 {
					t.Fatalf("CSV: %d %s", code, data)
				}
				records, err := csv.NewReader(strings.NewReader(string(data))).ReadAll()
				if err != nil {
					t.Fatal(err)
				}
				wantRows := 1
				if empty {
					wantRows = 0
				}
				if len(records)-1 != wantRows {
					t.Errorf("CSV rows=%d; want %d", len(records)-1, wantRows)
				}
				if empty {
					if !strings.Contains(body, "No rows.") {
						t.Error("screen did not filter out rows")
					}
					continue
				}
				var want [][]string
				for _, rec := range records[1:] {
					var cells []string
					for i, col := range records[0] {
						if name == "ar-aging" && col == "days_past_due" && rec[i] != "16" {
							t.Errorf("days past due=%s; want 16", rec[i])
						}
						if col == "id" || strings.HasSuffix(col, "_id") {
							continue
						}
						v := rec[i]
						if strings.HasSuffix(col, "_cents") {
							n, err := strconv.ParseInt(v, 10, 64)
							if err != nil {
								t.Fatal(err)
							}
							v = domain.Cents(n).String()
						}
						cells = append(cells, v)
					}
					want = append(want, cells)
				}
				var got [][]string
				tbody := regexp.MustCompile(`(?s)<tbody>(.*?)</tbody>`).FindStringSubmatch(body)[1]
				for _, row := range regexp.MustCompile(`(?s)<tr>(.*?)</tr>`).FindAllStringSubmatch(tbody, -1) {
					var cells []string
					for _, cell := range regexp.MustCompile(`<td[^>]*>(.*?)</td>`).FindAllStringSubmatch(row[1], -1) {
						cells = append(cells, html.UnescapeString(cell[1]))
					}
					got = append(got, cells)
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("screen rows %v; CSV rows %v", got, want)
				}
			}
			for _, query := range []string{"from_date=bad", "as_of=bad", "from_date=2026-06-30&to_date=2026-06-01"} {
				for _, path := range []string{"/billing/reports/", "/api/v1/reports/"} {
					code, body := a.page(f.accountant, path+name+"?format=csv&"+query)
					if code != 400 {
						t.Errorf("invalid filter %s: %d %s", path+name, code, body)
					}
				}
			}
		})
	}
	// A default AR screen must pin its effective date in the form and export as well.
	_, body := a.page(f.accountant, "/billing/reports/ar-aging")
	if !strings.Contains(body, `name="as_of" value="2026-08-20"`) || !strings.Contains(body, "as_of=2026-08-20") {
		t.Fatalf("default AR date not retained: %s", body)
	}
}
