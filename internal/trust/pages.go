package trust

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/frame"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// csrfCookie is the practice double-submit cookie; the core checks the form field.
const csrfCookie = "togavsu_practice_csrf"

// trustTabs are the tabs above every trust screen; the sidebar lists only the ledger,
// balances and replenishment.
var trustTabs = []struct{ Path, Label string }{
	{"/trust/ledger", "Ledger"}, {"/trust/balances", "Balances"}, {"/trust/replenishment", "Replenishment"},
	{"/trust/flags", "Flags"}, {"/trust/reconciliation", "Reconciliation"}, {"/trust/bank", "Bank statements"}, {"/trust/notifications", "Trust notifications"},
}

var funcs = template.FuncMap{
	"tabs":    func() []struct{ Path, Label string } { return trustTabs },
	"on":      func(path, tab string) bool { return path == tab || strings.HasPrefix(path, tab+"/") },
	"money":   func(c int64) string { return domain.Cents(c).String() },
	"rawdiff": func(a, b int64) int64 { return a - b },
	"date":    dateIn,
	"dateTime": func(t time.Time, loc *time.Location) string {
		return t.In(zoneOr(loc)).Format("2006-01-02 15:04:05 MST")
	},
	"methods":   func() []string { return []string{"check", "ach", "card", "cash", "internal_transfer", "other"} },
	"label":     func(m map[string]string, k any) string { return m[fmt.Sprint(k)] },
	"flagLabel": func(m map[string]string, id domain.ID) string { return m["flag:"+string(id)] },
	"feeLabel": func(s string) string {
		return map[string]string{FeeNeedsAmount: "Needs fee amount", FeeAwaitingFunds: "Awaiting trust funds",
			FeeReadyToApply: "Ready to apply", FeeCollected: "Collected"}[s]
	},
	"derefc": func(p *int64) int64 {
		var v int64
		if p != nil {
			v = *p
		}
		return v
	},
	"deref": func(p *domain.ID) string {
		if p == nil {
			return ""
		}
		return string(*p)
	},
}

// dateIn is t's date in loc, the firm's time zone. Nil is UTC.
func dateIn(t time.Time, loc *time.Location) string {
	return t.In(zoneOr(loc)).Format("2006-01-02")
}

// MatterLister lists the matters p can pick, scope checked by practice. *practice.Service
// satisfies it.
type MatterLister interface {
	PickerMatters(ctx context.Context, p domain.Principal) (practice.MatterLists, error)
}

type matterOption struct {
	ID    domain.ID
	Label string
	// Client is the matter's primary client, set where a page shows it (not in pickers).
	Client domain.ID
}

type view struct {
	Title, CSRF, Notice, Error string
	Path                       string // the screen's path, for the area tabs
	Unread                     int
	CanWithdraw, CanDeposit    bool
	CanManageAccounts          bool
	Accounts                   []Account
	PostKey                    string
	// Matters feeds the posting form's matter picker. Lists that couldn't be read stay
	// empty, and the picker is a matter id box.
	Matters practice.MatterLists
	Matter  matterOption
	Entries []Entry
	// InvoiceNumbers is each entry's invoice number, by entry id, where the entry is linked
	// to an invoice the viewer can read.
	InvoiceNumbers map[domain.ID]string
	// Owners names the billing payment an entry belongs to; its row links to the payment in
	// place of Reverse. OwnerPayment is the payment a refused reversal points to.
	Owners       map[domain.ID]EntryOwner
	OwnerPayment string
	// OlderEntries and MoreBalances link the ledger and balances screens' next pages.
	OlderEntries, MoreBalances string
	Balances                   []map[string]string
	Flags                      []Flag
	Flag                       Flag
	Repls                      []Replenishment
	Recons                     []Reconciliation
	Notes                      []Notification
	PasuNoticeHistory          *Notification
	PasuHistoricalSource       string
	PasuHistoryEvents          []pasuHistoryEvent
	PasuCurrentLink            string
	CanInspectPasuHistory      bool
	OlderPasuNotices           string
	Fee                        FlatFee
	Evergreen                  string
	MatterBalance              int64
	Today, Status              string
	// Zone is the firm's time zone; dates show in it. Nil is UTC.
	Zone          *time.Location
	Labels        map[string]string
	ReportAccount domain.ID
	ReportCSV     string
	Cutoff        string
	// Layout is the viewer's arrangement of the screen's panels and its setup bar.
	Layout pagelayout.Arrangement
	// Bank is the Bank statements screens' content; Prefill fills the ledger's new-entry
	// form from a bank line.
	Bank    *bankView
	Prefill entryPrefill
	// Signoff is the reconciliation page; SignStates labels the history's sign-offs.
	// AdjustedDiffs is each history row's adjusted difference, labeled apart from the raw one.
	Signoff       *signoffScreen
	SignStates    map[domain.ID]string
	AdjustedDiffs map[domain.ID]string
}

func reportCSVCutoff(name string, account domain.ID, cutoff string) string {
	query := url.Values{"format": {"csv"}}
	if !account.IsZero() {
		query.Set("trust_account_id", string(account))
	}
	if cutoff != "" {
		query.Set("to_date", cutoff)
	}
	return "/api/v1/reports/" + name + "?" + query.Encode()
}

func (h *Handler) pageRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /trust", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/trust/ledger", http.StatusSeeOther)
	})
	mux.HandleFunc("GET /trust/ledger", h.ledgerPage)
	mux.HandleFunc("POST /trust/ledger", h.ledgerPost)
	mux.HandleFunc("POST /trust/ledger/{trust_entry_id}/reverse", h.reversePost)
	mux.HandleFunc("GET /trust/balances", h.balancesPage)
	mux.HandleFunc("GET /trust/flags", h.flagsPage)
	mux.HandleFunc("GET /trust/flags/{trust_flag_id}", h.flagPage)
	mux.HandleFunc("POST /trust/flags/{trust_flag_id}/resolve", h.resolvePost)
	mux.HandleFunc("GET /trust/replenishment", h.replPage)
	mux.HandleFunc("POST /trust/replenishment/{replenishment_id}/{action}", h.replPost)
	mux.HandleFunc("GET /trust/reconciliation", h.reconPage)
	mux.HandleFunc("POST /trust/reconciliation", h.reconPost)
	mux.HandleFunc("GET /trust/matters/{matter_id}", h.matterPage)
	mux.HandleFunc("POST /trust/matters/{matter_id}/evergreen", h.evergreenPost)
	mux.HandleFunc("POST /trust/matters/{matter_id}/flat-fee", h.flatFeePost)
	mux.HandleFunc("GET /trust/notifications", h.notesPage)
	mux.HandleFunc("GET /pasu/notices", h.pasuNotesArchivePage)
	mux.HandleFunc("GET /pasu/notices/{notification_id}", h.pasuNoticeHistoryPage)
	mux.HandleFunc("POST /trust/notifications/read-all", h.readAllPost)
	mux.HandleFunc("POST /trust/notifications/{notification_id}/open", h.openPost)
}

// base fills the shared page fields. A caller without trust read gets the error page.
func (h *Handler) base(w http.ResponseWriter, r *http.Request, title string) (domain.Principal, *view, bool) {
	p, err := h.Principal(r)
	if err == nil && practice.ClientOnly(p) {
		http.NotFound(w, r)
		return p, nil, false
	}
	if err == nil {
		err = h.Svc.allow(r.Context(), p, domain.ResTrust, domain.ActionRead, "")
	}
	if err != nil {
		h.fail(w, r, err)
		return p, nil, false
	}
	zone := h.Svc.zone(r.Context())
	v := &view{Title: title, Path: r.URL.Path, Notice: r.URL.Query().Get("notice"), Error: r.URL.Query().Get("error"), Today: dateIn(h.Svc.now(), zone), Labels: map[string]string{}, Zone: zone}
	if c, err := r.Cookie(csrfCookie); err == nil {
		v.CSRF = c.Value
	}
	v.Unread, _ = h.Svc.UnreadCount(r.Context(), p)
	v.CanWithdraw = h.Svc.allow(r.Context(), p, domain.ResTrust, domain.ActionTrustWithdraw, "") == nil
	v.CanDeposit = h.Svc.allow(r.Context(), p, domain.ResTrust, domain.ActionTrustDeposit, "") == nil
	v.CanManageAccounts = h.Svc.allow(r.Context(), p, domain.ResSettings, domain.ActionWrite, "") == nil
	return p, v, true
}

func (h *Handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	status := http.StatusInternalServerError
	msg := "This page didn't load because of a server error. Reload it; if it still fails, tell your admin."
	if api, ok := err.(*domain.APIError); ok {
		status, msg = api.HTTPStatus(), api.Message
		if api.Code == "csrf_required" {
			msg = "Togavsu couldn't verify this form. Reload the page and submit it again."
		}
	}
	h.write(w, r, status, "error.html", &view{Title: "Trust", Path: r.URL.Path, Error: msg})
}

func (h *Handler) render(w http.ResponseWriter, r *http.Request, name string, v *view) {
	h.write(w, r, http.StatusOK, name, v)
}

// write draws the named trust screen inside the app shell.
func (h *Handler) write(w http.ResponseWriter, r *http.Request, status int, name string, v *view) {
	var buf bytes.Buffer
	if err := h.Templates.ExecuteTemplate(&buf, name, v); err != nil {
		http.Error(w, "This page didn't load because of a server error. Reload it; if it still fails, tell your admin.", http.StatusInternalServerError)
		return
	}
	frame.Write(w, r, frame.Page{Title: v.Title, Area: "trust", Body: template.HTML(buf.String()), Status: status, Notice: v.Notice, Error: v.Error})
}

// back redirects after a form post with a notice or an error message.
func back(w http.ResponseWriter, r *http.Request, to string, err error, notice string) {
	u, _ := url.Parse(to)
	q := u.Query()
	if err != nil {
		msg := "The change wasn't saved because of a server error. Try again; if it still fails, tell your admin."
		if api, ok := err.(*domain.APIError); ok {
			msg = api.Message
		}
		q.Set("error", msg)
	} else if notice != "" {
		q.Set("notice", notice)
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusSeeOther)
}

// pickers loads the matter picker lists for p. When Matters is unset or can't list them,
// the lists stay empty and the picker is a typed matter id box.
func (h *Handler) pickers(ctx context.Context, p domain.Principal, v *view) {
	if h.Matters == nil {
		return
	}
	if lists, err := h.Matters.PickerMatters(ctx, p); err == nil {
		v.Matters = lists
	}
}

func (h *Handler) labels(ctx context.Context, v *view, ids ...domain.ID) {
	for _, id := range ids {
		if _, ok := v.Labels[string(id)]; ok || id.IsZero() {
			continue
		}
		if l := h.Svc.matterLabel(ctx, id); l != "" {
			v.Labels[string(id)] = l
		} else if c := h.Svc.clientName(ctx, id); c != "" {
			v.Labels[string(id)] = c
		}
	}
}

func (h *Handler) ledgerPage(w http.ResponseWriter, r *http.Request) {
	p, v, ok := h.base(w, r, "Trust Ledger")
	if !ok {
		return
	}
	ctx := r.Context()
	matter := qID(r, "matter_id")
	// The screen shows a page of entries, newest first, with a link to older ones; the
	// API and the ledger exports carry every entry.
	n, err := h.Svc.intSetting(ctx, "api.page_size")
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var from int
	if c, err := strconv.Atoi(r.URL.Query().Get("from")); err == nil && positive(int64(c)) {
		from = c
	}
	cutoff, err := reportCutoff(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	entries, more, err := h.Svc.ledgerPage(ctx, p, EntryFilter{MatterID: matter, bookThrough: cutoff}, from, n)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v.Entries = entries
	if more {
		older := url.Values{"from": {strconv.Itoa(from + n)}}
		if !matter.IsZero() {
			older.Set("matter_id", string(matter))
		}
		if cutoff != "" {
			older.Set("to_date", cutoff)
		}
		v.OlderEntries = "/trust/ledger?" + older.Encode()
	}
	for _, e := range v.Entries {
		h.labels(ctx, v, e.MatterID, e.ClientID)
	}
	if v.InvoiceNumbers, err = h.Svc.invoiceNumbers(ctx, p, v.Entries); err != nil {
		h.fail(w, r, err)
		return
	}
	if err := h.owners(ctx, v); err != nil {
		h.fail(w, r, err)
		return
	}
	v.OwnerPayment = r.URL.Query().Get("payment")
	v.Accounts = h.activeAccounts(ctx)
	h.pickers(ctx, p, v)
	var refused string
	if v.Prefill, refused = prefillFrom(r.URL.Query(), v.CanDeposit, v.CanWithdraw); refused != "" && v.Error == "" {
		v.Error = refused
	}
	if err := h.ensurePostKey(v); err != nil {
		h.fail(w, r, err)
		return
	}
	if !h.arrange(w, r, p, v, pagelayout.TrustLedger(), dropUnless(v.CanDeposit, pagelayout.PanelTrustNewEntry)...) {
		return
	}
	h.render(w, r, "ledger.html", v)
}

// owners finds the billing payments v's entries belong to, for a viewer who gets the
// Correction column.
func (h *Handler) owners(ctx context.Context, v *view) error {
	if h.Svc.EntryOwners == nil || !v.CanWithdraw || len(v.Entries) == 0 {
		return nil
	}
	ids := make([]domain.ID, len(v.Entries))
	for i, e := range v.Entries {
		ids[i] = e.ID
	}
	var err error
	v.Owners, err = h.Svc.EntryOwners(ctx, ids...)
	return err
}

// newestFirst reverses posting order for the screen.
func newestFirst(entries []Entry) []Entry {
	out := make([]Entry, len(entries))
	for i, e := range entries {
		out[len(entries)-1-i] = e
	}
	return out
}

// activeAccounts is for the posting pickers; base has already checked trust read.
func (h *Handler) activeAccounts(ctx context.Context) []Account {
	all, _ := h.Svc.accounts(ctx)
	var out []Account
	for _, a := range all {
		if a.Active {
			out = append(out, a)
		}
	}
	return out
}

func cents(r *http.Request, key string) (int64, error) {
	c, err := domain.ParseCents(r.FormValue(key))
	if err != nil {
		return 0, domain.Invalid(key, "Enter an amount such as 125.00.")
	}
	return int64(c), nil
}

func (h *Handler) ledgerPost(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if err := r.ParseForm(); err != nil {
		h.fail(w, r, err)
		return
	}
	ret := "/trust/ledger"
	if m := r.FormValue("return"); m == "matter" {
		ret = "/trust/matters/" + r.FormValue("matter_id")
	}
	draft := draftFromForm(r)
	amount, err := cents(r, "amount")
	if err != nil {
		h.refusePost(w, r, p, ret, draft, err)
		return
	}
	in := PostInput{TrustAccountID: domain.ID(r.FormValue("trust_account_id")), MatterID: domain.ID(r.FormValue("matter_id")),
		ClientID: domain.ID(r.FormValue("client_id")), EntryType: r.FormValue("entry_type"), AmountCents: amount,
		Method: r.FormValue("method"), Description: r.FormValue("description"),
		CheckNumber: r.FormValue("check_number"), EffectiveOn: r.FormValue("effective_on")}
	if r.FormValue("return") == "matter" && !in.MatterID.IsZero() {
		primary := h.Svc.primaryClientForMatter(in.MatterID)
		if in.ClientID.IsZero() {
			in.ClientID = primary
		}
		if primary.IsZero() || in.ClientID != primary {
			h.refusePost(w, r, p, ret, draft, domain.Invalid("client_id", "This matter needs a primary client before a trust deposit can post. Add the client as a primary party on the matter."))
			return
		}
	} else if in.ClientID.IsZero() && !in.MatterID.IsZero() {
		in.ClientID = h.Svc.primaryClient(in.MatterID)
	}
	if msg := missingPostPrerequisite(in); msg != "" {
		h.refusePost(w, r, p, ret, draft, domain.Invalid("client_id", msg))
		return
	}
	if in.EntryType == TypeAdjustment {
		in.AdjustmentDirection = r.FormValue("adjustment_direction")
		if in.AdjustmentDirection == Debit && positive(in.AmountCents) {
			in.AmountCents = -in.AmountCents
		}
	}
	res, err := h.Svc.Post(r.Context(), p, in, r.FormValue("idempotency_key"))
	if err != nil {
		h.refusePost(w, r, p, ret, draft, err)
		return
	}
	notice := "Posted."
	if len(res.Flags) > 0 {
		notice = "Posted. The balance is now below zero. Togavsu raised a trust flag and emailed the admins and the lead attorney."
	}
	// Create ledger entry on a bank line comes back here with the line to match.
	if line := domain.ID(r.FormValue("bank_line_id")); !line.IsZero() {
		notice += h.matchBankLine(r.Context(), p, in.TrustAccountID, line, res.Entry.ID)
		ret = "/trust/bank/" + string(in.TrustAccountID)
	}
	if r.FormValue("return") == "matter" {
		h.clearMatterDraft(p, in.MatterID, r.FormValue("idempotency_key"))
	}
	back(w, r, ret, nil, notice)
}

func draftFromForm(r *http.Request) entryPrefill {
	return entryPrefill{
		On: true, TrustAccountID: domain.ID(r.FormValue("trust_account_id")), MatterID: domain.ID(r.FormValue("matter_id")),
		EntryType: r.FormValue("entry_type"), Amount: r.FormValue("amount"), Method: r.FormValue("method"),
		Description: r.FormValue("description"), CheckNumber: r.FormValue("check_number"), EffectiveOn: r.FormValue("effective_on"),
		BankLineID: r.FormValue("bank_line_id"), IdempotencyKey: r.FormValue("idempotency_key"),
		AdjustmentDirection: r.FormValue("adjustment_direction"),
	}
}

func matterDraftKey(p domain.Principal, matter domain.ID) string {
	return string(p.UserID) + ":" + string(matter)
}

func (h *Handler) keepMatterDraft(p domain.Principal, draft entryPrefill) {
	if draft.MatterID.IsZero() {
		return
	}
	h.draftsMu.Lock()
	defer h.draftsMu.Unlock()
	if h.pendingDrafts == nil {
		h.pendingDrafts = map[string]entryPrefill{}
	}
	h.pendingDrafts[matterDraftKey(p, draft.MatterID)] = draft
}

func (h *Handler) matterDraft(p domain.Principal, matter domain.ID) (entryPrefill, bool) {
	h.draftsMu.Lock()
	defer h.draftsMu.Unlock()
	draft, ok := h.pendingDrafts[matterDraftKey(p, matter)]
	return draft, ok
}

func (h *Handler) clearMatterDraft(p domain.Principal, matter domain.ID, key string) {
	h.draftsMu.Lock()
	defer h.draftsMu.Unlock()
	stored, ok := h.pendingDrafts[matterDraftKey(p, matter)]
	if !ok || stored.IdempotencyKey != key {
		return
	}
	delete(h.pendingDrafts, matterDraftKey(p, matter))
}

func missingPostPrerequisite(in PostInput) string {
	if in.TrustAccountID.IsZero() {
		return "Add a trust account before posting a trust entry."
	}
	if _, err := domain.ParseID(string(in.TrustAccountID)); err != nil {
		return "Choose a trust account before posting a trust entry."
	}
	if in.MatterID.IsZero() {
		return "Choose a matter before posting a trust entry."
	}
	if _, err := domain.ParseID(string(in.MatterID)); err != nil {
		return "Choose a matter before posting a trust entry."
	}
	if in.ClientID.IsZero() {
		return "This matter needs a primary client before a trust deposit can post. Add the client as a primary party on the matter."
	}
	if _, err := domain.ParseID(string(in.ClientID)); err != nil {
		return "This matter needs a primary client before a trust deposit can post. Add the client as a primary party on the matter."
	}
	return ""
}

func namedPostError(err error) string {
	msg := "The change wasn't saved because of a server error. Try again; if it still fails, tell your admin."
	if api, ok := err.(*domain.APIError); ok {
		msg = api.Message
	}
	low := strings.ToLower(msg)
	if strings.Contains(low, "uuid") {
		return "This matter needs a primary client, a trust account, and a matter before a trust deposit can post."
	}
	return msg
}

func (h *Handler) refusePost(w http.ResponseWriter, r *http.Request, p domain.Principal, ret string, draft entryPrefill, err error) {
	if strings.HasPrefix(ret, "/trust/matters/") {
		h.keepMatterDraft(p, draft)
		h.showMatterPost(w, r, p, namedPostError(err), draft)
		return
	}
	h.showLedgerPost(w, r, p, namedPostError(err), draft)
}

func (h *Handler) ensurePostKey(v *view) error {
	if v.Prefill.IdempotencyKey != "" {
		v.PostKey = v.Prefill.IdempotencyKey
		return nil
	}
	if v.PostKey != "" {
		return nil
	}
	key, err := h.Svc.newID()
	if err != nil {
		return err
	}
	v.PostKey = string(key)
	return nil
}

func (h *Handler) showLedgerPost(w http.ResponseWriter, r *http.Request, p domain.Principal, msg string, draft entryPrefill) {
	_, v, ok := h.base(w, r, "Trust Ledger")
	if !ok {
		return
	}
	v.Error = msg
	v.Prefill = draft
	ctx := r.Context()
	n, err := h.Svc.intSetting(ctx, "api.page_size")
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var from int
	entries, _, err := h.Svc.ledgerPage(ctx, p, EntryFilter{}, from, n)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v.Entries = entries
	for _, e := range v.Entries {
		h.labels(ctx, v, e.MatterID, e.ClientID)
	}
	if v.InvoiceNumbers, err = h.Svc.invoiceNumbers(ctx, p, v.Entries); err != nil {
		h.fail(w, r, err)
		return
	}
	if err := h.owners(ctx, v); err != nil {
		h.fail(w, r, err)
		return
	}
	v.Accounts = h.activeAccounts(ctx)
	h.pickers(ctx, p, v)
	if err := h.ensurePostKey(v); err != nil {
		h.fail(w, r, err)
		return
	}
	if !h.arrange(w, r, p, v, pagelayout.TrustLedger(), dropUnless(v.CanDeposit, pagelayout.PanelTrustNewEntry)...) {
		return
	}
	h.render(w, r, "ledger.html", v)
}

func (h *Handler) reversePost(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if err := h.Svc.reversible(r.Context(), p, pathID(r, "trust_entry_id")); err != nil {
		to := "/trust/ledger"
		var api *domain.APIError
		if errors.As(err, &api) {
			if id, ok := api.Details["payment_id"].(domain.ID); ok {
				to += "?" + url.Values{"payment": {string(id)}}.Encode()
			}
		}
		back(w, r, to, err, "")
		return
	}
	res, err := h.Svc.Reverse(r.Context(), p, pathID(r, "trust_entry_id"), ReverseInput{Reason: r.FormValue("reason")}, "")
	notice := "Reversal posted. The original entry is unchanged."
	if len(res.Flags) > 0 {
		notice += " The balance is now below zero. Togavsu raised a trust flag and emailed the admins and the lead attorney."
	}
	back(w, r, "/trust/ledger", err, notice)
}

func (h *Handler) balancesPage(w http.ResponseWriter, r *http.Request) {
	p, v, ok := h.base(w, r, "Trust Balances")
	if !ok {
		return
	}
	v.ReportAccount = qID(r, "trust_account_id")
	cutoff, err := cutoffFromQuery(r.URL.Query())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v.Cutoff = cutoff
	v.ReportCSV = reportCSVCutoff("trust-balances", v.ReportAccount, cutoff)
	v.Accounts, _ = h.Svc.accounts(r.Context())
	rep, err := h.Svc.BalancesReport(r.Context(), p, v.ReportAccount, cutoff)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	// A page of balances, by client, with a link to the next; the CSV has every row.
	v.Balances = rep.Rows
	if n, err := h.Svc.intSetting(r.Context(), "api.page_size"); err == nil && positive(int64(n)) {
		var from int
		if c, err := strconv.Atoi(r.URL.Query().Get("from")); err == nil && positive(int64(c)) && c < len(v.Balances) {
			from = c
		}
		v.Balances = v.Balances[from:]
		if len(v.Balances) > n {
			more := url.Values{"from": {strconv.Itoa(from + n)}}
			if a := qID(r, "trust_account_id"); !a.IsZero() {
				more.Set("trust_account_id", string(a))
			}
			if cutoff != "" {
				more.Set("to_date", cutoff)
			}
			v.Balances, v.MoreBalances = v.Balances[:n], "/trust/balances?"+more.Encode()
		}
	}
	if !h.arrange(w, r, p, v, pagelayout.TrustBalances()) {
		return
	}
	h.render(w, r, "balances.html", v)
}

func (h *Handler) flagsPage(w http.ResponseWriter, r *http.Request) {
	p, v, ok := h.base(w, r, "Trust Flags")
	if !ok {
		return
	}
	v.Status = r.URL.Query().Get("status")
	flags, err := h.Svc.visibleFlags(r.Context(), p, FlagFilter{Status: v.Status, MatterID: qID(r, "matter_id")})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v.Flags = flags
	for _, f := range v.Flags {
		h.labels(r.Context(), v, f.entryMatter, f.entryClient)
		v.Labels["flag:"+string(f.ID)] = v.Labels[string(f.entryMatter)]
	}
	if !h.arrange(w, r, p, v, pagelayout.TrustFlags()) {
		return
	}
	h.render(w, r, "flags.html", v)
}

func (h *Handler) flagPage(w http.ResponseWriter, r *http.Request) {
	p, v, ok := h.base(w, r, "Trust Flag")
	if !ok {
		return
	}
	f, err := h.Svc.Flag(r.Context(), p, pathID(r, "trust_flag_id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v.Flag = f
	h.labels(r.Context(), v, f.entryMatter, f.entryClient)
	v.Labels["flag:"+string(f.ID)] = v.Labels[string(f.entryMatter)]
	if e, err := h.Svc.Entry(r.Context(), p, f.TrustEntryID); err == nil {
		v.Entries = []Entry{e}
	}
	if v.InvoiceNumbers, err = h.Svc.invoiceNumbers(r.Context(), p, v.Entries); err != nil {
		h.fail(w, r, err)
		return
	}
	if err := h.owners(r.Context(), v); err != nil {
		h.fail(w, r, err)
		return
	}
	if !h.arrange(w, r, p, v, pagelayout.TrustFlag()) {
		return
	}
	h.render(w, r, "flag.html", v)
}

func (h *Handler) resolvePost(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	id := pathID(r, "trust_flag_id")
	_, err = h.Svc.ResolveFlag(r.Context(), p, id, r.FormValue("note"))
	back(w, r, "/trust/flags/"+string(id), err, "Flag resolved. The ledger entry stays as posted.")
}

func (h *Handler) replPage(w http.ResponseWriter, r *http.Request) {
	p, v, ok := h.base(w, r, "Trust Replenishment")
	if !ok {
		return
	}
	v.Status = r.URL.Query().Get("status")
	repls, err := h.Svc.visibleRepls(r.Context(), p, qID(r, "matter_id"), v.Status)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v.Repls = repls
	for _, x := range v.Repls {
		h.labels(r.Context(), v, x.MatterID, x.ClientID)
	}
	if !h.arrange(w, r, p, v, pagelayout.TrustReplenishment()) {
		return
	}
	h.render(w, r, "replenishment.html", v)
}

func (h *Handler) replPost(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	id := pathID(r, "replenishment_id")
	switch r.PathValue("action") {
	case "cancel":
		_, err = h.Svc.CancelReplenishment(r.Context(), p, id)
	case "satisfy":
		_, err = h.Svc.SatisfyReplenishment(r.Context(), p, id)
	default:
		http.NotFound(w, r)
		return
	}
	back(w, r, "/trust/replenishment", err, "Request updated.")
}

func (h *Handler) reconPage(w http.ResponseWriter, r *http.Request) {
	p, v, ok := h.base(w, r, "Trust Reconciliation")
	if !ok {
		return
	}
	v.Accounts, _ = h.Svc.accounts(r.Context())
	v.ReportAccount = qID(r, "trust_account_id")
	cutoff, err := reportCutoff(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v.Cutoff = cutoff
	v.ReportCSV = reportCSVCutoff("reconciliations", v.ReportAccount, cutoff)
	recons, err := h.Svc.readRecons(r.Context(), p, v.ReportAccount)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	view, err := h.Svc.historySignoffView(r.Context(), recons)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	for i := range view.Recons {
		rec := view.Recons[len(view.Recons)-1-i]
		if cutoff == "" || rec.StatementOn <= cutoff {
			v.Recons = append(v.Recons, rec)
		}
	}
	v.SignStates = view.States
	v.AdjustedDiffs = view.Adjusted
	for _, a := range v.Accounts {
		v.Labels[string(a.ID)] = a.Name + " ****" + a.LastFour
	}
	if !h.arrange(w, r, p, v, pagelayout.TrustReconciliation(), dropUnless(v.CanDeposit, pagelayout.PanelTrustReconcile)...) {
		return
	}
	h.render(w, r, "reconciliation.html", v)
}

func (h *Handler) reconPost(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	bal, err := cents(r, "statement_balance")
	if err == nil {
		var rec Reconciliation
		rec, err = h.Svc.Reconcile(r.Context(), p, ReconcileInput{TrustAccountID: domain.ID(r.FormValue("trust_account_id")), StatementOn: r.FormValue("statement_on"), StatementBalanceCents: &bal}, "")
		if err == nil {
			back(w, r, "/trust/reconciliation", nil, "Reconciliation saved. Difference: "+domain.Cents(rec.StatementDifferenceCents).String())
			return
		}
	}
	back(w, r, "/trust/reconciliation", err, "")
}

// matterTrustBalance is the existing trust funds Matter Trust displays. Posting still
// uses the primary client on v.Matter.Client. When no primary is set, this falls back
// to primaryClient so a funded non-primary party still shows its ledger balance.
func (h *Handler) matterTrustBalance(ctx context.Context, matter, postingClient domain.ID, cutoff string) (int64, error) {
	client := postingClient
	if client.IsZero() {
		client = h.Svc.primaryClient(matter)
	}
	if cutoff != "" {
		return h.Svc.sum(ctx, `client_id = $1 AND matter_id = $2 AND `+bookOnOrBeforeSQL("", "$3", "$4"), client, matter, cutoff, dayEnd(cutoff, h.Svc.zone(ctx)))
	}
	return h.Svc.clientMatterCents(ctx, client, matter)
}

func (h *Handler) matterPage(w http.ResponseWriter, r *http.Request) {
	p, v, ok := h.base(w, r, "Matter Trust")
	if !ok {
		return
	}
	ctx := r.Context()
	id := pathID(r, "matter_id")
	if err := h.Svc.allow(ctx, p, domain.ResTrust, domain.ActionRead, id); err != nil {
		h.fail(w, r, err)
		return
	}
	m, err := h.Svc.practice.Matter(ctx, id)
	if err != nil {
		h.fail(w, r, notFound(err, "matter"))
		return
	}
	v.Matter = matterOption{ID: m.ID, Label: m.Number + " " + m.Name, Client: h.Svc.primaryClientForMatter(m.ID)}
	v.Title = "Trust: " + v.Matter.Label
	if v.Cutoff, err = reportCutoff(r); err != nil {
		h.fail(w, r, err)
		return
	}
	if v.Cutoff == "" {
		if err := h.Svc.RefreshBalances(ctx); err != nil {
			h.fail(w, r, err)
			return
		}
	}
	if v.MatterBalance, err = h.matterTrustBalance(ctx, id, v.Matter.Client, v.Cutoff); err != nil {
		h.fail(w, r, err)
		return
	}
	if v.Fee, err = h.Svc.flatFeeAt(ctx, m, h.Svc.primaryClient(id), v.MatterBalance, v.Cutoff); err != nil {
		h.fail(w, r, err)
		return
	}
	if minimum, has, err := h.Svc.evergreen(ctx, id); err == nil && has {
		v.Evergreen = domain.Cents(minimum).String()
	}
	entries, err := h.Svc.visibleEntries(ctx, p, EntryFilter{MatterID: id, bookThrough: v.Cutoff})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v.Entries = newestFirst(entries)
	if v.InvoiceNumbers, err = h.Svc.invoiceNumbers(ctx, p, v.Entries); err != nil {
		h.fail(w, r, err)
		return
	}
	if err := h.owners(ctx, v); err != nil {
		h.fail(w, r, err)
		return
	}
	v.Accounts = h.activeAccounts(ctx)
	h.labels(ctx, v, v.Matter.Client)
	if draft, ok := h.matterDraft(p, id); ok {
		v.Prefill = draft
	}
	if err := h.ensurePostKey(v); err != nil {
		h.fail(w, r, err)
		return
	}
	drop := dropUnless(v.Fee.Status == FeeReadyToApply && v.CanWithdraw, pagelayout.PanelTrustApplyFee)
	drop = append(drop, dropUnless(v.CanDeposit, pagelayout.PanelTrustEvergreen, pagelayout.PanelTrustPost)...)
	if !h.arrange(w, r, p, v, pagelayout.TrustMatter(), drop...) {
		return
	}
	h.render(w, r, "matter.html", v)
}

func (h *Handler) showMatterPost(w http.ResponseWriter, r *http.Request, p domain.Principal, msg string, draft entryPrefill) {
	id := draft.MatterID
	if id.IsZero() {
		id = domain.ID(r.FormValue("matter_id"))
	}
	_, v, ok := h.base(w, r, "Matter Trust")
	if !ok {
		return
	}
	ctx := r.Context()
	if err := h.Svc.allow(ctx, p, domain.ResTrust, domain.ActionRead, id); err != nil {
		h.fail(w, r, err)
		return
	}
	m, err := h.Svc.practice.Matter(ctx, id)
	if err != nil {
		h.fail(w, r, notFound(err, "matter"))
		return
	}
	v.Error = msg
	v.Prefill = draft
	v.Path = "/trust/matters/" + string(id)
	v.Matter = matterOption{ID: m.ID, Label: m.Number + " " + m.Name, Client: h.Svc.primaryClientForMatter(m.ID)}
	v.Title = "Trust: " + v.Matter.Label
	if v.Fee, err = h.Svc.FlatFeeStatus(ctx, p, id); err != nil {
		h.fail(w, r, err)
		return
	}
	if v.MatterBalance, err = h.matterTrustBalance(ctx, id, v.Matter.Client, v.Cutoff); err != nil {
		h.fail(w, r, err)
		return
	}
	if minimum, has, err := h.Svc.evergreen(ctx, id); err == nil && has {
		v.Evergreen = domain.Cents(minimum).String()
	}
	entries, err := h.Svc.visibleEntries(ctx, p, EntryFilter{MatterID: id})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v.Entries = newestFirst(entries)
	if v.InvoiceNumbers, err = h.Svc.invoiceNumbers(ctx, p, v.Entries); err != nil {
		h.fail(w, r, err)
		return
	}
	if err := h.owners(ctx, v); err != nil {
		h.fail(w, r, err)
		return
	}
	v.Accounts = h.activeAccounts(ctx)
	h.labels(ctx, v, v.Matter.Client)
	if err := h.ensurePostKey(v); err != nil {
		h.fail(w, r, err)
		return
	}
	drop := dropUnless(v.Fee.Status == FeeReadyToApply && v.CanWithdraw, pagelayout.PanelTrustApplyFee)
	drop = append(drop, dropUnless(v.CanDeposit, pagelayout.PanelTrustEvergreen, pagelayout.PanelTrustPost)...)
	if !h.arrange(w, r, p, v, pagelayout.TrustMatter(), drop...) {
		return
	}
	h.render(w, r, "matter.html", v)
}

func (h *Handler) evergreenPost(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	id := pathID(r, "matter_id")
	min, err := cents(r, "minimum")
	if err == nil {
		err = h.Svc.SetEvergreenMinimum(r.Context(), p, id, min)
	}
	back(w, r, "/trust/matters/"+string(id), err, "Evergreen minimum saved.")
}

func (h *Handler) flatFeePost(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	id := pathID(r, "matter_id")
	amount, err := cents(r, "amount")
	if err == nil {
		// A blank account lets ApplyFlatFee use the one account holding the client's funds.
		in := ApplyFlatFeeInput{MatterID: id, TrustAccountID: domain.ID(r.FormValue("trust_account_id")), AmountCents: &amount}
		_, err = h.Svc.ApplyFlatFee(r.Context(), p, in, r.FormValue("idempotency_key"))
	}
	back(w, r, "/trust/matters/"+string(id), err, "Flat fee moved from trust to operating.")
}

func (h *Handler) notesPage(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	notes, err := h.Svc.ownNotifications(r.Context(), p, notificationSelection{})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v := &view{Title: "Notifications", Path: r.URL.Path, Notes: notes, Notice: r.URL.Query().Get("notice"),
		Zone: h.Svc.zone(r.Context()), CanInspectPasuHistory: canInspectPasuHistory(p)}
	if c, err := r.Cookie(csrfCookie); err == nil {
		v.CSRF = c.Value
	}
	v.Unread, _ = h.Svc.UnreadCount(r.Context(), p)
	if !h.arrange(w, r, p, v, pagelayout.TrustNotifications()) {
		return
	}
	h.render(w, r, "notifications.html", v)
}

func (h *Handler) readAllPost(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	_, err = h.Svc.MarkAllRead(r.Context(), p)
	back(w, r, "/trust/notifications", err, "All notifications marked read.")
}

// openPost marks one notification read and opens its item. Only a local link is followed.
func (h *Handler) openPost(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	n, err := h.Svc.MarkRead(r.Context(), p, pathID(r, "notification_id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	to := n.Link
	if history := n.PasuHistoryPath(); history != "" {
		to = history
	}
	if !strings.HasPrefix(to, "/") || strings.HasPrefix(to, "//") || strings.HasPrefix(to, "/\\") {
		to = "/trust/notifications"
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}
