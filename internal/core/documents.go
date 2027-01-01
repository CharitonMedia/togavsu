package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/calsync"
	"github.com/CharitonMedia/togavsu/internal/courtcal"
	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/editor"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/settings"
	"github.com/CharitonMedia/togavsu/web"
	editorpages "github.com/CharitonMedia/togavsu/web/templates/editor"
)

// DataDir is where the core keeps its own files in the image: upload staging and the
// default local-disk storage backend (a Docker volume in compose.yaml).
const DataDir = "/var/lib/togavsu-core"

// SupervisorMailOutboxPath is the default path of the supervisor notice file the core
// drains through systemMailer (CORE-05). Matches supervisor.MailOutboxDir/MailOutboxFile
// on the shared mail-outbox volume (not the supervisor data volume).
const SupervisorMailOutboxPath = "/var/lib/togavsu-mail/mail-outbox.jsonl"

// WordcraftCLI and EditorDist are where the core image puts LawCraft's headless build
// and its browser editor, both built at the pinned commit (PRD 8.20).
const (
	WordcraftCLI = "/usr/local/bin/wordcraft-cli"
	EditorDist   = "/usr/share/togavsu/editor"
)

// documents is the calendar, file store, editor and Doc Tender half of the running core.
type documents struct {
	Calendar  *calendar.Service
	CalSync   *calsync.Engine
	Files     *files.Service
	Editor    *editor.Service
	DocTender *doctender.Service
	Court     *courtcal.Service
	editorH   *editor.Handler
	calH      *calendar.Handler
	calSyncH  *calsync.Handler
	courtH    *courtcal.Handler
	filesH    *files.Handler
	tenderH   *doctender.Handler
	handlers  []http.Handler
	mail      adminMail
	// bg is work started by a request that outlives it (a storage move, a pull a push
	// notice starts); Close cancels it and waits.
	bgCtx  context.Context
	stopBg context.CancelFunc
	bg     sync.WaitGroup
	// bgClosed, under bgMu, says close has begun, so calendar sync starts no more work.
	bgMu     sync.Mutex
	bgClosed bool
}

// close stops request-started background work and waits for it.
func (d *documents) close() {
	d.bgMu.Lock()
	d.bgClosed = true
	d.bgMu.Unlock()
	if d.stopBg != nil {
		d.stopBg()
	}
	d.bg.Wait()
}

// background runs f on the background group and returns true, or returns false once
// close has begun. The lock keeps every start before close's wait.
func (d *documents) background(f func()) bool {
	d.bgMu.Lock()
	defer d.bgMu.Unlock()
	if d.bgClosed {
		return false
	}
	spawn(&d.bg, f)
	return true
}

// systemPrincipal is the actor for work no person started: Doc Tender's saves, drop
// folder takes and background moves. Its user row exists (ensureSystemUser) so
// saved_by and made_by keep their foreign keys; it has no roles and cannot sign in.
func systemPrincipal() domain.Principal {
	return domain.Principal{UserID: domain.SystemUserID, Source: domain.SourceSystem}
}

// ensureSystemUser writes the System user row once. It is inactive with no roles, so
// it never signs in, counts as a seat or reaches a role check.
func ensureSystemUser(ctx context.Context, pool *sql.DB, now time.Time) error {
	at := domain.UnixMicroUTC(now)
	_, err := pool.ExecContext(ctx, `INSERT INTO users (id, created_at, updated_at, created_by, name, email, roles, active,
default_hourly_rate_cents, contact_id, bar_number, bar_state) VALUES ($1,$2,$2,$1,'Togavsu system','system@togavsu.invalid','[]',0,0,NULL,'','')
ON CONFLICT (id) DO NOTHING`, string(domain.SystemUserID), at)
	return err
}

// adminMail is system mail to people: the admins (storage alerts, Doc Tender
// exceptions and the daily notice) or one address (calendar reminders).
type adminMail struct {
	pool *sql.DB
	mail interface {
		Send(context.Context, billing.Message) error
	}
}

func (m adminMail) Send(ctx context.Context, to, subject, body string) error {
	return m.mail.Send(ctx, billing.Message{To: []string{to}, Subject: subject, Text: body})
}

func (m adminMail) MailAdmins(ctx context.Context, subject, body string) error {
	to, err := usersWithRole(ctx, m.pool, domain.RoleAdmin)
	if err != nil {
		return err
	}
	var list []string
	for _, u := range to {
		list = append(list, u.Email)
	}
	if len(list) == 0 {
		return errors.New("no active admin to mail")
	}
	return m.mail.Send(ctx, billing.Message{To: list, Subject: subject, Text: body})
}

type person struct {
	ID    domain.ID
	Email string
	Roles []domain.Role
}

// usersWithRole lists active users holding any of roles. Roles are stored whole as JSON
// text and parsed here (PRD 6: no JSON operators in queries).
func usersWithRole(ctx context.Context, pool *sql.DB, roles ...domain.Role) ([]person, error) {
	rows, err := pool.QueryContext(ctx, `SELECT id, email, roles FROM users WHERE active = 1 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []person
	for rows.Next() {
		var p person
		var raw string
		if err := rows.Scan(&p.ID, &p.Email, &raw); err != nil {
			return nil, err
		}
		have, err := domain.ParseRoles(raw)
		if err != nil {
			continue
		}
		p.Roles = have
		pr := domain.Principal{UserID: p.ID, Roles: have}
		for _, r := range roles {
			if pr.HasRole(r) {
				out = append(out, p)
				break
			}
		}
	}
	return out, rows.Err()
}

// reviewNotices raises Doc Tender's review-queue notification for each admin, attorney
// and staff member in the shared notifications table (the bell and GET
// /api/v1/notifications). Each of them reaches every matter, so each one gets the notice.
type reviewNotices struct {
	pool *sql.DB
	now  func() time.Time
}

func (n reviewNotices) NotifyReviewers(ctx context.Context, kind, title, link string, matter domain.ID) error {
	people, err := usersWithRole(ctx, n.pool, domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff)
	if err != nil {
		return err
	}
	at := domain.UnixMicroUTC(n.now())
	for _, p := range people {
		id, err := domain.NewID()
		if err != nil {
			return err
		}
		var m any
		if !matter.IsZero() {
			m = string(matter)
		}
		if _, err := n.pool.ExecContext(ctx, `INSERT INTO notifications (id, created_at, updated_at, created_by, user_id, kind, title, link, matter_id, read_at)
VALUES ($1,$2,$2,$3,$4,$5,$6,$7,$8,0)`, string(id), at, string(domain.SystemUserID), string(p.ID), kind, title, link, m); err != nil {
			return err
		}
	}
	return nil
}

// documentsConfig is what openDocuments needs beyond the shared services.
type documentsConfig struct {
	CalendarProviders map[string]calsync.Connector
	DocTenderAdapters func(*doctender.Deps)
	DataDir           string // for editor run folders
	DocumentConverter func(context.Context, []byte, string, string) ([]byte, error)
	WordcraftCLI      string
	EditorDist        string
	ProviderURLs      map[string]string
	Connections       doctender.Connections
	Worker            string
}

// openFiles wires the one file store on the core pool before finance, so billing keeps
// receipts and invoice PDFs in it (billing.FileLink). It writes the System user and turns
// on practice's relational projection first: file rows reference matters, contacts and
// users by foreign key. Each new file version queues its Doc Tender job through
// OnVersion once openDocuments has made Doc Tender.
func openFiles(ctx context.Context, pool *sql.DB, aud *audit.Service, reg *settings.Registry, store *practice.Durable,
	matters domain.MatterReader, key []byte, dataDir string, now func() time.Time, mail *systemMailer) (*documents, error) {
	if err := ensureSystemUser(ctx, pool, now()); err != nil {
		return nil, fmt.Errorf("core: system user: %w", err)
	}
	if err := store.EnableProjection(ctx); err != nil {
		return nil, fmt.Errorf("core: practice projection: %w", err)
	}
	d := &documents{mail: adminMail{pool: pool, mail: mail}}
	fsvc, err := files.New(files.Config{
		Pool: pool, Audit: aud, Settings: reg, Directory: files.PracticeDirectory{Store: store}, Matters: matters, Mail: d.mail, Key: key,
		StagingDir: filepath.Join(dataDir, "staging"), Now: now,
		OnVersion: func(ctx context.Context, ev files.VersionCreated) {
			if d.DocTender != nil {
				d.DocTender.OnVersion(ctx, ev)
			}
		},
	})
	if err != nil {
		return nil, err
	}
	d.Files = fsvc
	// The first local-disk backend is the default until the admin picks another; an
	// install that already has backends keeps them.
	if _, err := fsvc.EnsureLocalDisk(ctx, domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceSystem},
		filepath.Join(dataDir, "files")); err != nil {
		return nil, fmt.Errorf("core: local disk storage: %w", err)
	}
	return d, nil
}

// openDocuments wires the calendar, the editor and Doc Tender beside the file store d
// holds, with practice's matter reader everywhere, so the same role and client rules
// apply to a file, its Markdown copy, its Doc Tender result, its deadlines and its events
// in every surface.
func openDocuments(ctx context.Context, d *documents, pool *sql.DB, aud *audit.Service, reg *settings.Registry, store *practice.Durable,
	svc *practice.Service, users calendar.Users, domainName string, cfg documentsConfig,
	p func(*http.Request) (domain.Principal, error), now func() time.Time) error {
	fsvc, mail, matters := d.Files, d.mail, svc.Policy.Matters
	d.bgCtx, d.stopBg = context.WithCancel(context.Background())
	// Calendar sync and the calendar need each other: the calendar pushes each write
	// through the engine, and the engine writes pulled changes through the calendar.
	engine, err := calsync.New(calsync.Deps{
		Store: calsync.NewPostgres(pool), Settings: reg, Audit: aud, Policy: svc.Policy, Users: users,
		Matter: func(ctx context.Context, id domain.ID) (calsync.MatterFacts, error) {
			view, err := svc.GetMatter(ctx, systemPrincipal(), id)
			if err != nil {
				return calsync.MatterFacts{}, err
			}
			return calsync.MatterFacts{Number: view.Matter.Number, ResponsibleAttorney: view.Matter.ResponsibleAttorneyID}, nil
		},
		Providers: calendarProviders(cfg.CalendarProviders), PublicURL: "https://" + domainName, Now: now,
	})
	if err != nil {
		return err
	}
	engine.UseBackground(d.bgCtx, d.background)
	cal, err := calendar.New(calendar.Deps{
		Store: calendar.NewPostgres(pool), Policy: svc.Policy, Matters: calendar.PracticeMatters{Svc: svc}, Users: users,
		Settings: reg, Audit: aud, Mailer: mail, Leads: dashboard.PG{DB: pool}, Wants: noticeWants(pool, reg), BaseURL: "https://" + domainName, Now: now, Sync: engine, Current: engine.Current,
	})
	if err != nil {
		return err
	}
	engine.UseCalendar(cal)
	d.Calendar, d.CalSync = cal, engine
	cli := &editor.CLI{Converter: cfg.DocumentConverter, Path: cfg.WordcraftCLI, TempDir: filepath.Join(cfg.DataDir, "runs")}
	if err := os.MkdirAll(cli.TempDir, os.ModePerm&0o700); err != nil {
		return err
	}
	ed, err := editor.New(editor.Config{Files: fsvc, Pool: pool, Audit: aud, Settings: reg, Users: users,
		Matters: editor.PracticeMatters{Svc: svc, Pool: pool}, CLI: cli, Now: now})
	if err != nil {
		return err
	}
	d.Editor = ed
	router := &doctender.Router{Settings: reg, BaseURLs: cfg.ProviderURLs, Connections: cfg.Connections}
	court, err := openCourtCalendar(pool, reg, cal, fsvc, svc, d.mail, router, now)
	if err != nil {
		return err
	}
	d.Court = court
	deps := doctender.Deps{
		Pool: pool, Files: fsvc, Settings: reg, Models: router, Matters: doctender.PracticeMatters{Store: store, Svc: svc}, MatterViews: matters,
		Mail: mail, Audit: aud, Notify: reviewNotices{pool: pool, now: now}, Docs: doctender.WordcraftCLI{Path: cfg.WordcraftCLI},
		System: systemPrincipal(), Worker: cfg.Worker, Now: now,
		OnPublished: func(ctx context.Context, pub doctender.Published) error {
			return enqueueCourtNotice(ctx, fsvc, court, pub)
		},
	}
	if _, err := exec.LookPath("tesseract"); err == nil {
		deps.Second = doctender.Tesseract{}
	}
	if _, err := exec.LookPath("ffmpeg"); err == nil {
		deps.Media = doctender.FFmpeg{}
	}
	if cfg.DocTenderAdapters != nil {
		cfg.DocTenderAdapters(&deps)
	}
	dt, err := doctender.New(deps)
	if err != nil {
		return err
	}
	router.Log = dt.CallLog()
	d.DocTender = dt
	fsvc.SetOnLink(func(ctx context.Context, from, to domain.ID, relationship string) error {
		if relationship != "attachment" {
			return nil
		}
		return court.NoteLinked(ctx, from, to)
	})

	sub, err := fs.Sub(web.Calendar, "templates/calendar")
	if err != nil {
		return err
	}
	ch, err := calendar.NewHandler(cal, sub, p)
	if err != nil {
		return err
	}
	d.calH = ch
	d.calSyncH = calsync.NewHandler(engine, p)
	d.calSyncH.People = func(ctx context.Context) ([]domain.User, error) { return firmUsers(ctx, pool) }
	if d.editorH, err = editor.NewHandler(ed, editorpages.FS, editor.DistDir(cfg.EditorDist), p); err != nil {
		return err
	}
	if sub, err = fs.Sub(web.Files, "templates/files"); err != nil {
		return err
	}
	fh, err := files.NewHandler(fsvc, sub, p)
	if err != nil {
		return err
	}
	d.filesH = fh
	fh.BackgroundContext = d.bgCtx
	fh.Background = func(f func()) { spawn(&d.bg, f) }
	fh.DocStatus = func(ctx context.Context, p domain.Principal, id domain.ID) (files.DocStatus, error) {
		st, err := dt.Status(ctx, p, id)
		if err != nil {
			return files.DocStatus{}, err
		}
		out := files.DocStatus{Label: st.Label}
		for _, f := range st.Flags {
			out.Flags = append(out.Flags, files.DocFlag{Kind: f.Kind, Label: f.Label, Detail: f.Detail, Open: f.Open})
		}
		return out, nil
	}
	fh.Summaries = dt.SummaryMap
	// The file page's controls: Doc Tender's active categories, the matter picker and the
	// names of the people who saved a version or made a change.
	fh.Categories = func(ctx context.Context, p domain.Principal) ([]files.CategoryOption, error) {
		cats, err := dt.ActiveCategories(ctx, p)
		if err != nil {
			return nil, err
		}
		out := make([]files.CategoryOption, len(cats))
		for i, c := range cats {
			out[i] = files.CategoryOption{Key: c.Key, Description: c.Description}
		}
		return out, nil
	}
	fh.Matters = svc.PickerMatters
	fh.People = func(ctx context.Context) ([]domain.User, error) { return firmUsers(ctx, pool) }
	fh.Labels = dt.FileLabels
	fh.DocViewer = func(ctx context.Context, p domain.Principal, id domain.ID) (files.DocViewer, error) {
		t, err := dt.Tender(ctx, p, id)
		if err != nil {
			return files.DocViewer{}, err
		}
		out := files.DocViewer{Label: t.Status.Label, Action: t.Action, ActionLabel: t.ActionLabel, Conversion: t.Conversion}
		for _, f := range t.Attention {
			out.Attention = append(out.Attention, files.DocFlag{Kind: f.Kind, Label: f.Label, Detail: f.Detail, Open: true})
		}
		for _, st := range t.Stages {
			out.Stages = append(out.Stages, files.DocStage{Name: st.Name, Status: st.Status, Label: st.Label, Detail: st.Detail})
		}
		return out, nil
	}
	if sub, err = fs.Sub(web.DocTender, "templates/doctender"); err != nil {
		return err
	}
	dh, err := doctender.NewHandler(dt, reg, sub, p)
	if err != nil {
		return err
	}
	d.tenderH = dh
	// The editor's routes go before files': /files/{id}/edit and the Files tab's
	// /files/static/{name} cannot share one ServeMux (editor.Handler.Owns).
	chCourt, err := courtcal.NewHandler(court, p)
	if err != nil {
		return err
	}
	chCourt.Matters = func(ctx context.Context, who domain.Principal) ([]courtcal.MatterOption, error) {
		lists, err := svc.PickerMatters(ctx, who)
		if err != nil {
			return nil, err
		}
		var out []courtcal.MatterOption
		for _, c := range lists.Pickable.Choices {
			out = append(out, courtcal.MatterOption{ID: c.ID, Label: c.Label})
		}
		return out, nil
	}
	chCourt.Save = courtSave(fsvc)
	chCourt.Read = courtRead(fsvc)
	chCourt.PageLimit = courtPageLimit(reg)
	d.courtH = chCourt
	d.handlers = []http.Handler{ch.Routes(), chCourt.Routes(), d.calSyncH.Routes(), d.editorH.Routes(), fh.UnassignedRoutes(), fh.Routes(), dh.Routes()}
	return nil
}

// runDocuments is the documents' background work until ctx ends: Doc Tender's worker
// (each file as it arrives, retries, the nightly sweep and the daily notice), the
// Files search text rebuild once at start, the drop folder scan, resuming storage moves
// a stopped core left running, and calendar reminders and the daily invoices.due_soon
// module events, and the hourly sweep of backup copies kept for an older supervisor.
// ponytail: ceiling: in-process tickers (drop folder every 10 seconds, reminders every
// minute) beside Doc Tender's Postgres-leased jobs. Upgrade path: the shared Postgres
// job queue (PRD 6) runs drop scans, moves and reminders as jobs. Trigger: a second
// core process, or the job-queue task.
func (a *App) runDocuments(ctx context.Context, dropEvery, remindEvery, sweepEvery time.Duration) {
	d := a.docs
	var wg sync.WaitGroup
	spawn(&wg, func() {
		if err := d.DocTender.Run(ctx); err != nil && ctx.Err() == nil {
			log.Printf("core: doc tender worker: %v", err)
		}
	})
	spawn(&wg, func() { rebuildSearchText(ctx, d.Files.RebuildSearchText, log.Printf) })
	spawn(&wg, func() {
		if err := d.Files.ResumeMoves(ctx); err != nil && ctx.Err() == nil {
			log.Printf("core: storage moves: %v", err)
		}
		tick(ctx, dropEvery, func() {
			if _, err := d.Files.ScanDrop(ctx); err != nil && ctx.Err() == nil {
				log.Printf("core: drop folder: %v", err)
			}
		})
	})
	spawn(&wg, func() {
		if d.Court != nil {
			if err := d.Court.Run(ctx); err != nil && ctx.Err() == nil {
				log.Printf("core: court calendar: %v", err)
			}
		}
	})
	spawn(&wg, func() {
		tick(ctx, remindEvery, func() {
			if _, err := d.Calendar.RunReminders(ctx); err != nil && ctx.Err() == nil {
				log.Printf("core: calendar reminders: %v", err)
			}
			// CORE-41: the daily invoices.due_soon module events ride the same tick.
			a.runDueSoon(ctx)
			// PRD 5.7: invoice autopay reads LawPay every payments.plan_poll_minutes.
			if a.Billing != nil {
				if err := a.Billing.PollAutopayIfDue(ctx); err != nil && ctx.Err() == nil {
					log.Printf("core: invoice autopay: %v", err)
				}
			}
			// Payment plans read LawPay every payments.plan_poll_minutes on the same tick.
			a.runPlanPoll(ctx)
		})
	})
	spawn(&wg, func() { tick(ctx, remindEvery, func() { a.runPasuSchedules(ctx) }) })
	spawn(&wg, func() { tick(ctx, remindEvery, func() { a.runPasuMeetings(ctx) }) })
	// Calendar sync pulls every calendar.sync_poll_minutes (batch 3 PRD 6.2).
	spawn(&wg, func() { d.CalSync.Run(ctx, log.Printf) })
	// Unfinished backup uploads and copies kept for an older supervisor are
	// cleared every hour.
	if a.backups != nil {
		spawn(&wg, func() { tick(ctx, sweepEvery, func() { a.backups.sweepHourly(ctx) }) })
	}
	wg.Wait()
}

// oneTask is one goroutine on a WaitGroup.
const oneTask = int(0) + 1

// spawn runs f on its own goroutine, counted on wg.
func spawn(wg *sync.WaitGroup, f func()) {
	wg.Add(oneTask)
	go func() {
		defer wg.Done()
		f()
	}()
}

func tick(ctx context.Context, every time.Duration, f func()) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		f()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// rebuildSearchText writes the Files search text that a carry-over left missing or
// out of date (files.Service.RebuildSearchText) and logs what it changed and any file
// it could not read. It runs once each time the background work starts: every
// bring-back stops and starts the cores, and the background work starts only after a
// restore's file bytes are back, so a Markdown copy brought back is read once it is in
// storage. A file it could not read is tried again at the next start.
func rebuildSearchText(ctx context.Context, rebuild func(context.Context) (files.SearchRebuild, error), logf func(string, ...any)) {
	n, err := rebuild(ctx)
	if n != (files.SearchRebuild{}) {
		logf("core: files search text: wrote %d, removed %d", n.Written, n.Removed)
	}
	if err != nil && ctx.Err() == nil {
		logf("core: files search text: %v", err)
	}
}
