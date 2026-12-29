package core

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// SupervisorURL is the supervisor's local API on the Compose network (compose.yaml
// service supervisor, SUPERVISOR_LISTEN :8081). The core reaches it with the bootstrap
// supervisor secret; it never touches the Docker socket (PRD 6).
const SupervisorURL = "http://supervisor:8081"

// ModuleURL is a module container's in-stack address from its id and manifest port: the
// supervisor puts the alias togavsu-mod-{id} on the stack network.
const ModuleURL = "http://togavsu-mod-%s:%d"

// The contact service gives module event delivery the child reads it checks contact
// events with, as Deps.Contacts.
var _ modules.ContactChildReader = (*practice.Service)(nil)

// fileReadableForModule shares the files service's read decision with enqueue.
// Purged rows retain their placement for pending events; missing and hidden files
// never deliver. Normal file APIs still refuse purged records.
func (a *App) fileReadableForModule(ctx context.Context, moduleID string, fileID domain.ID) (bool, error) {
	if a.Files == nil {
		return false, nil
	}
	err := a.Files.CheckEventVisibility(ctx, domain.Principal{Source: domain.SourceService, ModuleID: moduleID}, fileID)
	var api *domain.APIError
	if errors.As(err, &api) && api.Code == domain.CodeNotFound {
		return false, nil
	}
	return err == nil, err
}

// extensions is the module runtime and the marketplace client side of the running core
// (PRD 9 and 10): the trust root, signed installs, permissions, module schemas, include=
// reads and views, domain replacement, framed pages, events, AI calls and alerts.
type extensions struct {
	Modules *modules.Service
	Market  *marketplace.Service
	modH    *modules.Handler
	stop    context.CancelFunc
	done    chan struct{}
}

// openMarketplace wires the marketplace component on the core pool: the firm's trust
// root (trusted local keys and keys published through the marketplace), browsing,
// verified downloads and the flag and pull alerts for installed modules.
func (a *App) openMarketplace(now func() time.Time, hc *http.Client) (*extensions, error) {
	users, ok := a.Users.(marketplace.Users)
	if !ok {
		return nil, errors.New("core: the user store cannot list users")
	}
	x := &extensions{}
	// The marketplace asks the module runtime which modules are installed; the runtime
	// is built next, so the lister reads x.Modules when a check runs.
	installed := installedFunc(func(ctx context.Context) ([]marketplace.InstalledModule, error) {
		if x.Modules == nil {
			return nil, nil
		}
		return x.Modules.InstalledModules(ctx)
	})
	market, err := marketplace.New(marketplace.Deps{DB: a.Pool, Audit: a.Audit, Settings: a.Settings, Users: users, Installed: installed, Now: now,
		HTTP: hc, Logf: log.Printf})
	if err != nil {
		return nil, err
	}
	x.Market = market
	return x, nil
}

// openModules wires the module runtime on the core pool, with the ui's help center,
// widget catalog and sidebar as the places a module shows, the marketplace component as
// its signature check, and the supervisor as its container runtime and backups.
func (x *extensions) openModules(a *App, cfg Config, ui *UI, now func() time.Time) error {
	rt, backups := cfg.ModuleRuntime, cfg.ModuleBackups
	if rt == nil || backups == nil {
		sup := &modules.Supervisor{URL: cfg.SupervisorURL, Secret: cfg.SupervisorSecret, ModuleURL: ModuleURL, Ports: x.port}
		if sup.URL == "" {
			sup.URL = SupervisorURL
		}
		if rt == nil {
			rt = sup
		}
		if backups == nil {
			backups = sup
		}
	}
	svc, err := modules.New(modules.Deps{DB: a.Pool, Key: cfg.Key, Audit: a.Audit, Settings: a.Settings, Matters: a.Practice.Policy.Matters,
		SMSParties: a.Practice.ListParties, ReadInvoice: a.Billing.CheckInvoiceRead, ReadClientTrustEntry: a.Trust.CheckClientTrustEntry, PaymentRecordReadable: a.paymentRecordReadable, PaymentReadable: a.paymentReadableForModule, RecordProcessorPayment: a.recordProcessorReceipt, Phone: a.Practice.GetPhone, Contacts: a.Practice, BooksContactOK: a.booksContactReadableForModule, FileReadable: a.fileReadableForModule, EventDetail: a.moduleEventDetail, Signing: x.Market, Users: a.Users, Tokens: modules.IdentityTokens{Svc: a.Identity}, Help: ui.Help,
		Widgets: ui.Catalog, Nav: ui.Dashboard, Pages: ui.Dashboard, Runtime: rt, Backups: backups, Now: now})
	if err != nil {
		return err
	}
	svc.AIConnections = aiConnections{a}
	svc.AIBaseURLs = cfg.ProviderURLs
	x.Modules = svc
	ui.Dashboard.SetModuleQuickCreates(svc.QuickCreates)
	x.modH = modules.NewHandler(svc, a.moduleCaller)
	x.modH.Idem = a.layoutIdem
	x.modH.Remember = a.rememberLayoutIdem
	x.modH.FirmName = func(ctx context.Context) string {
		v, err := a.Settings.Get(ctx, "firm.name")
		if err != nil {
			return ""
		}
		return v
	}
	return nil
}

type installedFunc func(ctx context.Context) ([]marketplace.InstalledModule, error)

func (f installedFunc) InstalledModules(ctx context.Context) ([]marketplace.InstalledModule, error) {
	return f(ctx)
}

// port is a module's container port from its installed manifest.
func (x *extensions) port(module string) (port int) {
	if x.Modules == nil {
		return port
	}
	if in, err := x.Modules.Installed(context.Background(), module); err == nil {
		port = in.Manifest.Container.Port
	}
	return port
}

// start re-registers enabled modules' widgets and sidebar entries. A demo build
// registers only the modules it runs (modules.Service.Start).
func (x *extensions) start(ctx context.Context) error {
	return x.Modules.Start(ctx)
}

// run starts the event pump and webhook delivery every interval and the marketplace
// alert check. The core calls it once no restore hold keeps users out.
func (x *extensions) run(every time.Duration) {
	if demo.Enabled {
		return
	}
	bg, stop := context.WithCancel(context.Background())
	x.stop, x.done = stop, make(chan struct{})
	x.Market.Start(bg, log.Printf)
	var wg sync.WaitGroup
	wg.Go(func() { x.Modules.Run(bg, every, log.Printf) })
	wg.Go(func() {
		if err := x.Modules.ReleaseStalePins(bg); err != nil && bg.Err() == nil {
			log.Printf("modules: release stale backup pins: %v", err)
		}
	})
	go func() {
		wg.Wait()
		close(x.done)
	}()
}

func (x *extensions) close() {
	if x == nil || x.stop == nil {
		return
	}
	x.stop()
	<-x.done
}

// moduleCaller is the module routes' caller: the same memoized authentication as every
// core route (session with CSRF on writes, or a bearer token held to the route's
// contract scopes). The module handler applies a context token itself.
// CORE-32: a public-page step credential is limited to public_operations here too
// (contract calls, secrets, mail, and other module-handler routes never reach principal).
// Approved install scopes still apply via Handler.scoped (CU2-01).
func (a *App) moduleCaller(r *http.Request) (modules.Caller, error) {
	c, err := a.caller(r)
	if err != nil {
		return modules.Caller{}, err
	}
	if err := a.refusePublicStepOutsideOps(r, c.Principal); err != nil {
		return modules.Caller{}, err
	}
	return modules.Caller{Principal: c.Principal, Scopes: c.Scopes, Bearer: bearerOf(r) != ""}, nil
}

func bearerOf(r *http.Request) string {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return strings.TrimSpace(token)
}

// delegate applies a module's context token: a module calling with its own token and the
// signed context of the user looking at its frame runs as that user, so roles, client scope and
// attorney-only redaction are the viewer's (PRD 9.4). Without the header p is unchanged.
func (a *App) delegate(r *http.Request, p domain.Principal) (domain.Principal, error) {
	tok := r.Header.Get(modules.ContextHeader)
	if tok == "" || a.ext == nil {
		return p, nil
	}
	return a.ext.Modules.Delegate(r.Context(), p, tok)
}

// extend wraps h in the module runtime's domain-replacement router and include= reader,
// so a module switched in for calendar, time or trust takes those screens and APIs and
// an include= read adds module rows the caller may see. A replaceable domain is resolved
// once: passwordChangeGate runs first, a replaced request clears the core's own gates
// (gateReplaced), every such request passes the client staff-screen gate, and Router
// forwards that same module.
func (a *App) extend(h http.Handler) http.Handler {
	if a.ext == nil {
		return h
	}
	routed := a.ext.Modules.Router(a.principal, a.ext.modH.Include(h))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/m/") && r.Method == http.MethodGet {
			if c, err := a.caller(r); err == nil && c.CSRFToken != "" {
				r = r.WithContext(modules.WithFrameSessionCSRF(r.Context(), a.Identity.FrameCSRF(c.Principal.SessionID, frameModuleID(r.URL.Path))))
			}
		}
		// Cookie-authenticated frame writes must honor the same session-bound
		// CSRF result as core writes. Opaque frames without cookies keep their
		// module context credential; the module verifies that credential.
		if strings.HasPrefix(r.URL.Path, "/m/") && !safeMethod(r.Method) {
			if _, err := r.Cookie(sessionCookie); err == nil {
				if _, err := a.caller(r); err != nil {
					writeErr(w, err)
					return
				}
			}
		}
		if d := modules.DomainOf(r.URL.Path); d != "" {
			module, err := a.ext.Modules.Replacement(r.Context(), d)
			if err != nil {
				log.Printf("modules: replacement lookup for %s: %v", d, err)
				module = ""
			}
			r = r.WithContext(modules.WithResolvedReplacement(r.Context(), d, module))
			r = memoCaller(r)
			// passwordChangeGate runs before the staff-screen 404 and before
			// Router can forward, including when this lookup found no replacement.
			if a.holdPasswordChange(w, r) {
				return
			}
			if module != "" {
				if !a.gateReplaced(w, r) {
					return
				}
			}
			// The client staff-screen gate runs for every replaceable-domain
			// request before Router can forward, including when this lookup
			// found no replacement.
			if a.refuseClientStaffScreen(w, r) {
				return
			}
		}
		routed.ServeHTTP(w, r)
	})
}

// gateReplaced holds a request for a module-replaced domain to the gates every core route
// has: first-run setup, sign-in (a signed-out browser screen goes to /login, an API call
// gets 401), CSRF on cookie writes and a bearer token's contract scopes. It writes the
// core's answer and reports false when the request may not go on. The iCal feed keeps
// its own credential, the secret in its path, as the core's feed route does.
func (a *App) gateReplaced(w http.ResponseWriter, r *http.Request) bool {
	ok, err := a.Ready(r.Context())
	if err != nil {
		writeErr(w, err)
		return false
	}
	api := strings.HasPrefix(r.URL.Path, "/api/")
	if !ok {
		if api {
			writeErr(w, &domain.APIError{Code: "setup_required", Message: "first-run setup is not complete"})
		} else {
			http.Redirect(w, r, "/setup", http.StatusSeeOther)
		}
		return false
	}
	if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/ical/") {
		return true
	}
	if _, err := a.principal(r); err != nil {
		if !api && safeMethod(r.Method) && status(err) == http.StatusUnauthorized {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return false
		}
		writeErr(w, err)
		return false
	}
	return true
}

// matterPanels is what the matter screen shows from enabled modules: each matter tab as a
// sandboxed frame page, each declared matter item (panel or action) through the same
// framed page, and each extension's rows for this matter through the same
// include= read the API serves, as the viewer.
func (a *App) matterPanels(r *http.Request, p domain.Principal, matter domain.ID) ([]practice.ModulePanel, error) {
	if a.ext == nil {
		return nil, nil
	}
	mods, err := a.ext.Modules.Enabled(r.Context())
	if err != nil {
		return nil, err
	}
	var out []practice.ModulePanel
	for _, in := range mods {
		var names []string
		for _, e := range in.Manifest.Data.Extends {
			if e.Record == "matter" {
				names = append(names, in.ID+"."+e.Name)
			}
		}
		var rows []practice.ModuleRow
		if len(names) > 0 {
			got, err := a.ext.Modules.Include(r.Context(), p, nil, "matter", []domain.ID{matter}, names)
			if err != nil {
				return nil, err
			}
			for _, name := range names {
				for _, row := range got[matter][name] {
					rows = append(rows, moduleRow(name, row))
				}
			}
		}
		var tabs []practice.ModuleTab
		for _, t := range in.Manifest.Tabs {
			if t.Placement == "matter" {
				tabs = append(tabs, practice.ModuleTab{Title: t.Title,
					Path: "/modules/" + url.PathEscape(in.ID) + "/tabs/" + url.PathEscape(t.ID) + "?matter_id=" + url.QueryEscape(string(matter))})
			}
		}
		var items []practice.ModuleItem
		for _, it := range in.Manifest.MatterItems {
			corePath := modules.MatterItemPage(url.PathEscape(in.ID), url.PathEscape(it.ID)) + "?matter_id=" + url.QueryEscape(string(matter))
			item := practice.ModuleItem{ID: it.ID, Kind: it.Kind, Title: it.Title, Path: corePath}
			// Panels are framed on the matter page itself (CORE-09): module /m/ URL inside
			// the staff sandbox, with module-bridge.js on the matter page so refresh/navigate
			// keep the session cookie and can assign top.location.
			if it.Kind == "panel" {
				tok, err := a.ext.Modules.IssueContext(r.Context(), p, in.ID, matter)
				if err != nil {
					return nil, err
				}
				item.Path = modules.FramePath(in.ID, it.Path, tok.Token, url.Values{"matter_id": {string(matter)}})
				item.ContextTokenURL = modules.MatterItemPage(url.PathEscape(in.ID), url.PathEscape(it.ID)) + "/context-token?matter_id=" + url.QueryEscape(string(matter))
			}
			items = append(items, item)
		}
		if len(rows) == 0 && len(tabs) == 0 && len(items) == 0 {
			continue
		}
		out = append(out, practice.ModulePanel{Module: in.ID, Name: in.Manifest.Name, Tabs: tabs, Items: items, Rows: rows})
	}
	return out, nil
}

func moduleRow(name string, row modules.Row) practice.ModuleRow {
	keys := make([]string, 0, len(row))
	for k := range row {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := practice.ModuleRow{Extension: name}
	for _, k := range keys {
		out.Fields = append(out.Fields, practice.ModuleField{Name: k, Value: row[k]})
	}
	return out
}

// recordProcessorReceipt receives only a locked, approved broker receipt. Reuse
// practice visibility before the trusted billing sink. The receipt binding and billing/audit/event rows commit together.
func (a *App) recordProcessorReceipt(ctx context.Context, p domain.Principal, in modules.ProcessorPaymentRecord, provider string, result modules.ProcessorPaymentResult, existing json.RawMessage) (json.RawMessage, error) {
	p.Roles = []domain.Role{domain.RoleStaff}
	if !in.MatterID.IsZero() {
		if _, err := a.Practice.GetMatter(ctx, p, in.MatterID); err != nil {
			return nil, err
		}
	}
	if _, err := a.Practice.GetContact(ctx, p, in.ContactID); err != nil {
		return nil, err
	}
	if len(existing) > 0 {
		return existing, nil
	}
	return a.Billing.RecordApprovedOperatingPayment(ctx, p, billing.PaymentInput{MatterID: in.MatterID, ContactID: in.ContactID, AmountCents: result.AmountCents, Destination: result.Destination, Method: "card", Status: billing.PayCompleted, ReferenceNumber: result.ReferenceNumber, Source: provider})
}

func (a *App) paymentRecordReadable(ctx context.Context, p domain.Principal, id domain.ID) (bool, error) {
	return a.Billing.PaymentEventReadable(ctx, p, domain.Event{RecordType: "payment", RecordID: id})
}

func (a *App) paymentReadableForModule(ctx context.Context, module string, ev domain.Event) (bool, error) {
	return a.Billing.PaymentEventReadable(ctx, domain.Principal{ModuleID: module, Source: domain.SourceService, Roles: []domain.Role{domain.RoleAccountant}}, ev)
}

func frameModuleID(path string) string {
	id, _, _ := strings.Cut(strings.TrimPrefix(path, "/m/"), "/")
	return id
}
