package core

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

// The Modules tab's cards, each module's own page, and the page that asks for one yes
// before anything is installed. Panel (modules_admin.go) is what is left behind Advanced.

// What a module's card and page say it is doing.
const (
	stateRunning  = "running"
	stateBusy     = "installing"
	stateWaiting  = "waiting"
	stateApproval = "approval"
	stateFinish   = "unfinished"
	stateFailed   = "failed"
	stateOff      = "off"
	stateAdd      = "available"
)

var stateLabels = map[string]string{
	stateRunning: "Running", stateBusy: "Installing", stateWaiting: "Waiting its turn", stateApproval: "Needs approval",
	stateFinish: "Install not finished", stateFailed: "Failed", stateOff: "Off", stateAdd: "Not installed",
}

// doing says what a running setup is doing with a module, by its action.
var doing = map[string]string{modules.SetupInstall: "Installing", modules.SetupApprove: "Installing", modules.SetupFinish: "Installing",
	modules.SetupUpdate: "Updating", modules.SetupStart: "Starting"}

// moduleCard is one module on the tab.
type moduleCard struct {
	ID, Name, Summary, Version string
	State, Label               string
	// Doing is what a busy module's page and card say it is doing: Installing, Updating.
	Doing string
	// Note is one line under the summary: what went wrong, or what is left to set up.
	// Detail is the error as the software gave it, for whoever has to look into it.
	Note, Detail string
	HelpPath     string // the guide's page on what went wrong, when it has one
	// NewVersion is the marketplace's version when it is newer.
	NewVersion string
	Flagged    string
	// Author is who published one that isn't installed.
	Author string
	// BrowseOnly is true for a module the public demo shows but can't install.
	BrowseOnly bool
}

// Busy is true while the module's install, update or start is still to finish.
func (c moduleCard) Busy() bool { return c.State == stateBusy || c.State == stateWaiting }

// moduleCards is the tab's own modules and how far a running setup is.
type moduleCards struct {
	Cards []moduleCard
	Busy  bool
	// Done of Total and Now describe the setup under way.
	Done, Total int
	Now         string
	// Waiting are the modules that wait for a yes, approved and cut off alike.
	Waiting []string
	// Failed counts the modules that didn't start.
	Failed int
}

// modulesHome is the Modules tab.
type modulesHome struct {
	moduleCards
	Available   []moduleCard
	Updates     []string
	Query       string
	Unreachable bool
	BrowseError string
	Address     string
	CheckError  string
	Demo        bool
}

// WaitingURL asks for one yes to every module that waits for it.
func (c moduleCards) WaitingURL() string { return setupURL(c.Waiting...) }

// UpdateURL asks for one yes to every newer version.
func (h modulesHome) UpdateURL() string { return setupURL(h.Updates...) }

func (m modulesAdmin) jobs(p domain.Principal) (map[string]modules.SetupJob, []modules.SetupJob, error) {
	list, err := m.x.Modules.SetupJobs(p)
	byID := map[string]modules.SetupJob{}
	for _, j := range list {
		byID[j.ID] = j
	}
	return byID, list, err
}

// cardFor says what one present module is doing.
func (m modulesAdmin) cardFor(ctx context.Context, p domain.Principal, v modules.View, job modules.SetupJob) (moduleCard, error) {
	c := moduleCard{ID: v.ID, Name: v.Name, Version: v.Version}
	in, err := m.x.Modules.Manifest(ctx, p, v.ID)
	if err != nil {
		return c, err
	}
	c.Summary = in.Summary()
	switch {
	case job.State == modules.JobRunning:
		c.State, c.Doing = stateBusy, doing[job.Action]
	case job.State == modules.JobWaiting:
		c.State = stateWaiting
	case v.Status == modules.StatusAwaiting:
		c.State = stateFinish
		if slices.ContainsFunc(v.Permissions, func(pv modules.PermissionView) bool { return pv.Decision == "pending" }) {
			c.State = stateApproval
		}
		if job.State == modules.JobFailed {
			c.Note, c.Detail = "The install didn't finish. Click the button to pick it up where it stopped.", job.Message
		}
	case v.Startup == modules.StartupFailed:
		c.State, c.Note, c.Detail = stateFailed, "It didn't start. Your records are safe. Try again; if it keeps failing, use Report a problem.", v.LastError
	case v.Startup == modules.StartupStarting:
		c.State, c.Doing = stateBusy, doing[modules.SetupStart]
	case !v.Enabled:
		c.State = stateOff
	default:
		c.State = stateRunning
		if v.LastError != "" {
			c.Note, c.Detail = "It's running, but its last start had a problem.", v.LastError
		} else if v.BackupPaused != nil {
			c.State, c.Note, c.Detail = stateFailed, "It stopped saving after a backup. Try again to get it going.", v.BackupPaused.Error
			c.HelpPath = "/help/topics/admin-module-reconnect"
		} else if values, err := m.x.Modules.ModuleSettings(ctx, p, nil, false, v.ID); err == nil {
			if left := modules.NewSettingsForm(v.ID, values, nil, nil).Missing; left > none {
				c.Note = "Not set up yet: " + strconv.Itoa(left) + " settings to fill in."
				if left == none+1 {
					c.Note = "Not set up yet: 1 setting to fill in."
				}
			}
		}
	}
	if c.State == stateRunning && job.State == modules.JobFailed {
		c.Note, c.Detail = "The last change didn't finish.", job.Message
	}
	c.Label = stateLabels[c.State]
	if c.Doing != "" {
		c.Label = c.Doing
	}
	return c, nil
}

// Cards are the modules this firm has, in name order, with any setup under way.
func (m modulesAdmin) Cards(r *http.Request, p domain.Principal) (any, error) {
	return m.cards(r.Context(), p)
}

func (m modulesAdmin) cards(ctx context.Context, p domain.Principal) (moduleCards, error) {
	var out moduleCards
	views, err := m.x.Modules.List(ctx, p)
	if err != nil {
		return out, err
	}
	byID, list, err := m.jobs(p)
	if err != nil {
		return out, err
	}
	for _, v := range views {
		c, err := m.cardFor(ctx, p, v, byID[v.ID])
		if err != nil {
			return out, err
		}
		delete(byID, v.ID)
		out.Cards = append(out.Cards, c)
	}
	// A module still waiting to be downloaded has no row of its own yet.
	for _, j := range list {
		if _, left := byID[j.ID]; !left || j.State == modules.JobDone {
			continue
		}
		c := moduleCard{ID: j.ID, Name: j.Name, Version: j.Version, Summary: modules.CatalogFor(j.ID).Summary, State: stateWaiting}
		switch j.State {
		case modules.JobRunning:
			c.State = stateBusy
		case modules.JobFailed:
			c.State, c.Note, c.Detail = stateFailed, "Togavsu couldn't get it. Try again.", j.Message
		}
		c.Label = stateLabels[c.State]
		out.Cards = append(out.Cards, c)
	}
	slices.SortStableFunc(out.Cards, func(a, b moduleCard) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	for _, c := range out.Cards {
		out.Busy = out.Busy || c.Busy()
		switch c.State {
		case stateApproval, stateFinish:
			out.Waiting = append(out.Waiting, c.ID)
		case stateFailed:
			out.Failed++
		}
	}
	for _, j := range list {
		out.Total++
		switch j.State {
		case modules.JobRunning:
			out.Now, out.Busy = doing[j.Action]+" "+j.Name, true
		case modules.JobWaiting:
			out.Busy = true
		default:
			out.Done++
		}
	}
	return out, nil
}

// Home is the Modules tab: this firm's modules and the ones it could add.
func (m modulesAdmin) Home(r *http.Request, p domain.Principal) (any, error) {
	ctx := r.Context()
	v := modulesHome{Demo: demo.Enabled, Query: strings.TrimSpace(r.URL.Query().Get("q")), Address: strings.TrimSpace(m.x.Market.Address(ctx))}
	// Opening the tab runs the marketplace flag and pull check (PRD 10.5).
	if _, _, err := m.x.Market.OpenModulesScreen(ctx, p); err != nil {
		if isForbidden(err) {
			return nil, err
		}
		v.CheckError = err.Error()
	}
	var err error
	if v.moduleCards, err = m.cards(ctx, p); err != nil {
		return nil, err
	}
	if !demo.Enabled {
		if _, err := marketplace.BaseURL(v.Address); err != nil {
			v.Unreachable = true
			return v, nil
		}
	}
	listings, err := m.x.Market.Listings(ctx, p, v.Query)
	if err != nil {
		if isForbidden(err) {
			return nil, err
		}
		if v.Unreachable = marketplaceUnreachable(err); !v.Unreachable {
			v.BrowseError = browsePlain(err)
		}
		return v, nil
	}
	for _, l := range listings {
		at := slices.IndexFunc(v.Cards, func(c moduleCard) bool { return c.ID == l.ID && c.Version != "" })
		if at >= none {
			c := &v.Cards[at]
			c.Flagged = l.FlagText()
			if (c.State == stateRunning || c.State == stateOff) && marketplace.NewerVersion(l.Version, c.Version) {
				c.NewVersion = l.Version
				v.Updates = append(v.Updates, l.ID)
			}
			continue
		}
		v.Available = append(v.Available, moduleCard{ID: l.ID, Name: l.Name, Author: l.Author, Version: l.Version, Summary: modules.CatalogFor(l.ID).Summary,
			State: stateAdd, Label: stateLabels[stateAdd], Flagged: l.FlagText(), BrowseOnly: demo.Enabled && !demo.VisitorInstallable(l.ID)})
	}
	slices.SortStableFunc(v.Available, func(a, b moduleCard) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return v, nil
}

// setupURL is the page that asks for one yes to install or approve ids.
func setupURL(ids ...string) string {
	return "/admin/modules/add?" + url.Values{"id": ids}.Encode()
}

// planRow is one module on that page.
type planRow struct {
	modules.SetupModule
	Access modules.Access
	Picked bool // it starts ticked
	// Author, Listed and Terms are the marketplace's, blank for a module from a file. Listed
	// is the first sentence of its price note and Terms the whole note.
	Author, Listed, Terms, SigningKey string
	Verb                              string // what the yes does with it: Install, Update to 1.2.0
	Alone                             bool   // it is the only one, so its name and summary are already above
}

// planOption is something the admin may add; the page never adds it by itself.
type planOption struct {
	Name, Adds, URL string
}

// planPage asks for the yes.
type planPage struct {
	Plan    modules.SetupPlan
	Rows    []planRow
	Options []planOption
	IDs     []string
	Notice  string // the marketplace's notice (PRD 10.2)
	Title   string
	Button  string
	Problem string
}

// Plan is the page for the modules the address names, or for every one with all=1.
func (m modulesAdmin) Plan(r *http.Request, p domain.Principal) (any, error) {
	q := r.URL.Query()
	return m.plan(r.Context(), p, q["id"], q.Get("all") == "1")
}

func (m modulesAdmin) plan(ctx context.Context, p domain.Principal, ids []string, all bool) (planPage, error) {
	plan, err := m.x.Modules.PlanSetup(ctx, p, ids, all)
	if err != nil {
		var api *domain.APIError
		var me *marketplace.Error
		if errors.As(err, &api) && api.Code == domain.CodeForbidden {
			return planPage{}, err
		}
		pg := planPage{Title: "Add modules", Problem: "Togavsu couldn't get these modules from the marketplace. Try again in a minute."}
		if errors.As(err, &me) && me.Message != "" && me.Code != "unavailable" {
			pg.Problem = "These modules can't be installed: " + me.Message + "."
		} else if errors.As(err, &api) && api.Message != "" {
			pg.Problem = api.Message
		}
		return pg, nil
	}
	pg := planPage{Plan: plan}
	for _, mod := range plan.Modules {
		pg.IDs = append(pg.IDs, mod.ID)
		row := planRow{SetupModule: mod, Picked: !all || !mod.Optional, Access: modules.AccessOf(mod.Permissions), Alone: len(plan.Modules) == none+1,
			Verb: map[string]string{modules.SetupInstall: "Install", modules.SetupApprove: "Install",
				modules.SetupFinish: "Finish installing", modules.SetupUpdate: "Update to " + mod.Version}[mod.Action]}
		pg.Rows = append(pg.Rows, row)
	}
	listed := map[string]marketplace.Listing{}
	if ls, err := m.x.Market.Listings(ctx, p, ""); err == nil {
		for _, l := range ls {
			listed[l.ID] = l
		}
	}
	for i := range pg.Rows {
		row := &pg.Rows[i]
		if l, ok := listed[row.ID]; ok {
			pg.Notice = l.Notice
			row.Author, row.Terms, row.SigningKey = l.Author, l.PriceNote, l.SigningKey
			row.Listed, _, _ = strings.Cut(l.PriceNote, ". ")
			if row.Listed = strings.TrimSuffix(row.Listed, "."); row.Listed == "" {
				row.Listed = "Free"
			}
			if row.Warning == "" {
				row.Warning = l.FlagText()
			}
		}
	}
	pg.Options = m.options(ctx, p, listed, pg.IDs)
	switch len(pg.Rows) {
	case none:
		pg.Title, pg.Problem = "Nothing to install", "You already have the newest version of everything here."
	case none + 1:
		one := pg.Rows[none]
		pg.Title, pg.Button = one.Verb+" "+one.Name, "Approve and install"
		switch one.Action {
		case modules.SetupFinish:
			pg.Button = "Finish installing"
		case modules.SetupUpdate:
			pg.Title, pg.Button = "Update "+one.Name+" to "+one.Version, "Approve and update"
		}
	default:
		pg.Title = "Install " + strconv.Itoa(len(pg.Rows)) + " modules"
		if !slices.ContainsFunc(pg.Rows, func(row planRow) bool { return row.Action != modules.SetupUpdate }) {
			pg.Title = "Update " + strconv.Itoa(len(pg.Rows)) + " modules"
		}
		pg.Button = "Approve and " + strings.ToLower(strings.Fields(pg.Title)[none])
		if all {
			pg.Title = "Pick what to install"
		}
	}
	return pg, nil
}

// options are the modules that would add something to ids and that the firm doesn't have.
func (m modulesAdmin) options(ctx context.Context, p domain.Principal, listed map[string]marketplace.Listing, ids []string) []planOption {
	have := map[string]bool{}
	if views, err := m.x.Modules.List(ctx, p); err == nil {
		for _, v := range views {
			have[v.ID] = true
		}
	}
	for _, id := range ids {
		have[id] = true
	}
	var out []planOption
	seen := map[string]bool{}
	for _, id := range ids {
		for _, extra := range modules.CatalogFor(id).Extras {
			if slices.ContainsFunc(extra.Modules, func(o string) bool { return have[o] }) {
				continue
			}
			for _, o := range extra.Modules {
				if listed[o].Name != "" && !seen[o] {
					seen[o] = true
					out = append(out, planOption{Name: listed[o].Name, Adds: extra.Adds, URL: setupURL(append(slices.Clone(ids), o)...)})
				}
			}
		}
	}
	return out
}

// pairing is one line of a module page's Works with list.
type pairing struct {
	modules.ContractLinkOption
	Text string
}

// modulePage is one module's own page.
type modulePage struct {
	Card     moduleCard
	View     modules.View
	Setup    *planPage // the yes it waits for, when it does
	Settings modules.SettingsForm
	Has      bool // it has settings
	Access   modules.Access
	Pairs    []pairing
	Options  []planOption
	OpenURL  string
	SetupURL string
	NewURL   string // asks for the yes to a newer version
	Demo     bool
}

// ModulePage is module id's page and its title.
func (m modulesAdmin) ModulePage(r *http.Request, p domain.Principal, id string) (any, string, error) {
	pg, err := m.modulePage(r.Context(), p, id)
	return pg, pg.Card.Name, err
}

func (m modulesAdmin) modulePage(ctx context.Context, p domain.Principal, id string) (modulePage, error) {
	pg := modulePage{Demo: demo.Enabled}
	byID, _, err := m.jobs(p)
	if err != nil {
		return pg, err
	}
	v, err := m.x.Modules.Get(ctx, p, id)
	if err != nil {
		// Waiting for its download: the card is all there is.
		if j, ok := byID[id]; ok && isNotFoundErr(err) && j.State != modules.JobDone {
			cards, cerr := m.cards(ctx, p)
			if cerr != nil {
				return pg, cerr
			}
			if at := slices.IndexFunc(cards.Cards, func(c moduleCard) bool { return c.ID == id }); at >= none {
				pg.Card = cards.Cards[at]
				return pg, nil
			}
		}
		return pg, err
	}
	pg.View = v
	if pg.Card, err = m.cardFor(ctx, p, v, byID[id]); err != nil {
		return pg, err
	}
	pg.Access = modules.AccessOf(v.Permissions)
	if pg.Card.State == stateApproval || pg.Card.State == stateFinish {
		plan, err := m.plan(ctx, p, []string{id}, false)
		if err != nil {
			return pg, err
		}
		pg.Setup = &plan
		return pg, nil
	}
	if pg.Card.Busy() {
		return pg, nil
	}
	values, people, areas, err := m.settingsOf(ctx, p, id)
	if err != nil {
		return pg, err
	}
	pg.Settings, pg.Has = modules.NewSettingsForm(id, values, people, areas), len(values) > none
	man, err := m.x.Modules.Manifest(ctx, p, id)
	if err != nil {
		return pg, err
	}
	if v.Enabled {
		for _, t := range man.Tabs {
			if t.Placement != "home" {
				continue
			}
			link := "/modules/" + url.PathEscape(id) + "/tabs/" + url.PathEscape(t.ID)
			if pg.OpenURL == "" {
				pg.OpenURL = link
			}
			if t.ID == modules.CatalogFor(id).SetupTab {
				pg.SetupURL = link
			}
		}
	}
	links, err := m.x.Modules.ContractLinkOptions(ctx, p)
	if err != nil {
		return pg, err
	}
	for _, o := range links {
		if (o.ConsumerID == id || o.ProviderID == id) && o.State != modules.LinkNoProvider {
			pg.Pairs = append(pg.Pairs, pairing{ContractLinkOption: o, Text: o.ConsumerName + " uses " + o.ProviderName + " for " + o.For() + "."})
		}
	}
	if ls, err := m.x.Market.Listings(ctx, p, ""); err == nil {
		listed := map[string]marketplace.Listing{}
		for _, l := range ls {
			listed[l.ID] = l
		}
		pg.Options, pg.Card.Flagged = m.options(ctx, p, listed, []string{id}), listed[id].FlagText()
		if newer := listed[id].Version; newer != "" && marketplace.NewerVersion(newer, v.Version) {
			pg.Card.NewVersion, pg.NewURL = newer, setupURL(id)
		}
	}
	return pg, nil
}

func isNotFoundErr(err error) bool {
	var api *domain.APIError
	return errors.As(err, &api) && api.Code == domain.CodeNotFound
}

// settingsOf is a module's stored settings and the people and practice areas its pickers
// offer.
func (m modulesAdmin) settingsOf(ctx context.Context, p domain.Principal, id string) (values []modules.SettingValue, people, areas []modules.Choice, err error) {
	if values, err = m.x.Modules.ModuleSettings(ctx, p, nil, false, id); err != nil {
		return nil, nil, nil, err
	}
	store, ok := m.app.Users.(marketplace.Users)
	if !ok {
		return nil, nil, nil, errors.New("core: the user store can't list users")
	}
	users, err := store.List(ctx, repository.Filter{})
	if err != nil {
		return nil, nil, nil, err
	}
	for _, u := range users.Items {
		roles, _ := domain.ParseRoles(u.Roles)
		who := domain.Principal{Roles: roles}
		if u.Active && (who.HasRole(domain.RoleAdmin) || who.HasRole(domain.RoleAttorney) || who.HasRole(domain.RoleStaff)) {
			people = append(people, modules.Choice{Value: string(u.ID), Label: u.Name})
		}
	}
	list, err := m.app.Practice.ListAreas(ctx, p)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, a := range list {
		if a.Active {
			areas = append(areas, modules.Choice{Value: string(a.ID), Label: a.Name})
		}
	}
	return values, people, areas, nil
}

// saveSettings stores the module page's form.
func (m modulesAdmin) saveSettings(r *http.Request, p domain.Principal, id string) (string, error) {
	values, people, areas, err := m.settingsOf(r.Context(), p, id)
	if err != nil {
		return "", err
	}
	changed := modules.DecodeSettings(id, values, people, areas, r.PostForm)
	if len(changed) == none {
		return "Nothing to save: no setting changed.", nil
	}
	if _, err := m.x.Modules.SetModuleSettings(r.Context(), p, id, changed); err != nil {
		return "", settingProblem(id, values, err)
	}
	return "Settings saved.", nil
}

// settingProblem names the setting an error is about the way the page does.
func settingProblem(id string, values []modules.SettingValue, err error) error {
	var api *domain.APIError
	if !errors.As(err, &api) || api.Field == "" {
		return err
	}
	form := modules.NewSettingsForm(id, values, nil, nil)
	fields := slices.Clone(form.Fine)
	for _, g := range form.Groups {
		fields = append(fields, g.Fields...)
	}
	for _, f := range fields {
		if f.Key == api.Field {
			return &domain.APIError{Code: api.Code, Field: api.Field, Message: f.Label + ": " + api.Message + ". Nothing was saved."}
		}
	}
	return err
}

// startSetup carries out the plan page's yes.
func (m modulesAdmin) startSetup(r *http.Request, p domain.Principal) (string, error) {
	in := modules.SetupRequest{Modules: r.PostForm["id"], Shown: r.PostForm["shown"], PlanID: r.FormValue("plan"), Decline: map[string][]string{}}
	for _, v := range r.PostForm["optional"] {
		id, scope, _ := strings.Cut(v, " ")
		if !slices.Contains(r.PostForm["allow"], v) {
			in.Decline[id] = append(in.Decline[id], scope)
		}
	}
	plan, err := m.x.Modules.StartSetup(r.Context(), p, in)
	if err != nil {
		return "", err
	}
	if len(plan.Modules) == none+1 {
		return "Setting up " + plan.Modules[none].Name + ". You can leave this page; it keeps going.", nil
	}
	return "Setting up " + strconv.Itoa(len(plan.Modules)) + " modules, one after another. You can leave this page; it keeps going.", nil
}

var _ dashboard.ModulesAdmin = modulesAdmin{}
