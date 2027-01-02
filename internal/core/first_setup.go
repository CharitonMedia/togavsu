package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	_ "image/jpeg" // the logo's formats, as invoices print them
	_ "image/png"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// The first-time setup page (/admin/setup). First-run setup sends the new admin there once,
// signed in; what they leave open shows as a short list on the admin page. Only first-run
// setup writes the record both of those read, so a firm that was running before the page
// existed is never sent to it and never sees the list.

// firstSetupState is that record.
type firstSetupState struct {
	// Opened is true once the page has been shown.
	Opened bool `json:"opened"`
	// Off are the lines an admin took off the list.
	Off []string `json:"off,omitempty"`
}

// firstSetup is the page's data and actions (dashboard.FirstSetup).
type firstSetup struct{ app *App }

// firstSetupState reads the record; ok is false for a firm that has none.
func (a *App) firstSetupState(ctx context.Context) (st firstSetupState, ok bool, err error) {
	raw, err := a.Settings.FirstSetup(ctx)
	if err != nil || raw == "" {
		return st, false, err
	}
	return st, true, json.Unmarshal([]byte(raw), &st)
}

func (a *App) putFirstSetup(ctx context.Context, p domain.Principal, st firstSetupState) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return a.Settings.PutFirstSetup(ctx, string(raw), p)
}

// beginFirstSetup starts the record once first-run setup has made the first admin. An
// install set up through the API has nobody to send to the page, so it gets only the list.
// The firm exists either way, so a failure here is logged and costs the page, not setup.
func (a *App) beginFirstSetup(ctx context.Context, opened bool) {
	p := domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceSystem}
	if err := a.putFirstSetup(ctx, p, firstSetupState{Opened: opened}); err != nil {
		log.Printf("core: first-time setup page: %v", err)
	}
}

// landing is where p goes after signing in: the setup page while a new firm's admin hasn't
// seen it, and otherwise the usual place.
func (a *App) landing(ctx context.Context, p domain.Principal) string {
	if p.HasRole(domain.RoleAdmin) && !p.MustChangePassword && !demo.Enabled {
		if st, ok, err := a.firstSetupState(ctx); err == nil && ok && !st.Opened {
			return dashboard.FirstSetupPath
		}
	}
	return afterSignInPath(p)
}

func (f firstSetup) admin() modulesAdmin { return modulesAdmin{x: f.app.ext, app: f.app} }

// The page's boxes and the settings they fill. mailUser also fills the From address.
const (
	boxPhone    = "phone"
	boxRate     = "rate"
	boxMailUser = "mail_user"
	boxMailPass = "mail_password"
	boxLogo     = "logo"
	boxAreas    = "area"

	keyMailHost = "mail.smtp_host"
	keyMailPort = "mail.smtp_port"
	keyMailUser = "mail.smtp_username"
	keyMailFrom = "mail.smtp_from"
	keyLogo     = "firm.logo_file_id"
	keyRate     = "billing.default_hourly_rate_cents"
	// Mail servers take signed-in mail here; the admin page has the rest.
	usualMailPort = "587"
)

var firstSetupBoxes = []struct{ Box, Key string }{
	{"firm_name", "firm.name"}, {"website", "firm.website"}, {"address", "firm.address"}, {boxPhone, "firm.phone"},
	{"email", "firm.email"}, {boxRate, keyRate}, {"time_zone", "firm.time_zone"},
	{"mail_host", keyMailHost}, {boxMailUser, keyMailUser}, {boxMailPass, "mail.smtp_password"},
}

// firstSetupRefused is what the page says under a box it couldn't save. A box that isn't here
// gets the setting's own reason.
var firstSetupRefused = map[string]string{
	"email": "That doesn't look like an email address.", boxMailUser: "That doesn't look like an email address.",
	boxPhone: "That doesn't look like a phone number. Try it like 573-555-0100.", "website": "That doesn't look like a web address.",
	"mail_host": "That doesn't look like a mail server, such as smtp.yourfirm.com.",
}

// firstSetupAreas are the kinds of cases the page offers. They are only suggestions: the
// firm gets the ones it checks, and can add its own.
var firstSetupAreas = []string{"Estate planning", "Family law", "Probate", "Real estate", "Business", "Criminal defense",
	"Personal injury", "Civil litigation", "Employment", "Bankruptcy", "Immigration"}

var firstSetupZones = []modules.Choice{
	{Value: "America/New_York", Label: "Eastern time (New York)"}, {Value: "America/Chicago", Label: "Central time (Chicago)"},
	{Value: "America/Denver", Label: "Mountain time (Denver)"}, {Value: "America/Phoenix", Label: "Arizona (Phoenix)"},
	{Value: "America/Los_Angeles", Label: "Pacific time (Los Angeles)"}, {Value: "America/Anchorage", Label: "Alaska (Anchorage)"},
	{Value: "Pacific/Honolulu", Label: "Hawaii (Honolulu)"}, {Value: "America/Puerto_Rico", Label: "Puerto Rico (San Juan)"},
}

// firstSetupModule is one module's checkbox and what it is doing.
type firstSetupModule struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Summary string `json:"-"`
	Group   string `json:"-"`
	Option  bool   `json:"-"`
	// Through are the modules it shows its work in; one of them comes with it.
	Through string `json:"-"`
	// State is "" while it can be picked, then next, now, ready or failed.
	State string `json:"state"`
}

// Word is what the page says beside its name.
func (m firstSetupModule) Word() string {
	return map[string]string{"next": "Next", "now": "Installing", "ready": "Ready", "failed": "Didn't install"}[m.State]
}

type firstSetupGroup struct {
	Title   string
	Modules []firstSetupModule
}

// firstSetupProgress is what the page's script follows.
type firstSetupProgress struct {
	Modules []firstSetupModule `json:"modules"`
	// Busy is true while an install runs; Done of Total counts it and Now names the module.
	Busy  bool   `json:"busy"`
	Done  int    `json:"done"`
	Total int    `json:"total"`
	Now   string `json:"now"`
}

type firstSetupArea struct {
	Name string
	Have bool // the firm has it already
}

type firstSetupPage struct {
	FirstName   string
	Groups      []firstSetupGroup
	Options     []firstSetupModule
	Left        int // modules the Check all link checks
	Unreachable bool
	Progress    firstSetupProgress
	Value       map[string]string
	MailSaved   bool // a mail password is stored
	HasLogo     bool
	Zones       []modules.Choice
	Areas       []firstSetupArea
	// AIPrivacy is what each AI company says it does with what it is sent, and when that was read.
	AIPrivacy     []aiPrivacyRow
	AIPrivacyRead string
	// MovePrograms are where a firm may be coming from, and MoveFrom is the one it picked.
	MovePrograms []string
	MoveFrom     string
	MoveStarted  bool
	Saved        bool
	Error        string
}

// firstSetupStates turns a card's state into the page's.
var firstSetupStates = map[string]string{stateRunning: "ready", stateOff: "ready", stateBusy: "now", stateWaiting: "next",
	stateApproval: "", stateFinish: "failed", stateFailed: "failed"}

// progress is every module the firm has or is getting.
func (f firstSetup) progress(ctx context.Context, p domain.Principal) (firstSetupProgress, error) {
	out := firstSetupProgress{Modules: []firstSetupModule{}}
	cards, err := f.admin().cards(ctx, p)
	if err != nil {
		return out, err
	}
	out.Busy, out.Done, out.Total = cards.Busy, cards.Done, cards.Total
	for _, c := range cards.Cards {
		m := firstSetupModule{ID: c.ID, Name: c.Name, State: firstSetupStates[c.State]}
		if m.State == "now" {
			out.Now = c.Name
		}
		out.Modules = append(out.Modules, m)
	}
	return out, nil
}

func (f firstSetup) Progress(r *http.Request, p domain.Principal) (any, error) {
	return f.progress(r.Context(), p)
}

func (f firstSetup) Page(r *http.Request, p domain.Principal) (any, error) {
	ctx := r.Context()
	pg := firstSetupPage{Value: map[string]string{}, Saved: r.URL.Query().Get("saved") == "1", Error: r.URL.Query().Get("error")}
	if u, err := f.app.Users.Get(ctx, p.UserID); err == nil {
		pg.FirstName, _, _ = strings.Cut(strings.TrimSpace(u.Name), " ")
	}
	var err error
	if pg.Progress, err = f.progress(ctx, p); err != nil {
		return nil, err
	}
	if err := f.modules(ctx, p, &pg); err != nil {
		return nil, err
	}
	for _, b := range firstSetupBoxes {
		v, err := f.app.Settings.Get(ctx, b.Key)
		if err != nil {
			return nil, err
		}
		switch b.Box {
		case boxMailPass: // never sent to the page
			pg.MailSaved = v != ""
			continue
		case boxRate:
			if def, ok := settingDefinition(b.Key); ok {
				if v = settings.MoneyInput(def, v); settings.SameValue(def, v, def.Default) {
					v = ""
				}
			}
		case boxPhone:
			v = practice.PhoneDisplay(v)
		}
		pg.Value[b.Box] = v
	}
	logo, err := f.app.Settings.Get(ctx, keyLogo)
	if err != nil {
		return nil, err
	}
	pg.HasLogo = logo != ""
	pg.Zones = firstSetupZones
	if z := pg.Value["time_zone"]; z != "" && !slices.ContainsFunc(pg.Zones, func(c modules.Choice) bool { return c.Value == z }) {
		pg.Zones = append([]modules.Choice{{Value: z, Label: strings.ReplaceAll(z, "_", " ")}}, pg.Zones...)
	}
	areas, err := f.app.Practice.ListAreas(ctx, p)
	if err != nil {
		return nil, err
	}
	for _, name := range firstSetupAreas {
		pg.Areas = append(pg.Areas, firstSetupArea{Name: name, Have: haveArea(areas, name)})
	}
	for _, a := range areas {
		if !slices.ContainsFunc(firstSetupAreas, func(name string) bool { return strings.EqualFold(name, a.Name) }) {
			pg.Areas = append(pg.Areas, firstSetupArea{Name: a.Name, Have: true})
		}
	}
	pg.AIPrivacy, pg.AIPrivacyRead = aiPrivacy(), aiPrivacyRead
	pg.MovePrograms = movePrograms
	if pg.MoveFrom, pg.MoveStarted, _, err = f.app.moveIn.stands(ctx); err != nil {
		return nil, err
	}
	if st, ok, err := f.app.firstSetupState(ctx); err == nil && ok && !st.Opened {
		st.Opened = true
		if err := f.app.putFirstSetup(ctx, p, st); err != nil {
			return nil, err
		}
	}
	return pg, nil
}

// modules lists what the page offers: Togavsu's own modules, each under its heading, with
// what it is doing. Anyone else's stay on the Modules tab, where their terms show.
func (f firstSetup) modules(ctx context.Context, p domain.Principal, pg *firstSetupPage) error {
	state := map[string]string{}
	var all []firstSetupModule
	add := func(id, name string) {
		entry := modules.CatalogFor(id)
		if (entry.Group == "" && !entry.Option) || slices.ContainsFunc(all, func(m firstSetupModule) bool { return m.ID == id }) {
			return
		}
		all = append(all, firstSetupModule{ID: id, Name: name, Summary: entry.Summary, Group: entry.Group, Option: entry.Option,
			Through: strings.Join(entry.WorksThrough, " "), State: state[id]})
	}
	for _, m := range pg.Progress.Modules {
		state[m.ID] = m.State
		add(m.ID, m.Name)
	}
	listings, err := f.app.ext.Market.Listings(ctx, p, "")
	if err != nil {
		if isForbidden(err) {
			return err
		}
		pg.Unreachable = true
	}
	for _, l := range listings {
		if l.FlagText() == "" {
			add(l.ID, l.Name)
		}
	}
	order := modules.CatalogOrder()
	slices.SortStableFunc(all, func(a, b firstSetupModule) int { return slices.Index(order, a.ID) - slices.Index(order, b.ID) })
	pg.Groups = []firstSetupGroup{{Title: "Clients"}, {Title: "Documents"}, {Title: "Running the office"}}
	for _, m := range all {
		if m.Option {
			pg.Options = append(pg.Options, m)
			continue
		}
		if m.State == "" {
			pg.Left++
		}
		at := slices.Index([]string{"clients", "documents", "office"}, m.Group)
		if at < none {
			at = len(pg.Groups) - 1
		}
		pg.Groups[at].Modules = append(pg.Groups[at].Modules, m)
	}
	pg.Groups = slices.DeleteFunc(pg.Groups, func(g firstSetupGroup) bool { return len(g.Modules) == none })
	return nil
}

func haveArea(areas []domain.PracticeArea, name string) bool {
	return slices.ContainsFunc(areas, func(a domain.PracticeArea) bool { return strings.EqualFold(a.Name, name) })
}

func settingDefinition(key string) (settings.Definition, bool) {
	all := settings.Definitions()
	at := slices.IndexFunc(all, func(d settings.Definition) bool { return d.Key == key })
	if at < none {
		return settings.Definition{}, false
	}
	return all[at], true
}

// Save stores every box that changed. A refused one is named with the reason; it never
// holds back the others, because nothing on the page depends on anything else on it.
func (f firstSetup) Save(r *http.Request, p domain.Principal) (map[string]string, error) {
	ctx := r.Context()
	if err := r.ParseMultipartForm(1 << 20); err != nil && !errors.Is(err, http.ErrNotMultipart) {
		var big *http.MaxBytesError
		if errors.As(err, &big) {
			return map[string]string{boxLogo: "That picture is too big. Use one under 8 MB."}, nil
		}
		return nil, domain.Invalid("form", "Togavsu couldn't read the form. Try again.")
	}
	refused := map[string]string{}
	box := map[string]string{}
	var updates []settings.Update
	for _, b := range firstSetupBoxes {
		if _, sent := r.Form[b.Box]; !sent {
			continue
		}
		value := strings.TrimSpace(r.FormValue(b.Box))
		now, err := f.app.Settings.Get(ctx, b.Key)
		if err != nil {
			return nil, err
		}
		def, _ := settingDefinition(b.Key)
		switch b.Box {
		case "address":
			// The address is one line everywhere it is printed and edited.
			value = strings.Join(strings.FieldsFunc(value, func(c rune) bool { return c == '\n' || c == '\r' }), ", ")
			value = strings.ReplaceAll(value, ",, ", ", ")
		case boxPhone:
			now = practice.PhoneDisplay(now) // as the page showed it
		case boxRate:
			if value == "" {
				value = def.Default
			} else if value, err = settings.ParseMoneyPlain(def, value); err != nil {
				refused[b.Box] = settings.UIError(b.Key, err)
				continue
			}
		case boxMailPass, "firm_name":
			if value == "" { // an empty password box keeps the stored one, and a firm keeps its name
				continue
			}
		}
		if settings.SameValue(def, value, now) {
			continue
		}
		box[b.Key] = b.Box
		updates = append(updates, settings.Update{Key: b.Key, Value: value})
		switch {
		case b.Box == boxMailUser:
			box[keyMailFrom] = b.Box
			updates = append(updates, settings.Update{Key: keyMailFrom, Value: value})
		case b.Key == keyMailHost && value != "":
			if port, err := f.app.Settings.Get(ctx, keyMailPort); err != nil {
				return nil, err
			} else if port == "" {
				box[keyMailPort] = b.Box
				updates = append(updates, settings.Update{Key: keyMailPort, Value: usualMailPort})
			}
		}
	}
	var bad settings.FieldErrors
	if err := f.app.Settings.Check(ctx, updates); errors.As(err, &bad) {
		for key, why := range bad {
			if refused[box[key]] = firstSetupRefused[box[key]]; refused[box[key]] == "" {
				refused[box[key]] = plainSettingError(key, why)
			}
		}
		updates = slices.DeleteFunc(updates, func(u settings.Update) bool { return refused[box[u.Key]] != "" })
	} else if err != nil {
		return nil, err
	}
	if len(updates) > none {
		if _, err := f.app.Settings.SetMany(ctx, updates, p); err != nil {
			return nil, err
		}
	}
	areas, err := f.app.Practice.ListAreas(ctx, p)
	if err != nil {
		return nil, err
	}
	for _, name := range r.Form[boxAreas] {
		if name = strings.TrimSpace(name); name == "" || haveArea(areas, name) {
			continue
		}
		a, err := f.app.Practice.CreateArea(ctx, p, name, "", nil)
		if err != nil {
			return nil, err
		}
		areas = append(areas, a)
	}
	why, err := f.saveLogo(r, p)
	if why != "" {
		refused[boxLogo] = why
	}
	return refused, err
}

func plainSettingError(key string, err error) string {
	var api *domain.APIError
	if errors.As(err, &api) {
		return api.Message
	}
	return settings.UIError(key, err)
}

// saveLogo stores the picked picture as a firm library file, which is the only kind an
// invoice prints, and makes it the firm's logo.
func (f firstSetup) saveLogo(r *http.Request, p domain.Principal) (string, error) {
	in, head, err := r.FormFile(boxLogo)
	if err != nil || int(head.Size) == none { // no picture picked
		return "", nil
	}
	defer in.Close()
	raw, err := io.ReadAll(io.LimitReader(in, dashboard.FirstSetupLogoBytes+1))
	if err != nil {
		return "", err
	}
	if len(raw) > dashboard.FirstSetupLogoBytes {
		return "That picture is too big. Use one under 8 MB.", nil
	}
	if _, _, err := image.DecodeConfig(bytes.NewReader(raw)); err != nil {
		return "Use a JPEG or PNG picture.", nil
	}
	file, err := f.app.Files.Create(r.Context(), p, files.NewFile{Name: head.Filename, Library: true}, bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		var api *domain.APIError
		if errors.As(err, &api) {
			return api.Message, nil
		}
		return "", err
	}
	_, err = f.app.Settings.Set(r.Context(), keyLogo, string(file.ID), p)
	return "", err
}

// Install takes the page's one yes for the picked modules.
func (f firstSetup) Install(r *http.Request, p domain.Principal) error {
	if err := r.ParseForm(); err != nil {
		return domain.Invalid("form", "Togavsu couldn't read the form. Try again.")
	}
	if len(r.PostForm["module"]) == none {
		return domain.Invalid("module", "Check at least one module.")
	}
	views, err := f.app.ext.Modules.List(r.Context(), p)
	if err != nil {
		return err
	}
	var get []string
	for _, id := range r.PostForm["module"] {
		// One that installed and then didn't start has nothing left to install: start it again.
		if slices.ContainsFunc(views, func(v modules.View) bool { return v.ID == id && v.Status != modules.StatusAwaiting }) {
			if err := f.app.ext.Modules.StartModule(r.Context(), p, id); err != nil {
				return err
			}
			continue
		}
		get = append(get, id)
	}
	if len(get) == none {
		return nil
	}
	if _, err = f.app.ext.Modules.StartSetup(r.Context(), p, modules.SetupRequest{Modules: get}); err == nil {
		return nil
	}
	var api *domain.APIError
	if errors.As(err, &api) {
		return err
	}
	log.Printf("core: first-time setup page: install: %v", err)
	return domain.Conflict("Togavsu couldn't get these from the marketplace. Nothing was installed. Try again in a minute.")
}

// Access is the plan for the picked modules, as the Modules tab shows it.
func (f firstSetup) Access(r *http.Request, p domain.Principal) (any, error) {
	return f.admin().plan(r.Context(), p, r.URL.Query()["module"], false)
}

// firstSetupLine is one line of the admin page's list.
type firstSetupLine struct {
	ID, Title, Text, Button, URL string
	// Off is the link that takes the line off.
	Off string
}

// firstSetupLeft is the list: the first few lines show, and the rest fold away.
type firstSetupLeft struct {
	Count      int
	Show, Rest []firstSetupLine
}

func (f firstSetup) Left(r *http.Request, p domain.Principal) (any, error) {
	ctx := r.Context()
	st, ok, err := f.app.firstSetupState(ctx)
	if err != nil || !ok {
		return nil, err
	}
	var lines []firstSetupLine
	add := func(id, title, text, button, url, off string) {
		if !slices.Contains(st.Off, id) {
			lines = append(lines, firstSetupLine{ID: id, Title: title, Text: text, Button: button, URL: url, Off: off})
		}
	}
	const notForUs, done = "Not for us", "Done"
	blank := func(keys ...string) bool {
		return slices.ContainsFunc(keys, func(key string) bool {
			v, gerr := f.app.Settings.Get(ctx, key)
			if gerr != nil {
				err = gerr
			}
			return v == ""
		})
	}
	areas, aerr := f.app.Practice.ListAreas(ctx, p)
	if aerr != nil {
		return nil, aerr
	}
	if len(areas) == none {
		add("areas", "Kinds of cases", "You need one before you can open a matter.", "Pick them", dashboard.FirstSetupPath+"#cases", notForUs)
	}
	if blank("firm.address", "firm.phone", "firm.email") {
		add("firm", "Firm details", "Your address, phone and email go on invoices.", "Fill in", dashboard.FirstSetupPath+"#firm", notForUs)
	}
	if blank(keyMailHost, keyMailFrom) {
		add("mail", "Sending email", "Invoices, invitations and password emails can't go out without it.", "Set up", dashboard.FirstSetupPath+"#mail", notForUs)
	}
	ai, ierr := f.app.aiConnected(ctx)
	if ierr != nil {
		return nil, ierr
	}
	if !ai {
		add("ai", "Pasu's AI", "Your bot can't answer until it has one.", "Choose it", dashboard.FirstSetupPath+"#ai", notForUs)
	}
	_, started, in, merr := f.app.moveIn.stands(ctx)
	if merr != nil {
		return nil, merr
	}
	if !in {
		button := "Start"
		if started {
			button = "Go on"
		}
		add("records", "Your old records", "Bring over clients, cases, documents and balances.", button, moveInPath, "Starting fresh")
	}
	cards, cerr := f.admin().cards(ctx, p)
	if cerr != nil {
		return nil, cerr
	}
	views, verr := f.app.ext.Modules.List(ctx, p)
	if verr != nil {
		return nil, verr
	}
	for _, c := range cards.Cards {
		url := "/admin/modules/" + c.ID
		switch step := modules.CatalogFor(c.ID).FirstStep; {
		case c.State == stateFailed || c.State == stateFinish:
			if !slices.ContainsFunc(views, func(v modules.View) bool { return v.ID == c.ID }) { // never downloaded, so it has no page of its own yet
				url = setupURL(c.ID)
			}
			add("failed:"+c.ID, c.Name, "It didn't install.", "Try again", url, notForUs)
		case c.State == stateRunning && step != "":
			add("module:"+c.ID, c.Name, step, "Set up", url, done)
		}
	}
	users, uerr := ListUsers(ctx, f.app)
	if uerr != nil {
		return nil, uerr
	}
	people := none
	for _, u := range users {
		if roles, _ := domain.ParseRoles(u.Roles); u.Active && len(roles) > none && !modules.ClientOnly(domain.Principal{Roles: roles}) {
			people++
		}
	}
	if people < none+2 {
		add("people", "People", "Add the attorneys and staff who will use Togavsu.", "Add people", "/admin?tab=users_roles#add-user", "Just me")
	}
	if blank("lawpay.secret_key") {
		add("payments", "Card payments", "Take them through your LawPay account.", "Set up", "/admin?tab=payments", notForUs)
	}
	if blank(keyLogo) {
		add("logo", "Logo", "It prints on your invoices.", "Add it", dashboard.FirstSetupPath+"#logo", notForUs)
	}
	on, terr := f.app.Identity.TOTPConfirmed(ctx, p.UserID)
	if terr != nil {
		return nil, terr
	}
	if !on {
		add("two_factor", "Two-factor sign-in", "A code from your phone, on top of your password.", "Turn on", "/me/profile", notForUs)
	}
	if err != nil || len(lines) == none {
		return nil, err
	}
	out := firstSetupLeft{Count: len(lines), Show: lines}
	if len(lines) > domain.FirstSetupShown+1 {
		out.Show, out.Rest = lines[:domain.FirstSetupShown], lines[domain.FirstSetupShown:]
	}
	return out, nil
}

func (f firstSetup) TakeOff(r *http.Request, p domain.Principal, item string) error {
	st, ok, err := f.app.firstSetupState(r.Context())
	if err != nil || !ok || item == "" || slices.Contains(st.Off, item) {
		return err
	}
	if len(st.Off) >= domain.FirstSetupOffMax || len(item) > domain.FirstSetupItemMax {
		return domain.Invalid("item", "that isn't on the list")
	}
	st.Off = append(st.Off, item)
	return f.app.putFirstSetup(r.Context(), p, st)
}

var _ dashboard.FirstSetup = firstSetup{}
