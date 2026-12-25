package core

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/courtcal"
	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

func openCourtCalendar(pool *sql.DB, reg *settings.Registry, cal *calendar.Service, fsvc *files.Service, matters *practice.Service, mail adminMail, models doctender.Models, now func() time.Time) (*courtcal.Service, error) {
	return courtcal.New(courtcal.Deps{
		Store: courtcal.NewPostgres(pool), Cal: cal, Now: now,
		Zone:  func() *time.Location { return cal.Zone(context.Background()) },
		Model: courtModel{models},
		Text:  courtText(fsvc),
		CanRead: func(ctx context.Context, p domain.Principal, file domain.ID) error {
			_, err := fsvc.Get(ctx, p, file)
			return err
		},
		Version: func(ctx context.Context, file domain.ID) (domain.ID, error) {
			f, err := fsvc.Get(ctx, systemPrincipal(), file)
			if err != nil || f.CurrentVersionID == nil {
				return "", err
			}
			return *f.CurrentVersionID, nil
		},
		Placement: func(ctx context.Context, file domain.ID) (domain.ID, error) {
			f, err := fsvc.Get(ctx, systemPrincipal(), file)
			if err != nil || f.MatterID == nil {
				return "", err
			}
			return *f.MatterID, nil
		},
		Rules: courtRules(reg),
		Matter: func(ctx context.Context, id domain.ID) (string, domain.ID, error) {
			view, err := matters.GetMatter(ctx, systemPrincipal(), id)
			if err != nil {
				return "", "", err
			}
			return view.Matter.Status, view.Matter.ResponsibleAttorneyID, nil
		},
		SeeMatter: func(ctx context.Context, p domain.Principal, id domain.ID) error {
			_, err := matters.GetMatter(ctx, p, id)
			return err
		},
		Restricted: func(ctx context.Context, file domain.ID) (bool, error) {
			f, err := fsvc.Get(ctx, systemPrincipal(), file)
			if err != nil {
				return false, err
			}
			return f.AttorneyOnly, nil
		},
		Readers: courtReaders(pool, matters),
		Wants:   courtWants(pool, reg),
		Notify:  courtNotify(pool, now),
		Mail:    mail.Send,
		Address: func(ctx context.Context, user domain.ID) (string, error) {
			var email string
			err := pool.QueryRowContext(ctx, `SELECT email FROM users WHERE id = $1 AND active = 1`, string(user)).Scan(&email)
			return email, err
		},
		System: systemPrincipal(),
		Worker: "court-calendar",
		Timing: courtTiming(reg),
	})
}

func courtTiming(reg *settings.Registry) func(context.Context) courtcal.JobTiming {
	return func(ctx context.Context) courtcal.JobTiming {
		return courtcal.JobTiming{
			Lease:           courtDuration(ctx, reg, "courtcal.job_lease"),
			Retry:           courtDuration(ctx, reg, "courtcal.retry_wait"),
			Poll:            courtDuration(ctx, reg, "courtcal.poll_interval"),
			MissingAttempts: courtInt(ctx, reg, "courtcal.missing_attempts"),
			ExtractAttempts: courtInt(ctx, reg, "courtcal.extract_attempts"),
		}
	}
}

func courtDuration(ctx context.Context, reg *settings.Registry, key string) time.Duration {
	var unset time.Duration
	raw, err := reg.Get(ctx, key)
	d, perr := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil || perr != nil || d <= unset {
		d, perr = time.ParseDuration(settingDefault(key))
		if perr != nil || d <= unset {
			return unset
		}
	}
	return d
}

func courtInt(ctx context.Context, reg *settings.Registry, key string) int {
	var unset int
	raw, err := reg.Get(ctx, key)
	n, perr := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || perr != nil || n <= unset {
		n, perr = strconv.Atoi(strings.TrimSpace(settingDefault(key)))
		if perr != nil || n <= unset {
			return unset
		}
	}
	return n
}

func settingDefault(key string) string {
	for _, def := range settings.Definitions() {
		if def.Key == key {
			return def.Default
		}
	}
	return ""
}

type courtModel struct{ models doctender.Models }

func (c courtModel) Extract(ctx context.Context, text string) ([]courtcal.Candidate, error) {
	if c.models == nil {
		return nil, nil
	}
	ready, err := c.models.Ready(ctx)
	if err != nil || !ready {
		return nil, err
	}
	resp, err := c.models.Call(ctx, doctender.Request{
		Task: doctender.TaskLabeling, System: courtcal.ModelPrompt(), JSON: true,
		Parts: []doctender.Part{{Text: courtcal.ModelDocument(text)}},
	})
	if err != nil {
		return nil, err
	}
	return courtcal.ParseModel(resp.Text), nil
}

func courtText(fsvc *files.Service) func(context.Context, courtcal.Job) (string, error) {
	return func(ctx context.Context, j courtcal.Job) (string, error) {
		if !j.RenditionID.IsZero() {
			dl, err := fsvc.OpenRendition(ctx, systemPrincipal(), j.FileID, j.RenditionID, true)
			if err != nil {
				return "", err
			}
			defer dl.Close()
			b, err := io.ReadAll(io.LimitReader(dl.Body, 2<<20))
			return string(b), err
		}
		if j.VersionID.IsZero() {
			return "", nil
		}
		dl, err := fsvc.OpenForProcessing(ctx, systemPrincipal(), j.FileID, j.VersionID)
		if err != nil {
			return "", nil
		}
		defer dl.Close()
		if !strings.HasPrefix(dl.MediaType, "text/") {
			return "", nil
		}
		b, err := io.ReadAll(io.LimitReader(dl.Body, 2<<20))
		return string(b), err
	}
}

func courtPageLimit(reg *settings.Registry) func(context.Context) (int, int, error) {
	return func(ctx context.Context) (int, int, error) {
		def, err := courtIntSetting(ctx, reg, "api.page_size")
		if err != nil {
			return 0, 0, err
		}
		max, err := courtIntSetting(ctx, reg, "api.max_page_size")
		return def, max, err
	}
}

func courtIntSetting(ctx context.Context, reg *settings.Registry, key string) (int, error) {
	raw, err := reg.Get(ctx, key)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 1 {
		return 0, domain.Invalid(key, key+" is not a positive number")
	}
	return n, nil
}

func enqueueCourtNotice(ctx context.Context, fsvc *files.Service, court *courtcal.Service, pub doctender.Published) error {
	var b strings.Builder
	unreadable := false
	if f, err := fsvc.Get(ctx, systemPrincipal(), pub.FileID); err == nil {
		b.WriteString(f.Name)
		b.WriteByte('\n')
	}
	if !pub.RenditionID.IsZero() {
		dl, err := fsvc.OpenRendition(ctx, systemPrincipal(), pub.FileID, pub.RenditionID, true)
		if err != nil {
			unreadable = true
		} else {
			buf, rerr := io.ReadAll(io.LimitReader(dl.Body, 8192))
			dl.Close()
			if rerr != nil {
				unreadable = true
			} else {
				b.Write(buf)
			}
		}
	}
	waiting, err := court.HasJob(ctx, pub.FileID, pub.VersionID)
	if err != nil {
		return err
	}
	if !courtcal.AttachPublication(waiting, pub.Category, b.String(), unreadable) {
		return nil
	}
	_, err = court.Enqueue(ctx, courtcal.Job{
		FileID: pub.FileID, VersionID: pub.VersionID, RenditionID: pub.RenditionID, MatterID: pub.MatterID,
	})
	return err
}

func courtRules(reg *settings.Registry) func(context.Context) ([]courtcal.Rule, error) {
	return func(ctx context.Context) ([]courtcal.Rule, error) {
		raw, err := reg.Get(ctx, "courtcal.deadline_rules")
		if err != nil || strings.TrimSpace(raw) == "" || strings.TrimSpace(raw) == "[]" {
			return nil, nil
		}
		var rows []struct {
			Phrase     string `json:"phrase"`
			Anchor     string `json:"anchor"`
			OffsetDays int    `json:"offset_days"`
			Title      string `json:"title"`
		}
		if json.Unmarshal([]byte(raw), &rows) != nil {
			return nil, nil
		}
		var out []courtcal.Rule
		for _, row := range rows {
			if strings.TrimSpace(row.Phrase) == "" || row.OffsetDays == 0 {
				continue
			}
			out = append(out, courtcal.Rule{Phrase: row.Phrase, Anchor: row.Anchor, OffsetDays: row.OffsetDays, Title: row.Title, Active: true})
		}
		return out, nil
	}
}

func courtReaders(pool *sql.DB, matters *practice.Service) func(context.Context, domain.ID) ([]domain.Principal, error) {
	return func(ctx context.Context, matter domain.ID) ([]domain.Principal, error) {
		people, err := usersWithRole(ctx, pool, domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff)
		if err != nil {
			return nil, err
		}
		return courtNoticeReaders(people), nil
	}
}

// courtNoticeReaders notifies the active admins, attorneys and staff the lookup returned,
// with the roles stored for each user. A responsible attorney who is not in that
// lookup is not given an attorney role.
func courtNoticeReaders(people []person) []domain.Principal {
	var out []domain.Principal
	seen := map[domain.ID]bool{}
	for _, person := range people {
		if person.ID.IsZero() || seen[person.ID] {
			continue
		}
		seen[person.ID] = true
		out = append(out, domain.Principal{UserID: person.ID, Roles: append([]domain.Role{}, person.Roles...), Source: domain.SourceUI})
	}
	return out
}

func courtWants(pool *sql.DB, reg *settings.Registry) func(context.Context, domain.ID, string) (bool, error) {
	return func(ctx context.Context, user domain.ID, channel string) (bool, error) {
		raw, err := reg.Get(ctx, "notifications.defaults")
		if err != nil {
			raw = domain.DefaultNotificationPrefs
		}
		var firm struct {
			Email []string `json:"email"`
			InApp []string `json:"in_app"`
		}
		_ = json.Unmarshal([]byte(raw), &firm)
		var inApp, email int
		err = pool.QueryRowContext(ctx, `SELECT in_app, email FROM notification_preferences WHERE user_id = $1 AND kind = 'court_calendar'`, string(user)).Scan(&inApp, &email)
		if errors.Is(err, sql.ErrNoRows) {
			if channel == "email" {
				return containsStr(firm.Email, "court_calendar"), nil
			}
			return containsStr(firm.InApp, "court_calendar"), nil
		}
		if err != nil {
			return false, err
		}
		if channel == "email" {
			return email == 1, nil
		}
		return inApp == 1, nil
	}
}

func containsStr(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

func courtNotify(pool *sql.DB, now func() time.Time) func(context.Context, courtcal.Notice) error {
	return func(ctx context.Context, n courtcal.Notice) error {
		id, err := domain.NewID()
		if err != nil {
			return err
		}
		at := domain.UnixMicroUTC(now())
		var matter any
		if !n.Matter.IsZero() {
			matter = string(n.Matter)
		}
		_, err = pool.ExecContext(ctx, `INSERT INTO notifications (id, created_at, updated_at, created_by, user_id, kind, title, link, matter_id, read_at)
VALUES ($1,$2,$2,$3,$4,'court_calendar',$5,$6,$7,0)`,
			string(id), at, string(domain.SystemUserID), string(n.User), n.Title, n.Link, matter)
		return err
	}
}

func courtSave(fsvc *files.Service) func(context.Context, domain.Principal, domain.ID, string, string, []byte) (courtcal.Source, error) {
	return func(ctx context.Context, p domain.Principal, matter domain.ID, name, media string, body []byte) (courtcal.Source, error) {
		f, err := fsvc.Create(ctx, p, files.NewFile{
			Name: name, MatterID: matter, MediaType: media, Source: "upload", How: "upload",
		}, bytes.NewReader(body), int64(len(body)))
		if err != nil {
			return courtcal.Source{}, err
		}
		src := courtcal.Source{FileID: f.ID, MatterID: matter, Name: f.Name, AttorneyOnly: f.AttorneyOnly}
		if f.CurrentVersionID != nil {
			src.VersionID = *f.CurrentVersionID
		}
		if f.MatterID != nil {
			src.MatterID = *f.MatterID
		}
		return src, nil
	}
}

func courtRead(fsvc *files.Service) func(context.Context, domain.Principal, courtcal.Proposal) (string, error) {
	return func(ctx context.Context, p domain.Principal, row courtcal.Proposal) (string, error) {
		if !row.RenditionID.IsZero() {
			dl, err := fsvc.OpenRendition(ctx, p, row.FileID, row.RenditionID, true)
			if err != nil {
				return "", err
			}
			defer dl.Close()
			b, err := io.ReadAll(io.LimitReader(dl.Body, 2<<20))
			return string(b), err
		}
		if row.VersionID.IsZero() {
			return row.Excerpt, nil
		}
		dl, err := fsvc.OpenVersion(ctx, p, row.FileID, row.VersionID, true)
		if err != nil {
			return "", err
		}
		defer dl.Close()
		b, err := io.ReadAll(io.LimitReader(dl.Body, 2<<20))
		return string(b), err
	}
}
