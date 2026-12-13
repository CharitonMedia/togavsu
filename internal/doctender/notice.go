package doctender

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// The daily needs-attention notice: one email at
// doctender.daily_notice_time, firm time, listing every file with an open Doc Tender
// item on an open matter, every day until it clears. Nothing goes out on a day when
// nothing needs attention. A failed send is tried again every hour that day. Each
// file still raises its in-app notification when its item opens (openException).
//
// State lives in doc_tender_mail:
//   - notice: the last run that finished (mail sent, or nothing to send); sent_on is
//     its firm day. The home page warns admins when this is older than
//     doctender.daily_notice_overdue (26 hours).
//   - notice_try: the last attempt, so a failure waits doctender.daily_notice_retry
//     (1 hour) before the next.
//   - notice_mail: the last email that went out.

// attentionLine is one file on the notice.
type attentionLine struct {
	matter string // matter number, "" when the file has no matter
	file   string
	what   []string
	since  time.Time
	// hidden is why the file may only be named by kind (a walled matter, an
	// attorney-only file); "" when it may be described.
	hidden string
}

// needsAttention lists the files with an open item on matters that are not closed,
// in matter number then file name order. Mail goes to lists that can't be checked per
// reader, so a file on a walled matter or an attorney-only file carries no matter,
// name or detail (restrictedItem).
func (s *Service) needsAttention(ctx context.Context, forAdmins bool) ([]attentionLine, error) {
	open, err := s.exceptionsWhere(ctx, `status = 'open' ORDER BY opened_at, id`)
	if err != nil {
		return nil, err
	}
	byFile := map[domain.ID]*attentionLine{}
	var order []domain.ID
	for _, e := range open {
		line, seen := byFile[e.FileID]
		if !seen {
			f, err := s.d.Files.Get(ctx, s.d.System, e.FileID)
			if err != nil {
				// A file that can't be read (trashed, purged) is not listed: nobody can
				// act on it from the notice.
				byFile[e.FileID] = nil
				continue
			}
			line = &attentionLine{file: f.Name, since: e.openedAt, hidden: s.restrictedItem(ctx, e, forAdmins)}
			if f.MatterID != nil {
				m, err := s.d.Matters.Matter(ctx, *f.MatterID)
				if err != nil {
					return nil, err
				}
				if m.Status == "closed" {
					byFile[e.FileID] = nil
					continue
				}
				line.matter = m.Number
			}
			byFile[e.FileID] = line
			order = append(order, e.FileID)
		}
		if line == nil {
			continue
		}
		if h := s.restrictedItem(ctx, e, forAdmins); h != "" {
			line.hidden = h
		}
		what := e.Label()
		if what == "" {
			what = strings.ReplaceAll(e.Kind, "_", " ")
		}
		if e.Detail != "" && !e.Injection() {
			what += " (" + e.Detail + ")"
		}
		line.what = append(line.what, what)
		if e.openedAt.Before(line.since) {
			line.since = e.openedAt
		}
	}
	out := make([]attentionLine, zero, len(order))
	for _, id := range order {
		out = append(out, *byFile[id])
	}
	sort.SliceStable(out, func(a, b int) bool {
		if out[a].matter != out[b].matter {
			return out[a].matter < out[b].matter
		}
		return out[a].file < out[b].file
	})
	return out, nil
}

// DailyNotice is the notice's subject and body for the files that need attention now,
// with times in zone (firm time), as any recipient may read it. It is empty when
// nothing needs attention.
func (s *Service) DailyNotice(ctx context.Context, zone string) (subject, body string, err error) {
	return s.dailyNoticeFor(ctx, zone, false)
}

// DailyNoticeAdmins is the copy of DailyNotice that goes to the admins: an admin is
// never walled out, so a file on a walled matter is described in full.
func (s *Service) DailyNoticeAdmins(ctx context.Context, zone string) (subject, body string, err error) {
	return s.dailyNoticeFor(ctx, zone, true)
}

func (s *Service) dailyNoticeFor(ctx context.Context, zone string, forAdmins bool) (subject, body string, err error) {
	lines, err := s.needsAttention(ctx, forAdmins)
	if err != nil || len(lines) == zero {
		return "", "", err
	}
	noun := "files need"
	if len(lines) == one {
		noun = "file needs"
	}
	subject = fmt.Sprintf("Doc Tender: %d %s attention", len(lines), noun)
	var b strings.Builder
	fmt.Fprintf(&b, "Doc Tender could not finish %d %s on open matters. Each file stays listed, viewable and downloadable. Open the file in Togavsu to see what failed and run it again.\n\n", len(lines), map[bool]string{true: "file", false: "files"}[len(lines) == one])
	for _, l := range lines {
		since := l.since
		if t, err := domain.InZone(since, zone); err == nil {
			since = t
		}
		when := since.Format("2006-01-02 15:04")
		if l.hidden != "" {
			fmt.Fprintf(&b, "- %s\n    %s\n    since %s\n", l.hidden, strings.Join(kindsOnly(l.what), "; "), when)
			continue
		}
		matter := l.matter
		if matter == "" {
			matter = "No matter"
		}
		fmt.Fprintf(&b, "- Matter %s: %s\n    %s\n    since %s\n", matter, l.file, strings.Join(l.what, "; "), when)
	}
	return subject, b.String(), nil
}

// kindsOnly drops each item's detail, for a file that may only be named by kind.
func kindsOnly(what []string) []string {
	out := make([]string, zero, len(what))
	for _, w := range what {
		if i := strings.Index(w, " ("); i >= zero {
			w = w[:i]
		}
		out = append(out, w)
	}
	return out
}

// dailyNotice sends the day's notice once doctender.daily_notice_time has passed, firm
// time. A day's notice that went out (or found nothing to send) is not sent again; a
// failed one is tried again an hour after the last try.
func (s *Service) dailyNotice(ctx context.Context) error {
	zone, _ := s.setting(ctx, "firm.time_zone")
	now := s.now()
	local, err := domain.InZone(now, zone)
	if err != nil {
		local = now
	}
	today := local.Format(time.DateOnly)
	at, err := s.setting(ctx, "doctender.daily_notice_time")
	if err != nil {
		return err
	}
	if local.Format("15:04") < at {
		return nil
	}
	if done, err := s.ranOn(ctx, "notice", today); err != nil || done {
		return err
	}
	tried, triedOn, err := s.mailMark(ctx, "notice_try")
	if err != nil {
		return err
	}
	retry, err := s.duration(ctx, "doctender.daily_notice_retry")
	if err != nil {
		return err
	}
	if triedOn == today && now.Sub(tried) < retry {
		return nil
	}
	subject, body, err := s.DailyNotice(ctx, zone)
	if err != nil {
		return err
	}
	_, adminBody, err := s.DailyNoticeAdmins(ctx, zone)
	if err != nil {
		return err
	}
	if subject == "" {
		return s.markRan(ctx, "notice", today)
	}
	if s.d.Mail == nil {
		// No mailer: nothing can go out, so the run is not recorded and the home page
		// warns the admins once the notice is overdue.
		return nil
	}
	if err := s.markRan(ctx, "notice_try", today); err != nil {
		return err
	}
	if err := s.mailReviewers(ctx, subject, adminBody, body); err != nil {
		return fmt.Errorf("doctender: daily notice: %w", err)
	}
	if err := s.markRan(ctx, "notice_mail", today); err != nil {
		return err
	}
	return s.markRan(ctx, "notice", today)
}

// mailMark reads one doc_tender_mail row: when and on which firm day. A missing row is
// the zero time and "".
func (s *Service) mailMark(ctx context.Context, kind string) (time.Time, string, error) {
	var at int64
	var on string
	err := s.row(ctx, `SELECT sent_at, sent_on FROM doc_tender_mail WHERE kind = ?`, kind).Scan(&at, &on)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, "", nil
	}
	if err != nil {
		return time.Time{}, "", err
	}
	return fromUS(at), on, nil
}

// NoticeAlert is the home page banner for an admin: set when the daily notice has not
// gone out (or found nothing to send) for longer than doctender.daily_notice_overdue
// (26 hours) while Doc Tender is on. Before
// the first notice, the clock starts at Doc Tender's first job. Anyone else gets "".
func (s *Service) NoticeAlert(ctx context.Context, p domain.Principal) (string, error) {
	if !p.HasRole(domain.RoleAdmin) {
		return "", nil
	}
	on, err := s.boolSetting(ctx, "doctender.enabled")
	if err != nil || !on {
		return "", err
	}
	last, _, err := s.mailMark(ctx, "notice")
	if err != nil {
		return "", err
	}
	if last.IsZero() {
		var first sql.NullInt64
		if err := s.row(ctx, `SELECT MIN(created_at) FROM doc_tender_jobs`).Scan(&first); err != nil {
			return "", err
		}
		if !first.Valid {
			return "", nil
		}
		last = fromUS(first.Int64)
	}
	overdue, err := s.duration(ctx, "doctender.daily_notice_overdue")
	if err != nil {
		return "", err
	}
	if s.now().Sub(last) <= overdue {
		return "", nil
	}
	return fmt.Sprintf("The daily Doc Tender notice has not gone out in over %s. Check the outgoing mail settings.", plainHours(overdue)), nil
}

// plainHours writes a whole number of hours as "26 hours", anything else as Go prints it.
func plainHours(d time.Duration) string {
	if d%hourUnit == zeroDuration {
		h := int(d / hourUnit)
		if h == one {
			return "1 hour"
		}
		return fmt.Sprintf("%d hours", h)
	}
	return d.String()
}
