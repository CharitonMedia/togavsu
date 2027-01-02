package core

import (
	"bytes"
	"context"
	"encoding/csv"
	"html/template"
	"io"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/frame"
	"github.com/CharitonMedia/togavsu/internal/movein"
	"github.com/CharitonMedia/togavsu/internal/pasu"
)

// The move-in page: the administrator's own bot, and one card for each step
// (web/static/move-in.js draws them from the view below).

const (
	moveInPath = "/pasu/move-in"
)

func wireMoveIn(ui *UI) {
	ui.dash.HandleFunc("GET "+moveInPath, ui.moveInPage)
	ui.dash.HandleFunc("GET "+moveInPath+"/state", ui.moveInJSON(func(r *http.Request, p domain.Principal) (any, error) { return ui.App.moveIn.view(r.Context(), p) }))
	ui.dash.HandleFunc("GET "+moveInPath+"/report", ui.moveInReport)
	ui.dash.HandleFunc("POST "+moveInPath+"/files", ui.moveInJSON(ui.moveInAdd))
	ui.dash.HandleFunc("POST "+moveInPath+"/files/{file_id}", ui.moveInJSON(ui.moveInPart))
	ui.dash.HandleFunc("POST "+moveInPath+"/do", ui.moveInJSON(ui.moveInDo))
}

func (u *UI) moveInPrincipal(r *http.Request) (domain.Principal, error) {
	p, err := u.principal(r)
	if err != nil {
		return p, err
	}
	if !p.HasRole(domain.RoleAdmin) {
		return p, domain.Forbidden("Only an administrator can move a firm in.")
	}
	if demo.Enabled {
		return p, domain.Forbidden(demo.Unavailable)
	}
	if p.Source != domain.SourceUI {
		return p, domain.Forbidden("Only a person who is signed in can move a firm in.")
	}
	return p, nil
}

func (u *UI) moveInJSON(fn func(*http.Request, domain.Principal) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := u.moveInPrincipal(r)
		var out any
		if err == nil {
			out, err = fn(r, p)
		}
		if err != nil {
			writeErr(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, out)
	}
}

func (u *UI) moveInPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := u.pasuPrincipal(w, r); !ok {
		return
	}
	p, err := u.moveInPrincipal(r)
	if err != nil {
		pasuError(w, r, err)
		return
	}
	bot := pasuRailBot{Name: "Pasu", State: "idle", Face: pasuBotFaceOf("", pasuBotFace{})}
	if rail := u.App.pasuRailFor(r, p, pasu.ReadSurfaces(r.Context(), u.App.Settings), pasuSelection{}); len(rail.Mine) > none {
		bot = rail.Mine[none]
		bot.State = "idle"
	}
	var buf bytes.Buffer
	if err := pasuPageTemplate.ExecuteTemplate(&buf, "pasu-move-in-page", map[string]any{"Bot": bot}); err != nil {
		pasuError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	frame.Write(w, r, frame.Page{Title: "Bring in your old records", Area: "pasu", Body: template.HTML(buf.String())})
}

func (u *UI) moveInAdd(r *http.Request, _ domain.Principal) (any, error) {
	var in struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	if err := decodeStrict(r, &in); err != nil {
		return nil, err
	}
	f, err := u.App.moveIn.add(r.Context(), in.Name, in.Size)
	if f == nil { // a file no one means to send
		f = &moveFile{}
	}
	return f, err
}

func (u *UI) moveInPart(r *http.Request, _ domain.Principal) (any, error) {
	at, err := strconv.ParseInt(r.URL.Query().Get("at"), 10, 64)
	if err != nil {
		return nil, domain.Invalid("at", "say where the piece goes")
	}
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, domain.MovePieceBytes))
	if err != nil {
		return nil, domain.Invalid("body", "That piece of the file didn't arrive. Try again.")
	}
	return u.App.moveIn.part(r.Context(), r.PathValue("file_id"), at, body)
}

func (u *UI) moveInDo(r *http.Request, p domain.Principal) (any, error) {
	var in struct {
		Act        string   `json:"act"`
		ID         string   `json:"id"`
		Value      string   `json:"value"`
		Passphrase string   `json:"passphrase"`
		Bank       moveBank `json:"bank"`
	}
	if err := decodeStrict(r, &in); err != nil {
		return nil, err
	}
	ctx, m := r.Context(), u.App.moveIn
	switch in.Act {
	case movePractice, movePeople, moveMoney, moveOut:
		if err := m.start(ctx, p, in.Act, in.Passphrase); err != nil {
			return nil, err
		}
	default:
		if err := m.change(ctx, p, in.Act, in.ID, in.Value, in.Bank); err != nil {
			return nil, err
		}
	}
	return m.view(ctx, p)
}

// movePrograms are where the setup page and the move offer to start from. What is picked
// only decides which export steps show; the files themselves say what they hold.
var movePrograms = []string{"MyCase", "Clio", "PracticePanther", "Spreadsheets or folders", "Something else"}

// stands is where the move is, for the setup page: the program it comes from, whether it
// was started, and whether everything is in.
func (m *moveIn) stands(ctx context.Context) (from string, started, in bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, err := m.state(ctx)
	if err != nil {
		return "", false, false, err
	}
	owes := st.Practice != nil && slices.ContainsFunc(st.Practice.Lines, func(l moveLine) bool { return l.Money && l.Old != 0 })
	return st.From, len(st.Files) > none || st.Run != "", st.People != nil && (st.Money != nil || !owes), nil
}

// change records what a person said. When that was the last thing to settle, the practice
// run starts by itself.
func (m *moveIn) change(ctx context.Context, p domain.Principal, act, id, value string, bank moveBank) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, err := m.state(ctx)
	if err != nil {
		return err
	}
	switch act {
	case "bank":
		bank.Bank, bank.Name, bank.LastFour = strings.TrimSpace(bank.Bank), strings.TrimSpace(bank.Name), strings.TrimSpace(bank.LastFour)
		if !bank.known() {
			return domain.Invalid("bank", "Fill in the bank, a name for the account and the last four digits of its number.")
		}
		if _, err := time.Parse(time.DateOnly, bank.AsOf); err != nil {
			return domain.Invalid("as_of", "Give the day the balances are from.")
		}
		if bank.AsOf > m.app.firmTime(ctx, m.app.now()).Format(time.DateOnly) {
			return domain.Invalid("as_of", "That day hasn't come yet. Give the day the balances are from.")
		}
		if m.job != nil || st.Money != nil {
			return domain.Conflict("The money is going in, or already has.")
		}
		// The account doesn't change a figure, so the practice run still holds.
		good := st.Practice != nil && st.Practice.Of == st.of()
		st.Bank = bank
		if good {
			st.Practice.Of = st.of()
			if st.People != nil {
				st.People.Of = st.of()
			}
		}
		return m.save(ctx)
	case "forget": // the export, once the firm is in
		if m.job != nil || st.Run == "" {
			return domain.Conflict("The export is still needed.")
		}
		for _, f := range st.Files {
			m.drop(ctx, f)
		}
		st.Files, m.read = nil, nil
		return m.save(ctx)
	case "clear":
		if err := m.idle(st); err != nil {
			return err
		}
		return m.clear(ctx)
	}
	if err := m.idle(st); err != nil {
		return err
	}
	switch act {
	case "from":
		st.From = strings.TrimSpace(value)
		if len([]rune(st.From)) > domain.MoveFromMaxChars {
			return domain.Invalid("value", "That name is too long.")
		}
	case "ready":
		if st.Ready = value != "no"; st.Ready && !slices.ContainsFunc(st.Files, (*moveFile).whole) {
			st.Ready = false
			return domain.Conflict("Add the old program's lists too. I have nothing to read yet.")
		}
	case "remove":
		for _, f := range st.Files {
			if f.ID == id {
				m.drop(ctx, f)
			}
		}
		st.Files = slices.DeleteFunc(st.Files, func(f *moveFile) bool { return f.ID == id })
		st.Ready = false
	case "answer":
		if len(id) > domain.MoveAnswerMax || len(value) > domain.MoveAnswerMax || !strings.Contains(id, "|") {
			return domain.Invalid("id", "That isn't one of the questions.")
		}
		st.Said = movein.Say(st.Said, id, value)
	case "again": // ask an answered question again
		delete(st.Said, id)
	default:
		return domain.Invalid("act", "That isn't something this page does.")
	}
	st.Failed = ""
	if st.Ready {
		r, err := m.reading(ctx, st)
		if err != nil {
			return err
		}
		if m.may(st, r.found, movePractice) == nil && len(r.found.Plan.People)+len(r.found.Plan.Cases) > none && (st.Practice == nil || st.Practice.Of != st.of()) {
			st.Job, st.By = movePractice, string(p.UserID)
			if err := m.save(ctx); err != nil {
				return err
			}
			m.launch(st, movePractice, "")
			return nil
		}
	}
	return m.save(ctx)
}

type moveTile struct {
	Figure string `json:"figure"`
	Name   string `json:"name"`
}

type moveColumn struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Kind  string `json:"kind"`
	Field string `json:"field"`
	By    string `json:"by,omitempty"`
}

type moveList struct {
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	List    string          `json:"list"`
	Rows    int             `json:"rows"`
	Columns []moveColumn    `json:"columns"`
	Fields  []movein.Option `json:"fields"`
}

type moveClient struct {
	Name string `json:"name"`
	Case string `json:"case"`
	Old  int64  `json:"old"`
	New  int64  `json:"new"`
}

// moveView is the page. Stage is the card that is open: hand, ask, practice, people,
// money or done.
type moveView struct {
	Stage     string            `json:"stage"`
	From      string            `json:"from"`
	Files     []*moveFile       `json:"files"`
	Documents int               `json:"documents"`
	Folders   int               `json:"folders"`
	Sending   int               `json:"sending"` // files that haven't all arrived
	Bad       []string          `json:"bad"`
	Tiles     []moveTile        `json:"tiles"`
	Matched   int               `json:"matched"`
	Columns   int               `json:"columns"`
	Lists     []moveList        `json:"lists"`
	Kinds     []movein.Option   `json:"kinds"`
	Questions []movein.Question `json:"questions"`
	Problems  []movein.Problem  `json:"problems"`
	AI        bool              `json:"ai"`
	Thinking  bool              `json:"thinking"`
	Told      []string          `json:"told"`
	Practice  *moveResult       `json:"practice"`
	People    *moveResult       `json:"people"`
	Money     *moveResult       `json:"money"`
	Balances  bool              `json:"balances"` // there is money to bring
	Trust     []moveClient      `json:"trust"`
	Checked   bool              `json:"checked"` // trust was held against a second figure
	Bank      moveBank          `json:"bank"`
	Accounts  []movein.Option   `json:"accounts"`
	Today     string            `json:"today"`
	Job       *moveJob          `json:"job"`
	Failed    string            `json:"failed"`
	Backup    bool              `json:"backup"`
	Since     map[string]int    `json:"since"`
	Same      bool              `json:"same"`
}

func (m *moveIn) view(ctx context.Context, p domain.Principal) (*moveView, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, err := m.state(ctx)
	if err != nil {
		return nil, err
	}
	// A step that a restart cut off goes on from where it was, except a take-out: if that
	// one had worked, this record would be the one from before the load.
	if st.Job != "" && m.job == nil && st.Failed == "" {
		if st.Job == moveOut {
			if m.app.backups == nil {
				st.Job = ""
			}
		} else {
			m.launch(st, st.Job, "")
		}
	}
	v := &moveView{From: st.From, Files: []*moveFile{}, Bad: []string{}, Tiles: []moveTile{}, Lists: []moveList{}, Questions: []movein.Question{}, Problems: []movein.Problem{}, Told: []string{},
		Trust: []moveClient{}, Accounts: []movein.Option{}, Practice: st.Practice, People: st.People, Money: st.Money, Bank: st.Bank, Failed: st.Failed, Backup: st.Backup != "", Thinking: m.thinking,
		Today: m.app.firmTime(ctx, m.app.now()).Format(time.DateOnly)}
	if m.job != nil {
		job := *m.job
		v.Job = &job
	} else if st.Job == moveOut {
		v.Job = &moveJob{Kind: moveOut, Step: "Taking it all out"}
	}
	folders := map[string]bool{}
	for _, f := range st.Files {
		if !f.whole() {
			v.Sending++
		}
		if movein.IsList(f.Name) || strings.EqualFold(path.Ext(f.Name), ".zip") {
			if len(v.Files) < domain.MoveListsShown {
				v.Files = append(v.Files, f)
			}
			continue
		}
		v.Documents++
		folders[path.Dir(f.Name)] = true
	}
	v.Folders = len(folders)
	v.Stage = "hand"
	if st.Run != "" {
		if v.Since, err = m.since(ctx, lastLoad(st)); err != nil {
			return nil, err
		}
	}
	if !st.Ready || v.Sending > none && st.Run == "" {
		return v, nil
	}
	if len(st.Files) == none { // in, and the export has been deleted
		v.Stage = "done"
		v.finish(st)
		return v, nil
	}
	r, err := m.reading(ctx, st)
	if err != nil {
		return nil, err
	}
	f := r.found
	v.Bad = append(v.Bad, r.bad...)
	v.Documents = len(r.docs)
	v.Matched, v.Columns = f.Matched, f.Columns
	v.Questions, v.Problems = append(v.Questions, f.Questions...), append(v.Problems, f.Problems...)
	v.tiles(&f.Plan)
	v.Kinds = []movein.Option{}
	for _, k := range movein.ListNames {
		v.Kinds = append(v.Kinds, movein.Option{Value: string(k.List), Label: k.Name})
	}
	for _, l := range f.Matches {
		out := moveList{ID: l.ID, Name: l.Name(), List: string(l.List), Rows: len(l.Rows), Fields: movein.Fields(l.List), Columns: []moveColumn{}}
		for _, c := range l.Columns {
			if c.Filled == none {
				continue
			}
			field := c.Field
			if field == "" {
				field = "note"
			}
			out.Columns = append(out.Columns, moveColumn{ID: movein.ColumnID(l, c), Label: c.Label(), Kind: string(c.Kind), Field: field, By: c.By})
		}
		v.Lists = append(v.Lists, out)
	}
	_, _, v.AI = m.app.hintModel(ctx)
	if v.AI {
		for _, q := range f.Questions {
			if q.About != "" {
				v.Told = append(v.Told, q.About)
			}
		}
		m.think(ctx, st, p, f.Questions)
		v.Thinking = m.thinking
	}
	v.Balances, v.Checked = f.Money() || f.Plan.Old.Trust+f.Plan.Old.Owed+f.Plan.Old.Unbilled != 0, f.Plan.TrustChecked
	names, cases := map[string]string{}, map[string]string{}
	for _, v := range f.Plan.People {
		names[v.Key] = v.Name()
	}
	for _, c := range f.Plan.Cases {
		cases[c.Key] = c.Number + " " + c.Name
	}
	for _, t := range f.Plan.Trust {
		v.Trust = append(v.Trust, moveClient{names[t.Client], cases[t.Case], t.Cents, t.Cents})
	}
	if st.People != nil && v.Balances {
		if v.Accounts, err = m.accounts(ctx, p); err != nil {
			return nil, err
		}
	}
	switch {
	case st.Money != nil || st.People != nil && !v.Balances:
		v.Stage = "done"
		v.finish(st)
	case st.People != nil:
		v.Stage = "money"
	case len(f.Questions) > none:
		v.Stage = "ask"
	case st.Practice != nil && st.Practice.Of == st.of():
		v.Stage = "people"
	default:
		v.Stage = "practice"
	}
	return v, nil
}

func lastLoad(st *moveState) time.Time {
	if st.Money != nil {
		return st.Money.At
	}
	if st.People != nil {
		return st.People.At
	}
	return time.Now()
}

func (v *moveView) finish(st *moveState) {
	v.Same = st.People != nil && st.People.same() && (st.Money == nil || st.Money.same())
	v.Problems = nil
	if st.People != nil {
		v.Problems = st.People.Left
	}
}

func (v *moveView) tiles(p *movein.Plan) {
	t := p.Totals()
	add := func(n int, one, many string) {
		if n > none {
			name := many
			if n == 1 {
				name = one
			}
			v.Tiles = append(v.Tiles, moveTile{moveCommas(n), name})
		}
	}
	add(t.People, "person or company", "people and companies")
	add(t.Cases, "case", "cases, "+moveCommas(t.Open)+" open")
	add(t.Docs, "document", "documents")
	add(t.Events, "date coming up", "dates coming up")
	add(t.Notes, "note", "notes")
	if t.Invoices > none {
		v.Tiles = append(v.Tiles, moveTile{movein.Dollars(t.Owed), moveMany(t.Invoices, "open invoice", "open invoices")})
	}
	if t.TimeEntries > none {
		v.Tiles = append(v.Tiles, moveTile{movein.Dollars(t.Unbilled), "time not billed yet"})
	}
	if old := p.Old; old.TrustClients > none { // all of it, before every case it is for is settled
		v.Tiles = append(v.Tiles, moveTile{movein.Dollars(old.Trust), "in trust, for " + moveMany(old.TrustClients, "client", "clients")})
	}
}

func moveMany(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return moveCommas(n) + " " + many
}

func moveCommas(n int) string {
	return strings.TrimSuffix(strings.TrimPrefix(movein.Dollars(int64(n)*100), "$"), ".00")
}

func (m *moveIn) accounts(ctx context.Context, p domain.Principal) ([]movein.Option, error) {
	t := &moveTarget{app: m.app, p: p}
	var got struct {
		Data []struct {
			ID       string `json:"id"`
			Bank     string `json:"bank"`
			Name     string `json:"name"`
			LastFour string `json:"last_four"`
			Active   bool   `json:"active"`
		} `json:"data"`
	}
	if err := t.call(ctx, http.MethodGet, "/api/v1/trust-accounts", "", nil, &got); err != nil {
		return nil, err
	}
	out := []movein.Option{}
	for _, a := range got.Data {
		if a.Active {
			out = append(out, movein.Option{Value: a.ID, Label: a.Bank + ", " + a.Name + " ending " + a.LastFour})
		}
	}
	return out, nil
}

// moveInReport is the whole result as a spreadsheet, for the firm's own records.
func (u *UI) moveInReport(w http.ResponseWriter, r *http.Request) {
	p, err := u.moveInPrincipal(r)
	if err != nil {
		pasuError(w, r, err)
		return
	}
	v, err := u.App.moveIn.view(r.Context(), p)
	if err != nil {
		pasuError(w, r, err)
		return
	}
	var b bytes.Buffer
	c := csv.NewWriter(&b)
	from := v.From
	if from == "" {
		from = "Old program"
	}
	_ = c.Write([]string{"What", from, "Togavsu", "Same"})
	for _, res := range []*moveResult{v.People, v.Money} {
		if res == nil {
			continue
		}
		for _, l := range res.Lines {
			was, now := strconv.FormatInt(l.Old, 10), strconv.FormatInt(l.New, 10)
			if l.Money {
				was, now = movein.Dollars(l.Old), movein.Dollars(l.New)
			}
			_ = c.Write([]string{l.Name, was, now, map[bool]string{true: "Yes", false: "No"}[l.Old == l.New]})
		}
		for _, x := range res.Wrong {
			_ = c.Write([]string{"Came back different", x})
		}
	}
	for _, x := range v.Problems {
		for _, item := range append([]string{""}, x.Items...) {
			_ = c.Write([]string{x.Text, item})
		}
	}
	c.Flush()
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="move-in-report.csv"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b.Bytes())
}
