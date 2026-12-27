package core

import (
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// modulesAdmin is the Modules and marketplace admin tab (dashboard.ModulesAdmin) over the
// module runtime and the marketplace component. Every call goes through those services,
// which require an admin, so the tab can do nothing the API would refuse.
type modulesAdmin struct{ x *extensions }

// adminModule is one installed module on the tab.
type adminModule struct {
	modules.View
	Replaces   string
	Undecided  bool
	Settings   []modules.SettingValue
	HasNetwork bool
	HasBanner  bool
	// NotLinked names the services the module uses that no linked module provides.
	NotLinked []string
}

// linkGroup is one module and the services it can use from others.
type linkGroup struct {
	ID, Name string
	Rows     []modules.ContractLinkOption
}

// marketListing is one browsable marketplace listing on the tab, with the install /
// update / installed state for the firm's current modules.
type marketListing struct {
	marketplace.Listing
	// Action is install, update, installed or installed_newer; in the public demo,
	// browse for a listing a visitor can look at but not install.
	Action           string
	InstalledVersion string
	Startup          string
}

// modulesPanel is the tab's data.
type modulesPanel struct {
	Modules     []adminModule
	Domains     []modules.DomainHandler
	Candidates  map[string][]string
	Keys        []marketplace.LocalKey
	Alerts      []marketplace.ModuleAlert
	Check       marketplace.CheckStatus
	CheckError  string
	Query       string
	Listings    []marketListing
	BrowseError string
	// Links are the modules that use other modules' services, each with the modules it
	// uses or could use (CORE-31). Ready are the links the last action made possible.
	Links []linkGroup
	Ready []modules.ContractLinkOption
	// BannerOrder is the current modules.staff_banner_order value for the Modules tab form.
	BannerOrder []string
	Banners     []modules.StaffBannerView
	// Address is modules.marketplace_address as stored.
	Address string
	// Unreachable is true when the address is the placeholder, refused or the
	// marketplace could not be reached; the card shows the settings link instead of
	// raw errors.
	Unreachable bool
	// ComposeHTTP is true when Address is plain http to togavsu-marketplace.
	ComposeHTTP bool
	// Demo is true on a demo build, which browses the host's catalog folder.
	Demo bool
}

// Panel opens the tab. Opening it runs the marketplace flag and pull check (PRD 10.5);
// a marketplace that can't be reached is reported on the tab, not as a failed page.
func (m modulesAdmin) Panel(r *http.Request, p domain.Principal) (any, error) {
	ctx := r.Context()
	var v modulesPanel
	alerts, status, err := m.x.Market.OpenModulesScreen(ctx, p)
	if err != nil {
		if isForbidden(err) {
			return nil, err
		}
		v.CheckError = err.Error()
		if alerts, err = m.x.Market.Alerts(ctx, p); err != nil {
			return nil, err
		}
		if status, err = m.x.Market.Status(ctx, p); err != nil {
			return nil, err
		}
	}
	v.Alerts, v.Check = alerts, status
	views, err := m.x.Modules.List(ctx, p)
	if err != nil {
		return nil, err
	}
	v.Candidates = map[string][]string{}
	installed := map[string]string{}
	startup := map[string]string{}
	for _, mv := range views {
		row := adminModule{View: mv}
		if mv.Replaces != nil {
			row.Replaces = *mv.Replaces
			if mv.Status == modules.StatusInstalled && mv.Enabled {
				v.Candidates[row.Replaces] = append(v.Candidates[row.Replaces], mv.ID)
			}
		}
		for _, perm := range mv.Permissions {
			if perm.Network != nil {
				row.HasNetwork = true
			}
			if perm.Decision == "pending" {
				row.Undecided = true
			}
		}
		if in, err := m.x.Modules.Installed(ctx, mv.ID); err == nil && in != nil {
			row.HasBanner = in.Manifest.StaffBanner != nil
		}
		if mv.Status == modules.StatusInstalled || mv.Status == modules.StatusDisabled {
			if row.Settings, err = m.x.Modules.ModuleSettings(ctx, p, nil, false, mv.ID); err != nil {
				return nil, err
			}
		}
		if mv.Status != modules.StatusRemoved && mv.Status != modules.StatusCancelled {
			installed[mv.ID] = mv.Version
			startup[mv.ID] = mv.Startup
		}
		v.Modules = append(v.Modules, row)
	}
	if v.Domains, err = m.x.Modules.DomainHandlers(ctx, p); err != nil {
		return nil, err
	}
	if v.Keys, err = m.x.Market.Keys(ctx, p); err != nil {
		return nil, err
	}
	options, err := m.x.Modules.ContractLinkOptions(ctx, p)
	if err != nil {
		return nil, err
	}
	v.addLinks(options, r.URL.Query().Get(dashboard.ModulesReadyParam))
	if v.Banners, err = m.x.Modules.ListStaffBanners(ctx); err != nil {
		return nil, err
	}
	for _, b := range v.Banners {
		v.BannerOrder = append(v.BannerOrder, b.ModuleID)
	}
	v.Query = strings.TrimSpace(r.URL.Query().Get("q"))
	v.Address = strings.TrimSpace(m.x.Market.Address(ctx))
	v.ComposeHTTP = marketplace.IsComposeMarketplaceHTTP(v.Address)
	if demo.Enabled {
		// A demo build browses its own catalog folder, not the address.
		v.Address, v.ComposeHTTP, v.Demo = demoCatalogAddress, false, true
	} else if _, err := marketplace.BaseURL(v.Address); err != nil {
		v.Unreachable = true
		return v, nil
	}
	ls, err := m.x.Market.Listings(ctx, p, v.Query)
	if err != nil {
		if isForbidden(err) {
			return nil, err
		}
		if marketplaceUnreachable(err) {
			v.Unreachable = true
		} else {
			v.BrowseError = browsePlain(err)
		}
		return v, nil
	}
	for _, l := range ls {
		row := marketListing{Listing: l, Action: "install"}
		if demo.Enabled && !demo.VisitorInstallable(l.ID) {
			row.Action = "browse"
		}
		if ver, ok := installed[l.ID]; ok {
			row.InstalledVersion = ver
			row.Startup = startup[l.ID]
			if row.Startup == modules.StartupPending {
				row.Action = "pending_approval"
			} else {
				switch {
				case ver == l.Version:
					row.Action = "installed"
				case marketplace.NewerVersion(l.Version, ver):
					row.Action = "update"
				default:
					// Installed version is newer than the listed one: never offer a downgrade.
					row.Action = "installed_newer"
				}
			}
		}
		v.Listings = append(v.Listings, row)
	}
	return v, nil
}

// addLinks puts the link options on the panel, grouped by the module that uses the
// service, with the ready ones that involve changed at the top of the tab.
func (v *modulesPanel) addLinks(options []modules.ContractLinkOption, changed string) {
	type use struct{ module, contract string }
	linked := map[use]bool{}
	for _, o := range options {
		if o.State == modules.LinkLinked {
			linked[use{o.ConsumerID, o.Contract}] = true
		}
		if o.State == modules.LinkReady && (o.ConsumerID == changed || o.ProviderID == changed) {
			v.Ready = append(v.Ready, o)
		}
		at := slices.IndexFunc(v.Links, func(g linkGroup) bool { return g.ID == o.ConsumerID })
		if at < none {
			at = len(v.Links)
			v.Links = append(v.Links, linkGroup{ID: o.ConsumerID, Name: o.ConsumerName})
		}
		v.Links[at].Rows = append(v.Links[at].Rows, o)
	}
	for i := range v.Modules {
		for _, o := range options {
			phrase := modules.ContractPhrase(o.Contract)
			if o.ConsumerID == v.Modules[i].ID && !linked[use{o.ConsumerID, o.Contract}] && !slices.Contains(v.Modules[i].NotLinked, phrase) {
				v.Modules[i].NotLinked = append(v.Modules[i].NotLinked, phrase)
			}
		}
	}
}

// demoCatalogAddress stands in for the marketplace address on a demo build's tab.
const demoCatalogAddress = "the public demo's own catalog (no internet)"

func marketplaceUnreachable(err error) bool {
	var me *marketplace.Error
	if errors.As(err, &me) {
		return me.Code == "marketplace_unconfigured" || me.Code == "unavailable"
	}
	return errors.Is(err, marketplace.ErrNotConfigured) || errors.Is(err, marketplace.ErrUnavailable)
}

func browsePlain(err error) string {
	var me *marketplace.Error
	if errors.As(err, &me) && me.Message != "" {
		return me.Message
	}
	return "Togavsu couldn't search the marketplace. Try again later."
}

func isForbidden(err error) bool {
	api, ok := err.(*domain.APIError)
	return ok && api.Code == domain.CodeForbidden
}

// Act runs one tab form. It names the module after an install, an update, a permission
// decision or turning it on, since that can make it ready to link.
func (m modulesAdmin) Act(r *http.Request, p domain.Principal, action string) (notice, module string, err error) {
	module = r.FormValue("module_id")
	switch action {
	case "install", "install-listing":
		return m.install(r, p, action)
	case "permissions", "enable", "retry", "update":
	default:
		module = ""
	}
	notice, err = m.act(r, p, action)
	return notice, module, err
}

func (m modulesAdmin) install(r *http.Request, p domain.Principal, action string) (notice, module string, err error) {
	ctx := r.Context()
	var v modules.View
	if action == "install" {
		raw, err := packageFile(r)
		if err != nil {
			return "", "", err
		}
		if v, err = m.x.Modules.Install(ctx, p, raw); err != nil {
			return "", "", err
		}
	} else {
		listingID := r.FormValue("listing_id")
		name := listingID
		if l, err := m.x.Market.Listing(ctx, p, listingID); err == nil && l.Name != "" {
			name = l.Name
		}
		if v, err = m.x.Modules.InstallFromMarketplace(ctx, p, listingID, r.FormValue("version")); err != nil {
			return "", "", installPlain(name, err, false)
		}
	}
	if v.Startup == modules.StartupPending || v.Status == modules.StatusAwaiting {
		return v.Name + " is pending approval. Approve or decline its permissions below.", v.ID, nil
	}
	return v.Name + " is installed. Approve or decline its permissions below.", v.ID, nil
}

func (m modulesAdmin) act(r *http.Request, p domain.Principal, action string) (string, error) {
	ctx := r.Context()
	id := r.FormValue("module_id")
	svc := m.x.Modules
	switch action {
	case "permissions":
		v, err := svc.Get(ctx, p, id)
		if err != nil {
			return "", err
		}
		var ds []modules.Decision
		for _, perm := range v.Permissions {
			if d := r.FormValue("scope:" + perm.Scope); d != "" {
				ds = append(ds, modules.Decision{Scope: perm.Scope, Decision: d})
			}
		}
		v, err = svc.DecidePermissions(ctx, p, id, ds)
		if err != nil {
			return "", err
		}
		if v.Status == modules.StatusCancelled {
			return v.Name + " wasn't installed because a required permission was declined.", nil
		}
		if v.Startup == modules.StartupFailed {
			if v.LastError != "" {
				return v.Name + " permissions saved, but it didn't start: " + v.LastError, nil
			}
			return v.Name + " permissions saved, but it didn't start.", nil
		}
		if v.Startup == modules.StartupStarting {
			return v.Name + " permissions saved. It is starting.", nil
		}
		if v.Startup == modules.StartupRunning {
			return v.Name + " permissions saved. It is running.", nil
		}
		return v.Name + " permissions saved.", nil
	case "retry":
		v, err := svc.Enable(ctx, p, id)
		if err != nil {
			return "", err
		}
		if v.Startup == modules.StartupFailed {
			if v.LastError != "" {
				return "", domain.Conflict(v.LastError)
			}
			return "", domain.Conflict(v.Name + " didn't start.")
		}
		if v.Startup == modules.StartupStarting {
			return v.Name + " is starting.", nil
		}
		if v.Startup == modules.StartupRunning {
			return v.Name + " is running.", nil
		}
		return v.Name + " is " + v.Startup + ".", nil
	case "report":
		answer, err := svc.Report(ctx, p, id, r.FormValue("reason"))
		if err != nil {
			return "", err
		}
		if message, ok := answer["message"].(string); ok && strings.TrimSpace(message) != "" {
			return message, nil
		}
		if hidden, _ := answer["hidden"].(bool); hidden {
			return "Report sent. The listing is hidden while the marketplace rescans it.", nil
		}
		if answer["status"] == "received_protected" {
			return "Report sent. This version passed a recent report rescan, so it stays listed.", nil
		}
		return "The marketplace accepted your report.", nil
	case "enable":
		v, err := svc.Enable(ctx, p, id)
		if err != nil {
			return "", err
		}
		if v.LastError != "" {
			return "", domain.Conflict(v.LastError)
		}
		return v.Name + " is enabled.", nil
	case "disable":
		v, err := svc.Disable(ctx, p, id)
		if err != nil {
			return "", err
		}
		return v.Name + " is disabled.", nil
	case "update":
		var res modules.UpdateResult
		var err error
		name := id
		if ver := strings.TrimSpace(r.FormValue("version")); ver != "" {
			if l, lerr := m.x.Market.Listing(ctx, p, id); lerr == nil && l.Name != "" {
				name = l.Name
			}
			res, err = svc.UpdateFromMarketplace(ctx, p, id, ver)
		} else {
			raw, ferr := packageFile(r)
			if ferr != nil {
				return "", ferr
			}
			res, err = svc.Update(ctx, p, id, raw)
		}
		if err != nil {
			if strings.TrimSpace(r.FormValue("version")) != "" {
				return "", installPlain(name, err, true)
			}
			return "", err
		}
		return res.Module.Name + " update: " + strings.ReplaceAll(res.Outcome, "_", " ") + ".", nil
	case "uninstall":
		v, err := svc.Uninstall(ctx, p, id, modules.UninstallInput{Data: r.FormValue("data"), Confirmation: r.FormValue("confirmation")})
		if err != nil {
			return "", err
		}
		return v.Name + " is removed.", nil
	case "settings":
		values := map[string]string{}
		for k, vs := range r.PostForm {
			if key, ok := strings.CutPrefix(k, "setting:"); ok && len(vs) > 0 {
				values[key] = vs[0]
			}
		}
		if _, err := svc.SetModuleSettings(ctx, p, id, values); err != nil {
			return "", err
		}
		return "Module settings saved.", nil
	case "domain":
		h, err := svc.SwitchDomain(ctx, p, r.FormValue("domain"), r.FormValue("module_id"))
		if err != nil {
			return "", err
		}
		return h.Domain + " is handled by " + h.Handler + ".", nil
	case "key-add":
		name, pem := r.FormValue("name"), r.FormValue("public_key_pem")
		k, err := m.x.Market.CreateKey(ctx, p, marketplace.KeyInput{Name: &name, PublicKeyPEM: &pem})
		if err != nil {
			return "", err
		}
		return "Trusted key " + k.Name + " added.", nil
	case "key-restore":
		if _, err := m.x.Market.RestoreKey(ctx, p, domain.ID(r.FormValue("key_id"))); err != nil {
			return "", err
		}
		return "Built-in trusted key restored.", nil
	case "key-delete":
		if err := m.x.Market.DeleteKey(ctx, p, domain.ID(r.FormValue("key_id"))); err != nil {
			return "", err
		}
		return "Trusted key removed.", nil
	case "contract-link":
		link, err := svc.LinkContract(ctx, p, modules.ContractLinkWrite{
			Contract: r.FormValue("contract"), ConsumerID: r.FormValue("consumer_id"), ProviderID: r.FormValue("provider_id"),
		})
		if err != nil {
			return "", err
		}
		return "Linked for " + modules.ContractPhrase(link.Contract) + ".", nil
	case "contract-unlink":
		if err := svc.UnlinkContract(ctx, p, r.FormValue("link_id")); err != nil {
			return "", err
		}
		return "Unlinked.", nil
	case "banner-order":
		order := strings.FieldsFunc(r.FormValue("order"), func(r rune) bool { return r == ',' || r == ' ' })
		if err := svc.SetStaffBannerOrder(ctx, p, order); err != nil {
			return "", err
		}
		return "Banner order saved.", nil
	}
	return "", domain.NotFound("action")
}

// installPlain turns a marketplace or module install/update failure into one plain
// sentence naming the module, for the tab's alert (never raw error text).
func installPlain(name string, err error, update bool) error {
	if name == "" {
		name = "That module"
	}
	done := "installed"
	generic := name + " could not be installed from the marketplace."
	if update {
		done = "updated"
		generic = name + " could not be updated from the marketplace."
	}
	msg := generic
	var me *marketplace.Error
	if errors.As(err, &me) {
		switch me.Code {
		case "yanked":
			if update {
				msg = name + " was pulled from the marketplace and can't be updated from there."
			} else {
				msg = name + " was pulled from the marketplace and can't be installed from there."
			}
		case "unsigned_module", "tampered_module":
			msg = name + " failed its signature check and wasn't " + done + "."
		case "marketplace_unconfigured", "unavailable":
			msg = name + " could not be " + done + " because the marketplace isn't reachable."
		}
		return &domain.APIError{Code: me.Code, Message: msg}
	}
	var api *domain.APIError
	if errors.As(err, &api) {
		switch api.Code {
		case modules.CodeUnsigned, modules.CodeTampered:
			msg = name + " failed its signature check and wasn't " + done + "."
		case domain.CodeConflict:
			if !update {
				msg = name + " is already installed; update it instead."
			}
		case modules.CodeMigration:
			msg = name + " could not be " + done + " because its database migration was refused."
		case modules.CodeDeclined:
			msg = name + " could not be " + done + " because a required permission was declined."
		}
		return &domain.APIError{Code: api.Code, Message: msg, Field: api.Field}
	}
	return &domain.APIError{Code: "unavailable", Message: msg}
}

// packageFile reads the form's package upload. The route capped the body already.
func packageFile(r *http.Request) ([]byte, error) {
	f, _, err := r.FormFile("package")
	if err != nil {
		return nil, domain.Invalid("package", "choose the signed module package file")
	}
	defer f.Close()
	raw, err := io.ReadAll(f)
	if err != nil {
		return nil, domain.Invalid("package", "the upload is unreadable")
	}
	return raw, nil
}
