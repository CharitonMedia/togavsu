package core

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// adoptIntakeWorkflow hands the saved requests of an unfinished intake from the staff
// member who started it to the one finishing it. The core keeps a write's answer under
// its Idempotency-Key and the person who sent it, in four places. This moves the right
// to repeat those requests and nothing else: no contact, matter, event, note or payment
// changes, and none gets a new creator or author.

const (
	adoptIntakeOperation = "adoptIntakeWorkflow"

	adoptAdopted  = "adopted"
	adoptNotFound = "not_found"

	// idemHandedOver is the request hash of the mark left where a saved request used to
	// be. No body hashes to it, so the first person's repeat is an idempotency_conflict.
	idemHandedOver = "handed-over"
)

// handedOverBody is the stored answer of a handed-over mark.
const handedOverBody = `{"code":"idempotency_conflict","message":"this request was handed to another staff member"}`

func (a *App) intakeAdoptionRoutes(m *http.ServeMux) {
	m.HandleFunc("POST /api/v1/intake-workflow-adoptions", a.adoptIntakeWorkflowJSON)
}

// adoptItem is one saved request named in the call, and what became of it.
type adoptItem struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Key    string `json:"idempotency_key"`
	Status string `json:"status"`

	moved             bool
	contacts, matters []domain.ID
}

func (a *App) adoptIntakeWorkflowJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.adoptIntakeCaller(r, p); err != nil {
		writeErr(w, err)
		return
	}
	var body struct {
		OriginalUserID domain.ID `json:"original_user_id"`
		Requests       []struct {
			Method string `json:"method"`
			Path   string `json:"path"`
			Key    string `json:"idempotency_key"`
		} `json:"requests"`
	}
	if _, err := readStrict(w, r, &body); err != nil {
		writeErr(w, err)
		return
	}
	if body.OriginalUserID.IsZero() {
		writeErr(w, domain.Invalid("original_user_id", "original_user_id is required"))
		return
	}
	if body.OriginalUserID == p.UserID {
		writeErr(w, domain.Invalid("original_user_id", "original_user_id is the signed-in person; there is nothing to hand over"))
		return
	}
	switch {
	case len(body.Requests) == 0:
		writeErr(w, domain.Invalid("requests", "requests needs at least one saved request"))
		return
	case len(body.Requests) > domain.IntakeAdoptionMaxRequests:
		writeErr(w, domain.Invalid("requests", "requests holds at most "+strconv.Itoa(domain.IntakeAdoptionMaxRequests)+" saved requests"))
		return
	}
	items := make([]*adoptItem, 0, len(body.Requests))
	seen := map[string]bool{}
	for i, req := range body.Requests {
		field := "requests[" + strconv.Itoa(i) + "]"
		switch {
		case req.Method == "" || req.Method != strings.ToUpper(req.Method):
			writeErr(w, domain.Invalid(field+".method", "method is the request's HTTP method in capitals, like POST"))
			return
		case !strings.HasPrefix(req.Path, "/api/v1/") || strings.ContainsAny(req.Path, "?#| "):
			writeErr(w, domain.Invalid(field+".path", "path is the request's path under /api/v1/, with no query"))
			return
		case req.Key == "" || len(req.Key) > domain.IdempotencyKeyMaxChars:
			writeErr(w, domain.Invalid(field+".idempotency_key", "idempotency_key is the request's Idempotency-Key, at most 200 characters"))
			return
		}
		id := req.Method + " " + req.Path + "|" + req.Key
		if seen[id] {
			writeErr(w, domain.Invalid(field, "the same saved request is listed twice"))
			return
		}
		seen[id] = true
		items = append(items, &adoptItem{Method: req.Method, Path: req.Path, Key: req.Key, Status: adoptNotFound})
	}
	if _, err := a.Identity.GetUser(r.Context(), body.OriginalUserID); err != nil {
		writeErr(w, domain.Invalid("original_user_id", "original_user_id is not a user"))
		return
	}
	if err := a.adoptIntake(r.Context(), p, body.OriginalUserID, items); err != nil {
		writeErr(w, err)
		return
	}
	var adopted int
	for _, item := range items {
		if item.Status == adoptAdopted {
			adopted++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"original_user_id": body.OriginalUserID, "user_id": p.UserID, "adopted": adopted, "requests": items,
	})
}

// adoptIntakeCaller allows one caller: a module that lists the operation under
// staff_operations, acting with a context token for a signed-in attorney, staff member or
// admin. A person's own session or token, a client, an accountant, a module with no
// person behind it and a public page's step are refused.
func (a *App) adoptIntakeCaller(r *http.Request, p domain.Principal) error {
	if p.Source != domain.SourceModule || p.ModuleID == "" || p.UserID.IsZero() || r.Header.Get(modules.PublicStepHeader) != "" {
		return domain.Forbidden("only a module acting for a signed-in staff member can hand over an intake")
	}
	if !p.HasRole(domain.RoleAdmin) && !p.HasRole(domain.RoleAttorney) && !p.HasRole(domain.RoleStaff) {
		return domain.Forbidden("admin, attorney, or staff role is required")
	}
	if a.ext == nil || a.ext.Modules == nil || a.Pool == nil {
		return domain.Forbidden("modules are not available")
	}
	in, err := a.ext.Modules.Installed(r.Context(), p.ModuleID)
	if err != nil || !in.Enabled {
		return domain.Forbidden("the module isn't enabled")
	}
	if !in.Manifest.AllowsStaffOperation(adoptIntakeOperation) {
		return &domain.APIError{Code: "scope_denied", Message: "operation " + adoptIntakeOperation + " is not in staff_operations"}
	}
	return nil
}

// coreIdemOperation is the operation name a route's answer is saved under in
// core_idempotency (idempotentTx), or "" for a route that saves none there.
func coreIdemOperation(method, path string) string {
	if method != http.MethodPost {
		return ""
	}
	switch path {
	case "/api/v1/events":
		return "createEvent"
	case "/api/v1/client-access":
		return grantClientAccessOperation
	case "/api/v1/operating/pay":
		return "chargeOperatingFee"
	}
	if rest, ok := strings.CutPrefix(path, "/api/v1/operating/payments/"); ok {
		if id, ok := strings.CutSuffix(rest, "/attach"); ok && id != "" && !strings.Contains(id, "/") {
			return "attachOperatingIntakePayment:" + id
		}
	}
	return ""
}

func calendarIdemRoute(path string) bool {
	return path == "/api/v1/calendar-events" || strings.HasPrefix(path, "/api/v1/calendar-events/")
}

func billingIdemRoute(method, path string) bool {
	return method == http.MethodPost && (path == "/api/v1/payments" || path == "/api/v1/payments/processor-initializations")
}

// errAdoptOwner refuses the whole call for a key another module or person holds.
func errAdoptOwner() error {
	return domain.Forbidden("One of these requests belongs to another module or another person. Nothing was handed over.")
}

// errAdoptBoth refuses the whole call when both people hold a saved request for one key.
func errAdoptBoth() error {
	return domain.Conflict("Both people already hold a saved request for one of these keys. Nothing was handed over.")
}

// adoptIntake moves every saved request in items from one person to p, or none. It holds
// adoptMu from start to finish, through the commit or rollback and the practice store's
// reload after a rollback, so two hand-overs never overlap: the second sees what the first
// committed and nothing else. Inside that it takes each store's own lock, in the order
// those stores' writes take them: the calendar's request lock, then the transaction with
// the core's key locks and billing's key rows, then the practice store's write lock. One
// transaction holds every row, and the audit entry is written only when something moved.
func (a *App) adoptIntake(ctx context.Context, p domain.Principal, from domain.ID, items []*adoptItem) error {
	a.adoptMu.Lock()
	defer a.adoptMu.Unlock()
	keep, err := a.idemKeep(ctx)
	if err != nil {
		return err
	}
	var inCore, inCalendar, inBilling, inPractice []*adoptItem
	var handovers []practice.IdemHandover
	for _, item := range items {
		switch {
		case coreIdemOperation(item.Method, item.Path) != "":
			inCore = append(inCore, item)
		case calendarIdemRoute(item.Path):
			inCalendar = append(inCalendar, item)
		case billingIdemRoute(item.Method, item.Path):
			inBilling = append(inBilling, item)
		default:
			if h, ok := practice.IdemHandoverFor(item.Method, item.Path, item.Key, p.ModuleID); ok {
				inPractice = append(inPractice, item)
				handovers = append(handovers, h)
			}
		}
	}
	if len(inCalendar) > 0 {
		defer a.Calendar.IdemLock()()
	}
	practiceChanged := false
	err = audit.WithTx(ctx, a.Pool, func(ctx context.Context) error {
		if err := a.adoptCoreIdem(ctx, p, from, inCore, keep); err != nil {
			return err
		}
		for _, item := range inCalendar {
			if err := a.adoptCalendarIdem(ctx, p, from, item); err != nil {
				return err
			}
		}
		if err := a.adoptBillingIdem(ctx, p, from, inBilling); err != nil {
			return err
		}
		checked, err := a.Practice.IdemHandoverCheck(ctx, from, p.UserID, handovers)
		if err != nil {
			return err
		}
		move := false
		for i, res := range checked {
			if res.Found {
				inPractice[i].Status, inPractice[i].moved = adoptAdopted, res.Moved
				inPractice[i].contacts, inPractice[i].matters = res.Contacts, res.Matters
				move = move || res.Moved
			}
		}
		if err := a.adoptReadable(ctx, p, items); err != nil {
			return err
		}
		if move {
			practiceChanged = true
			if _, err := a.Practice.HandOverIdem(ctx, from, p.UserID, handovers); err != nil {
				return err
			}
		}
		var moved int
		changed := false
		for _, item := range items {
			if item.moved {
				moved++
				changed = true
			}
		}
		if !changed {
			return nil
		}
		id, err := domain.NewID()
		if err != nil {
			return err
		}
		_, err = a.Audit.Record(ctx, p, audit.Change{
			Entity: "intake_workflow", EntityID: id, Field: "owner", Old: string(from), New: string(p.UserID),
			Reason: "intake.workflow_adopted module=" + p.ModuleID + " requests=" + strconv.Itoa(moved),
		})
		return err
	})
	if err != nil && practiceChanged {
		// The practice store changed in memory and its rows rolled back with the rest.
		a.Practice.Reload(ctx)
	}
	return err
}

// adoptReadable requires that the new person can open every contact and matter the
// adopted answers name.
func (a *App) adoptReadable(ctx context.Context, p domain.Principal, items []*adoptItem) error {
	refuse := domain.Forbidden("You can't open a record that one of these requests made. Nothing was handed over.")
	done := map[domain.ID]bool{}
	for _, item := range items {
		for _, id := range item.contacts {
			if done[id] {
				continue
			}
			done[id] = true
			if _, err := a.Practice.GetContact(ctx, p, id); err != nil {
				return refuse
			}
		}
		for _, id := range item.matters {
			if done[id] {
				continue
			}
			done[id] = true
			if _, err := a.Practice.GetMatter(ctx, p, id); err != nil {
				return refuse
			}
		}
	}
	return nil
}

// answerRecords reads the contact and matter an API answer names.
func answerRecords(answer []byte) (contacts, matters []domain.ID) {
	var doc struct {
		ContactID domain.ID `json:"contact_id"`
		MatterID  domain.ID `json:"matter_id"`
	}
	if json.Unmarshal(answer, &doc) != nil {
		return nil, nil
	}
	if !doc.ContactID.IsZero() {
		contacts = append(contacts, doc.ContactID)
	}
	if !doc.MatterID.IsZero() {
		matters = append(matters, doc.MatterID)
	}
	return contacts, matters
}

// handoverPlan decides one saved request from what each person holds.
type handoverPlan int

const (
	planNone    handoverPlan = iota // neither holds it
	planMove                        // the first person holds it
	planAlready                     // the new person holds it
)

func planHandover(src, dst bool) (handoverPlan, error) {
	switch {
	case src && dst:
		return planNone, errAdoptBoth()
	case src:
		return planMove, nil
	case dst:
		return planAlready, nil
	}
	return planNone, nil
}

// coreIdemRow is one core_idempotency row for an operation and key.
type coreIdemRow struct {
	actor, hash, response string
	status                int
	at                    int64
}

// idemActorParts splits idempotencyActor's value into the person and the module. The
// token after them is empty for a caller acting through a module.
func idemActorParts(actor string) (user domain.ID, module string, ok bool) {
	person, rest, ok := strings.Cut(actor, "|")
	if !ok {
		return "", "", false
	}
	module, _, ok = strings.Cut(rest, "|")
	return domain.ID(person), module, ok
}

func (a *App) coreIdemRows(ctx context.Context, op, key string) ([]coreIdemRow, error) {
	return audit.QueryRows(ctx, audit.Conn(ctx, a.Pool), func(sc audit.RowScanner) (coreIdemRow, error) {
		var row coreIdemRow
		err := sc.Scan(&row.actor, &row.hash, &row.status, &row.response, &row.at)
		return row, err
	}, `SELECT actor, request_hash, status, response, created_at FROM core_idempotency WHERE operation = $1 AND idem_key = $2 ORDER BY actor`, op, key)
}

// adoptCoreIdem moves the answers idempotentTx saved. It takes the advisory lock
// idempotentTx takes on each person's key, so a request still running finishes first and
// is then moved with the rest.
func (a *App) adoptCoreIdem(ctx context.Context, p domain.Principal, from domain.ID, items []*adoptItem, keep time.Duration) error {
	if len(items) == 0 {
		return nil
	}
	tx := audit.Conn(ctx, a.Pool)
	to := p
	src := domain.Principal{UserID: from, ModuleID: p.ModuleID, TokenID: p.TokenID}
	mine := func(row coreIdemRow) (user domain.ID, ok bool) {
		user, module, ok := idemActorParts(row.actor)
		return user, ok && module == p.ModuleID && (user == from || user == p.UserID)
	}
	// Lock every name first, in one order, so two handovers cannot wait on each other.
	names := map[string]bool{}
	for _, item := range items {
		op := coreIdemOperation(item.Method, item.Path)
		names[idemLockName(src, op, item.Key)], names[idemLockName(to, op, item.Key)] = true, true
		rows, err := a.coreIdemRows(ctx, op, item.Key)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if _, ok := mine(row); ok {
				names["togavsu.core_idempotency/"+row.actor+"/"+op+"/"+item.Key] = true
			}
		}
	}
	ordered := make([]string, 0, len(names))
	for name := range names {
		ordered = append(ordered, name)
	}
	sort.Strings(ordered)
	for _, name := range ordered {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::text, 0))`, name); err != nil {
			return err
		}
	}
	now := time.Now().UTC()
	for _, item := range items {
		op := coreIdemOperation(item.Method, item.Path)
		rows, err := a.coreIdemRows(ctx, op, item.Key)
		if err != nil {
			return err
		}
		var held, got *coreIdemRow
		srcMarked, dstMarked := false, false
		for i := range rows {
			row := &rows[i]
			if !domain.FromUnixMicro(row.at).Add(keep).After(now) {
				continue // past retention: the key is free, as idemCheck treats it
			}
			user, ok := mine(*row)
			switch {
			case row.hash == idemHandedOver:
				srcMarked = srcMarked || (ok && user == from)
				dstMarked = dstMarked || (ok && user == p.UserID)
			case !ok:
				return errAdoptOwner()
			case chargeRunning(*row, now):
				return domain.RequestRunning("A card charge for one of these requests is still running. Nothing was handed over. Try again in a moment.")
			case user == from:
				held = row
			default:
				got = row
			}
		}
		plan, err := planHandover(held != nil, got != nil)
		if err != nil {
			return err
		}
		del := func(user domain.ID, marksOnly bool) error {
			q := `DELETE FROM core_idempotency WHERE operation = $1 AND idem_key = $2 AND actor LIKE $3`
			if marksOnly {
				q += ` AND request_hash = '` + idemHandedOver + `'`
			}
			_, err := tx.ExecContext(ctx, q, op, item.Key, likeLiteral(string(user)+"|"+p.ModuleID+"|")+"%")
			return err
		}
		// put replaces a row past retention that is still in the table under the same name.
		put := func(who domain.Principal, hash string, status int, response string, at int64) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO core_idempotency (actor, operation, idem_key, request_hash, status, response, created_at) VALUES ($1,$2,$3,$4,$5,$6,$7)
ON CONFLICT (actor, operation, idem_key) DO UPDATE SET request_hash = EXCLUDED.request_hash, status = EXCLUDED.status, response = EXCLUDED.response, created_at = EXCLUDED.created_at`,
				idempotencyActor(who), op, item.Key, hash, status, response, at)
			return err
		}
		mark := func() error {
			if srcMarked {
				return nil
			}
			return put(src, idemHandedOver, http.StatusConflict, handedOverBody, domain.UnixMicroUTC(now))
		}
		switch plan {
		case planMove:
			if err := del(from, false); err != nil {
				return err
			}
			if err := del(p.UserID, false); err != nil {
				return err
			}
			if err := put(to, held.hash, held.status, held.response, held.at); err != nil {
				return err
			}
			if err := put(src, idemHandedOver, http.StatusConflict, handedOverBody, domain.UnixMicroUTC(now)); err != nil {
				return err
			}
			item.Status, item.moved = adoptAdopted, true
			item.contacts, item.matters = answerRecords([]byte(held.response))
		case planAlready:
			if err := mark(); err != nil {
				return err
			}
			item.Status = adoptAdopted
			item.contacts, item.matters = answerRecords([]byte(got.response))
		default:
			if dstMarked {
				// The new person must be able to send it for the first time.
				if err := del(p.UserID, true); err != nil {
					return err
				}
			}
			if err := mark(); err != nil {
				return err
			}
		}
	}
	return nil
}

// chargeRunning reports whether row is the reservation a card charge (idempotentCharge)
// commits before it calls the processor, young enough that the charge may still be
// running. That charge stores its outcome under the first person's name, so moving the
// row now would lose the outcome.
func chargeRunning(row coreIdemRow, now time.Time) bool {
	var res chargeResponse
	if json.Unmarshal([]byte(row.response), &res) != nil || res.Attempt == "" {
		return false
	}
	return domain.FromUnixMicro(row.at).Add(domain.IntakeAdoptionChargeWait).After(now)
}

// likeLiteral escapes s for a LIKE pattern.
func likeLiteral(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// adoptCalendarIdem moves one answer the calendar saved. The caller holds the calendar's
// request lock, so no request with the key is running.
func (a *App) adoptCalendarIdem(ctx context.Context, p domain.Principal, from domain.ID, item *adoptItem) error {
	holders, err := a.Calendar.IdemHolders(ctx, item.Method, item.Path, item.Key)
	if err != nil {
		return err
	}
	var held, got *calendar.IdemHolder
	var srcMarks, dstMarks []string
	for i := range holders {
		h := &holders[i]
		ok := h.Module == p.ModuleID && (h.User == from || h.User == p.UserID)
		switch {
		case h.Rec.Hash == idemHandedOver:
			if ok && h.User == from {
				srcMarks = append(srcMarks, h.Scope)
			} else if ok {
				dstMarks = append(dstMarks, h.Scope)
			}
		case !ok:
			return errAdoptOwner()
		case h.User == from:
			held = h
		default:
			got = h
		}
	}
	plan, err := planHandover(held != nil, got != nil)
	if err != nil {
		return err
	}
	srcScope := calendar.IdemScope(from, p.TokenID, p.ModuleID, item.Method, item.Path, item.Key)
	dstScope := calendar.IdemScope(p.UserID, p.TokenID, p.ModuleID, item.Method, item.Path, item.Key)
	mark := calendar.IdemRecord{Hash: idemHandedOver, Status: http.StatusConflict, Body: []byte(handedOverBody + "\n")}
	for _, scope := range dstMarks {
		if err := a.Calendar.IdemDelete(ctx, scope); err != nil {
			return err
		}
	}
	switch plan {
	case planMove:
		if err := a.Calendar.IdemDelete(ctx, held.Scope); err != nil {
			return err
		}
		if err := a.Calendar.IdemSet(ctx, dstScope, held.Rec); err != nil {
			return err
		}
		item.Status, item.moved = adoptAdopted, true
		item.contacts, item.matters = answerRecords(held.Rec.Body)
	case planAlready:
		item.Status = adoptAdopted
		item.contacts, item.matters = answerRecords(got.Rec.Body)
	}
	if plan == planMove || len(srcMarks) == 0 {
		return a.Calendar.IdemSet(ctx, srcScope, mark)
	}
	return nil
}

// adoptBillingIdem moves the answers billing saved for payments and processor
// initializations. Billing keeps each under a hash of the person, the module, the route
// and the key, so a key held under another module or person cannot be seen here: it
// reads as not found, and nothing of it moves.
func (a *App) adoptBillingIdem(ctx context.Context, p domain.Principal, from domain.ID, items []*adoptItem) error {
	type pair struct {
		item     *adoptItem
		src, dst string
	}
	pairs := make([]pair, 0, len(items))
	var ids []string
	for _, item := range items {
		pr := pair{item, billing.IdemID(from, p.TokenID, p.ModuleID, item.Method, item.Path, item.Key), billing.IdemID(p.UserID, p.TokenID, p.ModuleID, item.Method, item.Path, item.Key)}
		pairs = append(pairs, pr)
		ids = append(ids, pr.src, pr.dst)
	}
	// Take every id first, in one order, so two handovers cannot wait on each other.
	sort.Strings(ids)
	saved := map[string]billing.IdemSaved{}
	for _, id := range ids {
		got, err := a.Billing.IdemTake(ctx, id)
		if err != nil {
			return err
		}
		saved[id] = got
	}
	for _, pr := range pairs {
		src, dst := saved[pr.src], saved[pr.dst]
		plan, err := planHandover(src.Found, dst.Found)
		if err != nil {
			return err
		}
		switch plan {
		case planMove:
			if err := a.Billing.IdemMove(ctx, pr.dst, src); err != nil {
				return err
			}
			pr.item.Status, pr.item.moved = adoptAdopted, true
			pr.item.contacts, pr.item.matters = answerRecords(src.Answer)
		case planAlready:
			pr.item.Status = adoptAdopted
			pr.item.contacts, pr.item.matters = answerRecords(dst.Answer)
		default:
			if err := a.Billing.IdemClear(ctx, pr.dst); err != nil {
				return err
			}
		}
		if err := a.Billing.IdemMark(ctx, pr.src); err != nil {
			return err
		}
	}
	return nil
}
