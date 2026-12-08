package billing

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"html/template"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/frame"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

var funcs = map[string]any{
	"money": func(c domain.Cents) string { return c.String() },
	"label": StatusLabel,
	"hours": func(e TimeEntry) string { return hours(e.Minutes()) },
	"amount": func(e TimeEntry) string {
		a, _ := timeAmount(e.RateCents, e.Minutes())
		return a.String()
	},
	"cell": cell,
	// rows gives a form n row numbers, 0 to n-1; the template sets n as part of its layout.
	"rows": func(n int) []int {
		out := make([]int, n)
		for i := range out {
			out[i] = i
		}
		return out
	},
	"date":    dateOf,
	"tabs":    func() []billingTab { return billingTabs },
	"on":      billingTab.on,
	"shown":   shownColumns,
	"isMoney": func(col string) bool { return strings.HasSuffix(col, "_cents") },
	"heading": func(col string) string { return strings.ReplaceAll(strings.TrimSuffix(col, "_cents"), "_", " ") },
	"centsCell": func(v any) string {
		if n, ok := v.(int64); ok {
			return domain.Cents(n).String()
		}
		return cell(v)
	},
}

// billingTab is one of the tabs above every billing screen; the sidebar lists only some
// of these screens (no Expenses or Reports).
type billingTab struct{ Path, Label, Under string }

var billingTabs = []billingTab{
	{"/billing/time", "Time Entries", "/billing/time/"}, {"/billing/expenses", "Expenses", "/billing/expenses/"},
	{"/billing", "Billing / Generate", ""}, {"/billing/invoices", "Invoices", "/billing/invoices/"},
	{"/billing/payments", "Payments", "/billing/payments/"}, {"/billing/reports/ar-aging", "Reports", "/billing/reports/"},
}

// on reports whether the screen at path belongs to tab t.
func (t billingTab) on(path string) bool {
	return path == t.Path || (t.Under != "" && strings.HasPrefix(path, t.Under))
}

// shownColumns hides record ids on the report screen; CSV keeps every column.
func shownColumns(cols []string) []string {
	var out []string
	for _, c := range cols {
		if c != "id" && !strings.HasSuffix(c, "_id") {
			out = append(out, c)
		}
	}
	return out
}

// dateOf formats a stored unix-microsecond time as a calendar date. Zero is unset.
func dateOf(micros int64) string {
	if isZero(micros) {
		return ""
	}
	return domain.FromUnixMicro(micros).Format(dateLayout)
}

// page is the data every billing screen renders from.
type page struct {
	Title       string
	Path        string // the screen's path, for the area tabs
	CSRF        string
	Notice      string
	Error       string
	OpenNew     bool // ?new=1: open the page's New panel, as the shell's New menu links
	CanWrite    bool
	CanApprove  bool
	CanTrust    bool
	Today       string
	Worklist    Worklist
	Invoices    []Invoice
	Overdue     []Invoice
	Invoice     Invoice
	Collections Collections
	Clients     map[domain.ID]string
	Payments    []Payment
	History     []historyRow
	Staff       bool
	Time        []TimeEntry
	Timers      []Timer
	Matters     []domain.Matter
	// MatterOptions is Matters as <option> elements, built once per page so a form with
	// several matter pickers does not range over every matter in each (AC-017).
	MatterOptions template.HTML
	MatterNames   map[domain.ID]string
	Activities    []NamedType
	Report        Report
	ReportFilter  ReportFilter
	ReportCSV     string
	Reports       []string
	ReportTitles  map[string]string
	Entry         TimeEntry
	Cost          Expense
	Receipts      []ReceiptFile
	ReceiptsOn    bool
	Expenses      []Expense
	ExpenseTypes  []NamedType
	TypeNames     map[string]string
	Markup        int
	DraftLines    []draftLineRow
	FeeItems      []FeeItem
	Unbilled      []unbilledSource
	InterestOn    bool
}

var reportNames = []string{"unbilled-time", "time-by-user", "ar-aging", "payments-received", "write-offs"}

var reportTitles = map[string]string{"unbilled-time": "Unbilled time", "time-by-user": "Time by user", "ar-aging": "AR aging",
	"payments-received": "Payments received", "write-offs": "Write-offs"}

func (h *Handler) pageRoutes(mux *http.ServeMux) {
	screen := func(pattern string, fn func(http.ResponseWriter, *http.Request, domain.Principal, *page) (string, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			p, err := h.principal(r)
			if err != nil {
				writeErr(w, err)
				return
			}
			if h.Templates == nil {
				http.NotFound(w, r)
				return
			}
			pg := h.basePage(w, r, p)
			name, err := fn(w, r, p, pg)
			if err != nil {
				writeErr(w, err)
				return
			}
			if pg.MatterOptions == "" && len(pg.Matters) > 0 {
				var sel domain.ID
				switch {
				case pg.Entry.ID != "":
					sel = pg.Entry.MatterID
				case pg.Cost.ID != "":
					sel = pg.Cost.MatterID
				}
				pg.MatterOptions = matterOptions(pg.Matters, sel)
			}
			var buf bytes.Buffer
			if err := h.Templates.ExecuteTemplate(&buf, name, pg); err != nil {
				http.Error(w, "This page didn't load because of a server error. Reload it; if it still fails, tell your admin.", http.StatusInternalServerError)
				return
			}
			frame.Write(w, r, frame.Page{Title: pg.Title, Area: "billing", Body: template.HTML(buf.String()), Notice: pg.Notice, Error: pg.Error})
		})
	}
	post := func(pattern string, fn func(*http.Request, domain.Principal) (string, string, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			// These are browser forms; keep refusals readable while preserving their
			// status. The shell may need the same rejected principal, so use Bare.
			fail := func(err error) {
				var api *domain.APIError
				if !asAPI(err, &api) {
					writeErr(w, err)
					return
				}
				message := api.Message
				if api.Code == "csrf_required" || api.Message == "csrf" {
					message = "Togavsu couldn't verify this form. Reload the page and submit it again."
				}
				frame.Bare(w, frame.Page{Title: "Form not submitted", Area: "billing", Status: api.HTTPStatus(), Error: message})
			}
			defer func() {
				if r.MultipartForm != nil {
					_ = r.MultipartForm.RemoveAll()
				}
			}()
			p, err := h.principal(r)
			if err != nil {
				fail(err)
				return
			}
			if err := h.parseForm(w, r); err != nil {
				fail(err)
				return
			}
			if err := checkCSRF(r); err != nil {
				fail(err)
				return
			}
			back, notice, err := fn(r, p)
			v := url.Values{}
			if err != nil {
				var api *domain.APIError
				if !asAPI(err, &api) {
					writeErr(w, err)
					return
				}
				v.Set("error", api.Message)
			} else if notice != "" {
				v.Set("notice", notice)
			}
			if len(v) > 0 {
				back += "?" + v.Encode()
			}
			http.Redirect(w, r, back, http.StatusSeeOther)
		})
	}
	screen("GET /billing", h.worklistPage)
	screen("GET /billing/invoices", h.invoicesPage)
	screen("GET /billing/invoices/{invoice_id}", h.invoicePage)
	screen("GET /billing/time", h.timePage)
	screen("GET /billing/time/{time_entry_id}", h.timeEntryPage)
	screen("GET /billing/expenses", h.expensesPage)
	screen("GET /billing/expenses/{expense_id}", h.expensePage)
	screen("GET /billing/payments", h.paymentsPage)
	screen("GET /billing/reports/{report}", h.reportPage)
	mux.HandleFunc("GET /billing/invoices/{invoice_id}/pdf", func(w http.ResponseWriter, r *http.Request) {
		p, err := h.principal(r)
		if err != nil {
			writeErr(w, err)
			return
		}
		h.pdf(w, r, p)
	})
	post("POST /billing/flat-fees/{matter_id}/apply", func(r *http.Request, p domain.Principal) (string, string, error) {
		amount, err := formCents(r, "amount")
		if err != nil {
			return "/billing", "", err
		}
		_, inv, err := h.Svc.ApplyFlatFee(r.Context(), p, domain.ID(r.PathValue("matter_id")), domain.ID(r.FormValue("client_id")), domain.ID(r.FormValue("trust_account_id")), amount)
		if err != nil {
			return "/billing", "", err
		}
		return "/billing", "Flat fee moved from trust to operating for invoice " + inv.Number + ". It now shows Collected.", nil
	})
	post("POST /billing/generate", func(r *http.Request, p domain.Principal) (string, string, error) {
		var ids []domain.ID
		for _, v := range r.Form["matter_id"] {
			ids = append(ids, domain.ID(v))
		}
		if one := r.FormValue("one"); one != "" {
			ids = []domain.ID{domain.ID(one)}
		}
		if len(ids) == 0 {
			return "/billing", "", domain.Invalid("matter_id", "Tick at least one matter.")
		}
		invs, err := h.Svc.DraftInvoices(r.Context(), p, DraftRequest{MatterIDs: ids})
		if err != nil {
			return "/billing", "", err
		}
		if onlyOne(len(invs)) {
			return "/billing/invoices/" + string(invs[0].ID), "Draft invoice " + invs[0].Number + " created.", nil
		}
		return "/billing/invoices", strconv.Itoa(len(invs)) + " draft invoices created.", nil
	})
	post("POST /billing/invoices/{invoice_id}/{action}", h.invoiceAction)
	h.recordRoutes(post)
	post("POST /billing/time", func(r *http.Request, p domain.Principal) (string, string, error) {
		matter, act := domain.ID(r.FormValue("matter_id")), domain.ID(r.FormValue("activity_type_id"))
		date, desc := r.FormValue("worked_on"), r.FormValue("description")
		minutes, err := strconv.Atoi(r.FormValue("minutes"))
		if err != nil || !positive(int64(minutes)) {
			return "/billing/time", "", domain.Invalid("minutes", "Enter the minutes worked as a whole number above zero.")
		}
		inc := incrementsFor(int64(minutes)*60, h.Svc.incrementMinutes(r.Context()))
		billable := r.FormValue("billable") != ""
		_, err = h.Svc.CreateTime(r.Context(), p, TimeInput{MatterID: &matter, WorkedOn: &date, Increments: &inc, Description: &desc, ActivityTypeID: &act, Billable: &billable})
		return "/billing/time", "Time logged.", err
	})
	post("POST /billing/time/{time_entry_id}/review", func(r *http.Request, p domain.Principal) (string, string, error) {
		desc, act := r.FormValue("description"), domain.ID(r.FormValue("activity_type_id"))
		if strings.TrimSpace(desc) == "" {
			return "/billing/time", "", domain.Invalid("description", "Describe the work before you save this timer entry.")
		}
		_, err := h.Svc.UpdateTime(r.Context(), p, domain.ID(r.PathValue("time_entry_id")), TimeInput{Description: &desc, ActivityTypeID: &act})
		return "/billing/time", "Time entry saved.", err
	})
	post("POST /billing/timers", func(r *http.Request, p domain.Principal) (string, string, error) {
		_, _, err := h.Svc.StartTimer(r.Context(), p, domain.ID(r.FormValue("matter_id")))
		return "/billing/time", "Timer started.", err
	})
	post("POST /billing/timers/{timer_id}/{action}", func(r *http.Request, p domain.Principal) (string, string, error) {
		id := domain.ID(r.PathValue("timer_id"))
		var err error
		switch r.PathValue("action") {
		case "pause":
			_, err = h.Svc.PauseTimer(r.Context(), p, id)
		case "resume":
			_, err = h.Svc.ResumeTimer(r.Context(), p, id)
		case "stop":
			_, _, err = h.Svc.StopTimer(r.Context(), p, id)
			return "/billing/time", "Timer stopped. Fill in its time entry under Review timer entry.", err
		default:
			return "/billing/time", "", domain.NotFound("action")
		}
		return "/billing/time", "Timer updated.", err
	})
}

func asAPI(err error, out **domain.APIError) bool {
	return errors.As(err, out)
}

func formCents(r *http.Request, field string) (domain.Cents, error) {
	c, err := domain.ParseCents(strings.ReplaceAll(r.FormValue(field), ",", ""))
	if err != nil {
		return 0, domain.Invalid(field, "Enter an amount such as 1500.00.")
	}
	return c, nil
}

func (h *Handler) basePage(w http.ResponseWriter, r *http.Request, p domain.Principal) *page {
	ctx := r.Context()
	can := func(res domain.Resource, act domain.Action) bool {
		d, err := h.Svc.gate.Decide(ctx, p, domain.ResourceRef{Resource: res, Action: act})
		return err == nil && d.Allow
	}
	return &page{
		Path: r.URL.Path, CSRF: csrf(w, r), Notice: r.URL.Query().Get("notice"), Error: r.URL.Query().Get("error"), OpenNew: r.URL.Query().Has("new"),
		CanWrite: can(domain.ResInvoice, domain.ActionWrite), CanApprove: can(domain.ResInvoice, domain.ActionApproveInvoice),
		CanTrust: can(domain.ResTrust, domain.ActionTrustWithdraw), Today: h.Svc.today(ctx), Reports: reportNames, ReportTitles: reportTitles,
		Clients: map[domain.ID]string{}, MatterNames: map[domain.ID]string{}, TypeNames: map[string]string{},
	}
}

func csrf(w http.ResponseWriter, r *http.Request) string {
	var b [32]byte // a 256-bit token, the size practice issues
	if c, err := r.Cookie(practice.CSRFCookie); err == nil && len(c.Value) >= len(b) {
		return c.Value
	}
	_, _ = rand.Read(b[:])
	token := hex.EncodeToString(b[:])
	http.SetCookie(w, &http.Cookie{Name: practice.CSRFCookie, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")})
	return token
}

// parseForm reads a screen form. A multipart form (the expense receipt upload) is capped at
// files.max_upload_bytes plus a little for the other fields; parts past 1 MiB spool to disk.
// The demo build caps it at demo.MaxUploadBytes whatever the setting says.
func (h *Handler) parseForm(w http.ResponseWriter, r *http.Request) error {
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt == "multipart/form-data" {
		max := int64(h.Svc.settingInt(r.Context(), "files.max_upload_bytes"))
		if demo.Enabled && (!positive(max) || max > demo.MaxUploadBytes) {
			max = demo.MaxUploadBytes
		}
		if positive(max) {
			r.Body = http.MaxBytesReader(w, r.Body, max+multipartSlack)
		}
		if err := r.ParseMultipartForm(multipartSlack); err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				return domain.Invalid("receipt", "The file is larger than the upload limit. Pick a smaller file.")
			}
			return domain.Invalid("form", "Togavsu couldn't read the form. Reload the page and try again.")
		}
		return nil
	}
	if err := r.ParseForm(); err != nil {
		return domain.Invalid("form", "Togavsu couldn't read the form. Reload the page and try again.")
	}
	return nil
}

// multipartSlack is the room a multipart form gets beyond the file itself.
const multipartSlack = 1 << 20

func checkCSRF(r *http.Request) error {
	c, err := r.Cookie(practice.CSRFCookie)
	if err != nil || c.Value == "" || c.Value != r.FormValue("csrf") {
		return domain.Forbidden("csrf")
	}
	return nil
}

func (h *Handler) names(r *http.Request, pg *page, matters ...domain.ID) {
	for _, id := range matters {
		if _, ok := pg.MatterNames[id]; ok {
			continue
		}
		if m, err := h.Svc.d.Practice.Matter(r.Context(), id); err == nil {
			pg.MatterNames[id] = m.Number + " " + m.Name
		}
	}
}

func (h *Handler) worklistPage(_ http.ResponseWriter, r *http.Request, p domain.Principal, pg *page) (string, error) {
	wl, err := h.Svc.Worklist(r.Context(), p)
	if err != nil {
		return "", err
	}
	pg.Title, pg.Worklist = "Billing / Generate", wl
	return "worklist.html", nil
}

func (h *Handler) invoicesPage(_ http.ResponseWriter, r *http.Request, p domain.Principal, pg *page) (string, error) {
	// The screen shows the newest invoices and the oldest overdue ones, a page each, as
	// the time screen does; the API and CSV export page through all of them.
	n := h.Svc.settingInt(r.Context(), "api.page_size")
	invs, err := h.Svc.Invoices(r.Context(), p, InvoiceFilter{Status: q(r, "status"), MatterID: domain.ID(q(r, "matter_id")), Heads: true, Newest: true, Max: n})
	if err != nil {
		return "", err
	}
	over, err := h.Svc.overdue(r.Context(), p, n)
	if err != nil {
		return "", err
	}
	pg.Title, pg.Invoices, pg.Overdue = "Invoices", invs, over
	return "invoices.html", nil
}

func (h *Handler) invoicePage(_ http.ResponseWriter, r *http.Request, p domain.Principal, pg *page) (string, error) {
	ctx := r.Context()
	inv, err := h.Svc.Invoice(ctx, p, domain.ID(r.PathValue("invoice_id")))
	if err != nil {
		return "", err
	}
	if ClientOnly(p) {
		// A client sees the allowlisted invoice only: no reasons, notes, payments or history.
		pg.Title, pg.Invoice = "Invoice "+inv.Number, ClientInvoice(inv)
		return "invoice.html", nil
	}
	pg.Title, pg.Invoice, pg.Staff = "Invoice "+inv.Number, inv, true
	if pg.Collections, err = h.Svc.CollectionsFor(ctx, p, inv); err != nil {
		return "", err
	}
	for _, c := range h.Svc.clientParties(inv.MatterID) {
		pg.Clients[c] = h.Svc.clientName(ctx, c)
	}
	if pays, err := h.Svc.Payments(ctx, p, PaymentFilter{InvoiceID: inv.ID}); err == nil {
		pg.Payments = pays
	}
	if pg.History, err = h.historyRows(ctx, p, "invoice", inv.ID); err != nil {
		return "", err
	}
	if inv.Status == StatusDraft && pg.CanWrite {
		if err := h.draftData(ctx, p, inv, pg); err != nil {
			return "", err
		}
	}
	pg.InterestOn = h.Svc.setting(ctx, "billing.late_interest_enabled") == "true"
	return "invoice.html", nil
}

func (h *Handler) timePage(_ http.ResponseWriter, r *http.Request, p domain.Principal, pg *page) (string, error) {
	ctx := r.Context()
	n := h.Svc.settingInt(ctx, "api.page_size")
	rows, err := h.Svc.TimeEntries(ctx, p, TimeFilter{MatterID: domain.ID(q(r, "matter_id")), Newest: true, Max: n})
	if err != nil {
		return "", err
	}
	pg.Title, pg.Time = "Time Entries", rows
	if timers, err := h.Svc.Timers(ctx, p); err == nil {
		pg.Timers = timers
	}
	if acts, err := h.Svc.Types(ctx, p, false, boolPtr(true)); err == nil {
		pg.Activities = acts
	}
	pg.Matters = h.writableMatters(ctx, p, domain.ResTime)
	for _, e := range rows {
		h.names(r, pg, e.MatterID)
	}
	for _, t := range pg.Timers {
		h.names(r, pg, t.MatterID)
	}
	return "time.html", nil
}

func boolPtr(b bool) *bool { return &b }

// matterOptions writes one <option> per matter, number and name as the label, selecting
// the matter selected.
func matterOptions(list []domain.Matter, selected domain.ID) template.HTML {
	var b strings.Builder
	b.Grow(len(list) * 96)
	for _, m := range list {
		b.WriteString(`<option value="`)
		b.WriteString(html.EscapeString(string(m.ID)))
		if m.ID == selected {
			b.WriteString(`" selected>`)
		} else {
			b.WriteString(`">`)
		}
		b.WriteString(html.EscapeString(m.Number + " " + m.Name))
		b.WriteString(`</option>`)
	}
	return template.HTML(b.String())
}

func (h *Handler) paymentsPage(_ http.ResponseWriter, r *http.Request, p domain.Principal, pg *page) (string, error) {
	pays, err := h.Svc.Payments(r.Context(), p, PaymentFilter{})
	if err != nil {
		return "", err
	}
	sort.SliceStable(pays, func(i, j int) bool { return pays[i].ID > pays[j].ID })
	pg.Title, pg.Payments = "Payments", pays
	for _, pay := range pays {
		h.names(r, pg, pay.MatterID)
	}
	return "payments.html", nil
}

func (h *Handler) reportPage(_ http.ResponseWriter, r *http.Request, p domain.Principal, pg *page) (string, error) {
	f := reportFilterOf(r)
	if r.PathValue("report") == "ar-aging" && f.AsOf == "" {
		f.AsOf = h.Svc.today(r.Context())
	}
	var rep Report
	var err error
	switch r.PathValue("report") {
	case "unbilled-time":
		rep, err = h.Svc.unbilledPage(r.Context(), p, f, h.Svc.settingInt(r.Context(), "api.page_size"))
	case "time-by-user":
		rep, err = h.Svc.TimeByUserReport(r.Context(), p, f)
	case "ar-aging":
		rep, err = h.Svc.ARAgingReport(r.Context(), p, f)
	case "payments-received":
		rep, err = h.Svc.PaymentsReport(r.Context(), p, f)
	case "write-offs":
		rep, err = h.Svc.WriteOffsReport(r.Context(), p, f)
	default:
		return "", domain.NotFound("report")
	}
	if err != nil {
		return "", err
	}
	// The screen shows the first page of rows, as the invoices and time screens do; the
	// API and the CSV export carry every row.
	n := h.Svc.settingInt(r.Context(), "api.page_size")
	total := len(rep.Rows)
	if rep.total > total {
		total = rep.total
	}
	if positive(int64(n)) && total > n {
		if pg.Notice == "" {
			pg.Notice = fmt.Sprintf("Showing the first %d of %d rows. Export CSV for every row.", n, total)
		}
		if len(rep.Rows) > n {
			rep.Rows = rep.Rows[:n]
		}
	}
	pg.Title, pg.Report = reportTitles[rep.Report], rep
	pg.ReportFilter = f
	query := url.Values{"format": {"csv"}}
	for k, v := range map[string]string{"from_date": f.FromDate, "to_date": f.ToDate, "as_of": f.AsOf,
		"matter_id": string(f.MatterID), "user_id": string(f.UserID)} {
		if v != "" {
			query.Set(k, v)
		}
	}
	pg.ReportCSV = "/api/v1/reports/" + rep.Report + "?" + query.Encode()
	return "report.html", nil
}

func (h *Handler) invoiceAction(r *http.Request, p domain.Principal) (string, string, error) {
	ctx := r.Context()
	id := domain.ID(r.PathValue("invoice_id"))
	back := "/billing/invoices/" + string(id)
	switch r.PathValue("action") {
	case "approve":
		_, err := h.Svc.ApproveInvoice(ctx, p, id)
		return back, "Invoice approved. Send it by email or mark it sent.", err
	case "send":
		inv, err := h.Svc.SendInvoice(ctx, p, id, r.FormValue("deliver"))
		if err == nil && r.FormValue("deliver") == "email" {
			return back, "Sent to " + strings.Join(inv.SentTo, ", ") + ".", nil
		}
		return back, "Marked sent. Download the PDF to deliver it.", err
	case "void":
		_, err := h.Svc.VoidInvoice(ctx, p, id, r.FormValue("reason"))
		return back, "Voided. Its time and expenses are unbilled again.", err
	case "write-off":
		amount, err := formCents(r, "amount")
		if err != nil {
			return back, "", err
		}
		_, err = h.Svc.WriteOff(ctx, p, id, amount, r.FormValue("reason"))
		return back, "Written off.", err
	case "interest":
		_, err := h.Svc.ApplyLateInterest(ctx, p, id)
		return back, "Late interest updated.", err
	case "apply-trust":
		amount, err := formCents(r, "amount")
		if err != nil {
			return back, "", err
		}
		client, acct, _ := strings.Cut(r.FormValue("funds"), "|")
		_, _, err = h.Svc.ApplyTrust(ctx, p, id, domain.ID(client), domain.ID(acct), amount)
		return back, "Trust funds applied to this invoice.", err
	case "payment":
		amount, err := formCents(r, "amount")
		if err != nil {
			return back, "", err
		}
		inv, err := h.Svc.Invoice(ctx, p, id)
		if err != nil {
			return back, "", err
		}
		_, err = h.Svc.CreatePayment(ctx, p, PaymentInput{ContactID: domain.ID(r.FormValue("contact_id")), MatterID: inv.MatterID, AmountCents: amount,
			Destination: DestOperating, Method: r.FormValue("method"), ReferenceNumber: r.FormValue("reference_number"), InvoiceID: id,
			ReceivedOn: r.FormValue("received_on")})
		return back, "Outside payment recorded.", err
	case "replenish":
		amount, err := formCents(r, "amount")
		if err != nil {
			return back, "", err
		}
		_, err = h.Svc.RequestReplenishment(ctx, p, id, domain.ID(r.FormValue("client_id")), amount, r.FormValue("message"))
		return back, "Replenishment requested.", err
	case "notes":
		msg, notes := r.FormValue("client_message"), r.FormValue("internal_notes")
		dispute, disputeNotes := r.FormValue("dispute_status"), r.FormValue("dispute_notes")
		_, err := h.Svc.UpdateInvoice(ctx, p, id, InvoicePatch{ClientMessage: &msg, InternalNotes: &notes, DisputeStatus: &dispute, DisputeNotes: &disputeNotes})
		return back, "Messages, notes, and dispute status saved.", err
	case "draft":
		in, err := draftEdit(r)
		if err != nil {
			return back, "", err
		}
		_, err = h.Svc.EditDraft(ctx, p, id, in)
		return back, "Draft saved. Approve it before you send it.", err
	}
	return back, "", domain.NotFound("action")
}
