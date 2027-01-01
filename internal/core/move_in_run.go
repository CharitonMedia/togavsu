package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/movein"
)

// The steps of a move, each of them work that outlasts the press that starts it: the
// practice copy, the load of people and cases, the load of money, and taking it all out.
// A step that is cut off by a restart goes on when the page is next opened.

// start begins a step for an administrator.
func (m *moveIn) start(ctx context.Context, p domain.Principal, kind, passphrase string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, err := m.state(ctx)
	if err != nil {
		return err
	}
	if m.job != nil {
		return domain.Conflict("Togavsu is still working on the last step. Wait for it to finish.")
	}
	if kind != moveOut {
		r, err := m.reading(ctx, st)
		if err != nil {
			return err
		}
		if err := m.may(st, r.found, kind); err != nil {
			return err
		}
	} else if st.Run == "" || st.Backup == "" {
		return domain.Conflict("There is nothing to take out.")
	}
	st.Job, st.By, st.Failed = kind, string(p.UserID), ""
	if err := m.save(ctx); err != nil {
		return err
	}
	m.launch(st, kind, passphrase)
	return nil
}

// may is what has to be true before a step.
func (m *moveIn) may(st *moveState, f *movein.Found, kind string) error {
	switch {
	case !st.Ready:
		return domain.Conflict("Say that's everything first.")
	case len(f.Questions) > none:
		return domain.Conflict("There are questions to answer first.")
	case kind == movePractice && st.Run != "":
		return domain.Conflict("These records are already in.")
	case kind != movePractice && (st.Practice == nil || st.Practice.Of != st.of()):
		return domain.Conflict("The practice run has to come first.")
	case kind == movePeople && st.People != nil, kind == moveMoney && st.Money != nil:
		return domain.Conflict("These records are already in.")
	}
	if kind != moveMoney {
		return nil
	}
	switch {
	case st.People == nil:
		return domain.Conflict("The people and cases come first.")
	case len(f.Stopped()) > none:
		return domain.Conflict("Some of the money doesn't match yet, so none of it can go in.")
	case !st.moneyProved():
		return domain.Conflict("The money didn't add up in the practice run, so none of it can go in.")
	case len(f.Plan.Trust) > none && !st.Bank.known():
		return domain.Conflict("Say which bank account holds the trust money first.")
	}
	return nil
}

func (b moveBank) known() bool {
	return b.Account != "" || b.Bank != "" && b.Name != "" && moveLastFour.MatchString(b.LastFour)
}

var moveLastFour = regexp.MustCompile(`^\d{4}$`)

// moneyProved reports whether every dollar came back right in the practice copy.
func (st *moveState) moneyProved() bool {
	if st.Practice == nil {
		return false
	}
	for _, l := range st.Practice.Lines {
		if l.Money && l.Old != l.New {
			return false
		}
	}
	return true
}

// launch runs a step in the background. Callers hold mu.
func (m *moveIn) launch(st *moveState, kind, passphrase string) {
	if m.shut {
		return
	}
	ctx, stop := context.WithCancel(context.Background())
	m.job, m.stop = &moveJob{Kind: kind, Step: "Getting ready"}, stop
	m.working.Add(1)
	go func() {
		defer m.working.Done()
		defer stop()
		err := m.step(ctx, st, kind, passphrase)
		m.mu.Lock()
		defer m.mu.Unlock()
		m.job = nil
		if m.shut || errors.Is(err, context.Canceled) {
			return // it goes on the next time the page is opened
		}
		st.Job = ""
		if err != nil {
			log.Printf("core: move in: %s: %v", kind, err)
			st.Failed = moveFailure(err)
		} else if kind == moveOut {
			st.Job = moveOut // the restart that follows ends it
		}
		if err := m.save(context.WithoutCancel(ctx)); err != nil {
			log.Printf("core: move in: record the step: %v", err)
		}
	}()
}

// moveFailure is what the page says of a step that stopped.
func moveFailure(err error) string {
	var api *domain.APIError
	if errors.As(err, &api) {
		who := ""
		if at := strings.Index(err.Error(), ": "); at > 0 && !strings.HasPrefix(err.Error(), api.Error()) {
			who = err.Error()[:at] + ": "
		}
		return who + api.Message
	}
	return "Togavsu couldn't finish this step. What is in stays in, and trying again goes on from there."
}

func (m *moveIn) tell(total int) func(string, int) {
	return func(step string, done int) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.job != nil {
			m.job.Step, m.job.Done, m.job.Total = step, done, total
		}
	}
}

// step does one step. st's own fields are only touched with mu held.
func (m *moveIn) step(ctx context.Context, st *moveState, kind, passphrase string) error {
	p, err := m.app.pasuSchedulePrincipal(ctx, domain.ID(st.By))
	if err != nil {
		return err
	}
	if !p.HasRole(domain.RoleAdmin) {
		return domain.Forbidden("Only an administrator can move a firm in.")
	}
	real := &moveTarget{app: m.app, p: p, run: st.Run, ids: map[string]string{}, sums: map[string]string{}}
	if kind == moveOut {
		return m.takeOut(ctx, real, st, passphrase)
	}
	m.mu.Lock()
	r, err := m.reading(ctx, st)
	of, bank := st.of(), st.Bank
	m.mu.Unlock()
	if err != nil {
		return err
	}
	real.open = func(path string) (io.ReadCloser, error) {
		if open := r.open[path]; open != nil {
			return open()
		}
		return nil, errors.New("the file is gone from the export")
	}
	plan := &r.found.Plan
	if kind == movePractice {
		if err := real.clash(ctx, plan); err != nil {
			return err
		}
		app, done, err := m.practice(ctx)
		if err != nil {
			return err
		}
		defer done()
		t := *real
		t.app, t.run, t.ids = app, "practice", map[string]string{}
		if len(plan.Trust) > none {
			bank = moveBank{Bank: "Practice", Name: "Practice", LastFour: "0000", AsOf: bank.AsOf}
		}
		if err := t.floor(ctx, plan); err != nil {
			return err
		}
		ops, err := t.peopleOps(ctx, plan)
		if err != nil {
			return err
		}
		money, err := t.moneyOps(ctx, plan, bank)
		if err != nil {
			return err
		}
		return m.finish(ctx, &t, st, r.found, append(ops, money...), kind, of)
	}
	if kind == movePeople {
		if err := m.begin(ctx, real, st, plan); err != nil {
			return err
		}
	}
	real.run = st.Run
	if err := real.openLog(filepath.Join(m.dir, "loads")); err != nil {
		return err
	}
	defer real.log.Close()
	// Doc Tender would send years of old documents to an AI, so it rests during a load.
	if err := m.restTender(ctx, st, p, true); err != nil {
		return err
	}
	var ops []moveOp
	if kind == movePeople {
		ops, err = real.peopleOps(ctx, plan)
	} else if err = real.floor(ctx, plan); err == nil {
		ops, err = real.moneyOps(ctx, plan, bank)
	}
	if err == nil {
		err = m.finish(ctx, real, st, r.found, ops, kind, of)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return errors.Join(err, m.restTender(ctx, st, p, false))
}

// begin makes the backup that taking it all out goes back to, and then names the load in
// the database, which that backup doesn't have.
func (m *moveIn) begin(ctx context.Context, t *moveTarget, st *moveState, plan *movein.Plan) error {
	if st.Run != "" {
		return nil
	}
	if err := t.clash(ctx, plan); err != nil {
		return err
	}
	m.tell(none)("Making a backup to go back to", none)
	var made struct {
		ID string `json:"id"`
	}
	if err := t.call(ctx, http.MethodPost, "/api/v1/backups", "", map[string]any{}, &made); err != nil {
		return err
	}
	run, err := domain.NewID()
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st.Backup, st.Run = made.ID, string(run)
	if err := m.save(ctx); err != nil {
		return err
	}
	return m.app.Settings.PutMoveIn(ctx, st.Run, t.p)
}

func (m *moveIn) restTender(ctx context.Context, st *moveState, p domain.Principal, rest bool) error {
	const key = "doctender.enabled"
	m.mu.Lock()
	defer m.mu.Unlock()
	if rest {
		now, err := m.app.Settings.Get(ctx, key)
		if err != nil || now != "true" {
			return err
		}
		st.Tender = now
		if err := m.save(ctx); err != nil {
			return err
		}
		_, err = m.app.Settings.Set(ctx, key, "false", p)
		return err
	}
	if st.Tender == "" {
		return nil
	}
	_, err := m.app.Settings.Set(ctx, key, st.Tender, p)
	st.Tender = ""
	return err
}

// finish loads, reads everything back, and records the two side by side.
func (m *moveIn) finish(ctx context.Context, t *moveTarget, st *moveState, f *movein.Found, ops []moveOp, kind, of string) error {
	tell := m.tell(len(ops) * 2)
	if err := t.load(ctx, ops, tell); err != nil {
		return err
	}
	got, err := t.prove(ctx, ops, func(step string, done int) { tell(step, len(ops)+done) })
	if err != nil {
		return err
	}
	res := &moveResult{At: m.app.now(), Lines: moveLines(f, kind, got), Wrong: got.wrong, Left: f.Problems, Of: of}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch kind {
	case movePractice:
		st.Practice = res
	case movePeople:
		st.People = res
	case moveMoney:
		st.Money = res
	}
	return nil
}

// clash refuses a load whose case numbers Togavsu already uses, before anything goes in.
func (t *moveTarget) clash(ctx context.Context, plan *movein.Plan) error {
	used := map[string]bool{}
	for cursor := ""; ; {
		var got struct {
			Data []struct {
				Number string `json:"number"`
			} `json:"data"`
			Page struct {
				Next string `json:"next_cursor"`
			} `json:"page"`
		}
		q := url.Values{"limit": {"100"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		if err := t.call(ctx, http.MethodGet, "/api/v1/matters?"+q.Encode(), "", nil, &got); err != nil {
			return err
		}
		for _, v := range got.Data {
			used[v.Number] = true
		}
		if cursor = got.Page.Next; cursor == "" {
			break
		}
	}
	n, first := none, ""
	for _, c := range plan.Cases {
		if used[c.Number] {
			if n++; first == "" {
				first = c.Number
			}
		}
	}
	if n > none {
		return domain.Conflict(fmt.Sprintf("Togavsu already has a case numbered %s, and %d of the old ones use numbers that are taken here. Nothing went in.", first, n))
	}
	return nil
}

// takeOut restores the backup made just before the load. The administrator types the
// backup passphrase, as any restore asks.
func (m *moveIn) takeOut(ctx context.Context, t *moveTarget, st *moveState, passphrase string) error {
	if passphrase == "" {
		return domain.Conflict("Type the backup passphrase to take the records out.")
	}
	m.tell(none)("Taking it all out", none)
	return t.call(ctx, http.MethodPost, "/api/v1/restores", "", map[string]any{"backup_id": st.Backup, "passphrase": passphrase, "warning_minutes": none,
		"reason": "The records from the old program are being taken out again."}, nil)
}

// moveCounted are the records that since counts, each in its table.
var moveCounted = []string{"contacts", "matters", "notes", "time_entries", "expenses", "invoices", "payments", "trust_ledger", "files", "calendar_events"}

// since counts what people have added after the load, which taking it out would lose.
func (m *moveIn) since(ctx context.Context, after time.Time) (map[string]int, error) {
	out := map[string]int{}
	for _, table := range moveCounted {
		var n int
		if err := m.app.Pool.QueryRowContext(ctx, "SELECT count(*) FROM core."+table+" WHERE created_at > $1", domain.UnixMicroUTC(after)).Scan(&n); err != nil {
			return nil, err
		}
		if n > none {
			out[table] = n
		}
	}
	return out, nil
}

// errNoPractice is an install whose database has no room set aside for the practice copy.
var errNoPractice = domain.Conflict("Togavsu has no place for a practice copy yet. It is made the next time Togavsu updates, or when you run docker compose up -d on the server.")

// practiceDSN is the practice copy's database, beside the real one.
func practiceDSN(dsn string) (string, string, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return "", "", errors.New("core: database url does not parse")
	}
	name := strings.TrimPrefix(u.Path, "/") + moveDBSuffix
	u.Path = "/" + name
	return u.String(), name, nil
}

var movePlainName = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

// EnsurePracticeDatabase sets aside the empty database that a practice run of a move in
// loads into. The app's own login may not create databases, so core migrate, which has a
// superuser, does it. It belongs to that login and holds nothing between runs.
func EnsurePracticeDatabase(ctx context.Context, dsn, adminDSN string) error {
	to, name, err := practiceDSN(dsn)
	if err != nil {
		return err
	}
	u, err := url.Parse(to)
	if err != nil || u.User == nil {
		return errors.New("core: database url has no login")
	}
	owner := u.User.Username()
	if !movePlainName.MatchString(name) || !movePlainName.MatchString(owner) {
		return errors.New("core: the database or its login has a name this can't use")
	}
	admin, err := db.OpenPostgres(adminDSN, "")
	if err != nil {
		return err
	}
	defer admin.Close()
	var there bool
	if err := admin.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, name).Scan(&there); err != nil || there {
		return err
	}
	_, err = admin.ExecContext(ctx, "CREATE DATABASE "+name+" OWNER "+owner)
	return err
}

// emptyPractice clears the practice database.
func emptyPractice(ctx context.Context, dsn string) error {
	pool, err := db.OpenPostgres(dsn, "")
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := pool.PingContext(ctx); err != nil {
		if strings.Contains(err.Error(), "3D000") { // no such database
			return errNoPractice
		}
		return err
	}
	_, err = pool.ExecContext(ctx, "DROP SCHEMA IF EXISTS core CASCADE")
	return err
}

// refuse is an outside service for the practice copy, which reaches none.
type refuse struct{}

func (refuse) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("the practice copy reaches nothing outside")
}

// openPractice starts a second, empty Togavsu in this process on the practice database:
// the same code and the same checks, with no mail, no background work, no supervisor and
// nothing outside. The firm's people and kinds of cases are copied in, since a load names
// them. done takes it all away.
func (m *moveIn) openPractice(ctx context.Context, cfg Config) (*App, func(), error) {
	dsn, _, err := practiceDSN(m.dsn)
	if err != nil {
		return nil, nil, err
	}
	if err := emptyPractice(ctx, dsn); err != nil {
		return nil, nil, err
	}
	dir := filepath.Join(m.dir, "practice")
	if err := errors.Join(os.RemoveAll(dir), os.MkdirAll(dir, 0o700)); err != nil {
		return nil, nil, err
	}
	app, err := Open(ctx, Config{DatabaseURL: dsn, Key: cfg.Key, Domain: cfg.Domain, Now: cfg.Now, MailEvery: -domain.MoveClearLimit, NoBackground: true, DataDir: dir, SetupLog: io.Discard,
		SupervisorURL: "http://127.0.0.1:1", BackupPassphraseFile: filepath.Join(dir, "none"), SupervisorMailOutbox: filepath.Join(dir, "none-mail"),
		WordcraftCLI: cfg.WordcraftCLI, EditorDist: cfg.EditorDist, MarketplaceHTTP: &http.Client{Transport: refuse{}}})
	if err != nil {
		return nil, nil, err
	}
	done := func() {
		if err := app.Close(); err != nil {
			log.Printf("core: move in: close the practice copy: %v", err)
		}
		ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), domain.MoveClearLimit)
		defer stop()
		if err := errors.Join(emptyPractice(ctx, dsn), os.RemoveAll(dir)); err != nil {
			log.Printf("core: move in: clear the practice copy: %v", err)
		}
	}
	app.ready.Store(true) // it is never set up, and never signed in to
	if err := m.copyFirm(ctx, app); err != nil {
		done()
		return nil, nil, err
	}
	return app, done, nil
}

// copyFirm gives the practice copy the people who work here and the few settings a load
// depends on.
func (m *moveIn) copyFirm(ctx context.Context, to *App) error {
	rows, err := m.app.Pool.QueryContext(ctx, `SELECT row_to_json(u) FROM core.users u WHERE id <> ALL (SELECT id FROM core.users WHERE roles = '' OR roles = 'client')`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		var user map[string]any
		if err := rows.Scan(&raw); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &user); err != nil {
			return err
		}
		user["contact_id"] = nil
		if raw, err = json.Marshal(user); err != nil {
			return err
		}
		if _, err := to.Pool.ExecContext(ctx, `INSERT INTO core.users SELECT (json_populate_record(NULL::core.users, $1::json)).* ON CONFLICT DO NOTHING`, string(raw)); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	admin := domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceSystem}
	for _, key := range []string{settingTimeZone, "billing.time_increment_minutes", "billing.invoice_number_start", "practice.party_roles"} {
		v, err := m.app.Settings.Get(ctx, key)
		if err != nil {
			return err
		}
		if now, err := to.Settings.Get(ctx, key); err != nil || now == v {
			continue
		}
		if _, err := to.Settings.Set(ctx, key, v, admin); err != nil {
			return err
		}
	}
	areas, err := m.app.Practice.ListAreas(ctx, admin)
	if err != nil {
		return err
	}
	for _, a := range areas {
		if _, err := to.Practice.CreateArea(ctx, admin, a.Name, "", nil); err != nil {
			return err
		}
	}
	return nil
}
