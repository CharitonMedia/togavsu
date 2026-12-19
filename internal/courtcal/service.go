package courtcal

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Model extracts extra dates after the deterministic pass. A nil model skips that
// pass. Dates the source does not contain are dropped, and the model cannot write
// the calendar.
type Model interface {
	Extract(ctx context.Context, text string) ([]Candidate, error)
}

// Calendar is the existing calendar service. Accepted proposals are written through it
// as the approving person.
type Calendar interface {
	CreateEvent(ctx context.Context, p domain.Principal, in calendar.EventInput) (calendar.Event, error)
	UpdateEvent(ctx context.Context, p domain.Principal, id domain.ID, patch calendar.EventPatch) (calendar.Event, error)
	DeleteEvent(ctx context.Context, p domain.Principal, id domain.ID) error
	CreateDeadline(ctx context.Context, p domain.Principal, in calendar.DeadlineInput) (calendar.Deadline, error)
	ListEvents(ctx context.Context, p domain.Principal, f calendar.EventFilter) ([]calendar.Event, error)
	ListDeadlines(ctx context.Context, p domain.Principal, f calendar.DeadlineFilter) ([]calendar.Deadline, error)
	GetEvent(ctx context.Context, p domain.Principal, id domain.ID) (calendar.Event, error)
}

// Deps wires the service. Store and Now are required. The other funcs are filled by
// the core; tests set the ones they exercise.
type Deps struct {
	Store   Store
	Cal     Calendar
	Now     func() time.Time
	IDs     func() (domain.ID, error)
	Zone    func() *time.Location
	Model   Model
	Text    func(ctx context.Context, j Job) (string, error)
	CanRead func(ctx context.Context, p domain.Principal, file domain.ID) error
	Version func(ctx context.Context, file domain.ID) (domain.ID, error)
	// Placement is the file's current matter. Approval fails closed when it cannot be read.
	Placement func(ctx context.Context, file domain.ID) (domain.ID, error)
	// Matter returns the matter status and its responsible attorney. It is a system
	// lookup used while extracting, not the caller's wall check.
	Matter func(ctx context.Context, id domain.ID) (status string, responsible domain.ID, err error)
	// SeeMatter fails when the caller cannot read that matter. Nil skips the wall check.
	SeeMatter func(ctx context.Context, p domain.Principal, matter domain.ID) error
	// Restricted reports whether the file is attorney-only. Nil leaves the flag unset.
	Restricted func(ctx context.Context, file domain.ID) (bool, error)
	// Rules is the firm's configured deadline rules. Empty falls through to the store.
	Rules   func(ctx context.Context) ([]Rule, error)
	Readers func(ctx context.Context, matter domain.ID) ([]domain.Principal, error)
	Wants   func(ctx context.Context, user domain.ID, channel string) (bool, error)
	Notify  func(ctx context.Context, n Notice) error
	Mail    func(ctx context.Context, to, subject, body string) error
	Address func(ctx context.Context, user domain.ID) (string, error)
	System  domain.Principal
	Worker  string
	// Timing reads the worker lease, retry wait, and attempt limits from settings.
	Timing func(ctx context.Context) JobTiming
}

// Service proposes court dates and applies a person's decision.
type Service struct{ d Deps }

// New returns a service.
func New(d Deps) (*Service, error) {
	if d.Store == nil {
		return nil, errors.New("courtcal: store is required")
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.IDs == nil {
		d.IDs = domain.NewID
	}
	if d.Zone == nil {
		d.Zone = func() *time.Location { return time.UTC }
	}
	if d.Worker == "" {
		d.Worker = "courtcal"
	}
	return &Service{d: d}, nil
}

func (s *Service) now() time.Time { return s.d.Now().UTC() }

func (s *Service) id() (domain.ID, error) { return s.d.IDs() }

// Enqueue records a durable job for one committed version. A repeat of the same
// version does not add a second job.
func (s *Service) Enqueue(ctx context.Context, j Job) (bool, error) {
	if j.FileID.IsZero() || j.VersionID.IsZero() {
		return false, domain.Invalid("version_id", "a file version is required")
	}
	if j.ID.IsZero() {
		id, err := s.id()
		if err != nil {
			return false, err
		}
		j.ID = id
	}
	j.Status = jobQueued
	j.NextAt = s.now()
	return s.d.Store.Enqueue(ctx, j)
}

// Ingest proposes dates from src. The same event on the same matter is one proposal.
// A later version of that event updates the reviewable source instead of leaving
// approval stuck on the old version.
func (s *Service) Ingest(ctx context.Context, src Source) ([]Proposal, error) {
	if err := s.prepareMatter(ctx, &src); err != nil {
		return s.hold(ctx, src, ResExtract, "the matter could not be read")
	}
	src.Text = stripDocTenderHeader(src.Text)
	if strings.TrimSpace(src.Text) == "" {
		if !src.ExpectCourt {
			return nil, nil
		}
		return s.hold(ctx, src, ResMissing, "The document's text was not available.")
	}
	if src.RefYear == 0 {
		src.RefYear = s.now().Year()
	}
	found := Extract(src.Text, src.RefYear)
	courtish := src.ExpectCourt || LooksLikeNotice(src.Text)
	// A hearing the grammar already found does not hide a later date the grammar missed.
	if s.d.Model != nil && courtish && src.MatterStatus != "closed" && src.MatterStatus != "unknown" {
		extra, err := s.d.Model.Extract(ctx, src.Text)
		if err != nil {
			if _, herr := s.hold(ctx, src, ResExtract, "date extraction did not finish"); herr != nil {
				return nil, herr
			}
		} else {
			found = MergeVerified(src.Text, found, extra, src.RefYear)
		}
	}
	rules, err := s.rules(ctx)
	if err != nil {
		return nil, err
	}
	found = applyRules(src.Text, found, rules)
	if len(found) == 0 {
		if !courtish {
			return nil, nil
		}
		return s.hold(ctx, src, ResMissing, "No explicit date was found in this document.")
	}
	var made []Proposal
	for _, c := range found {
		p, err := s.build(ctx, src, c)
		if err != nil {
			return nil, err
		}
		row, created, err := s.saveProposal(ctx, src, p)
		if err != nil {
			return nil, err
		}
		if created {
			made = append(made, row)
		}
	}
	s.clearMissing(ctx, src)
	if len(made) > 0 {
		s.announce(ctx, src)
	}
	return made, nil
}

// LooksLikeNotice reports whether text is a scheduling order or a court notice.
// An ordinary letter or invoice is not.
// ShouldQueuePublication reports whether a Doc Tender publication should be read
// for court dates. A court_notice or court_filing classification is enough. A
// rendition that cannot be read is queued rather than dropped. Otherwise the
// sample text has to read as a notice.
func ShouldQueuePublication(category, sample string, renditionUnreadable bool) bool {
	switch category {
	case "court_notice", "court_filing":
		return true
	}
	if renditionUnreadable {
		return true
	}
	return LooksLikeNotice(sample)
}

// AttachPublication reports whether a Doc Tender result should update the court queue.
// A job already waiting for that version is updated even when the result would not
// have been queued on its own. Otherwise the sample has to read as a notice.
func AttachPublication(waiting bool, category, sample string, renditionUnreadable bool) bool {
	if waiting {
		return true
	}
	return ShouldQueuePublication(category, sample, renditionUnreadable)
}

// HasJob reports whether a court job already exists for this file version.
func (s *Service) HasJob(ctx context.Context, file, version domain.ID) (bool, error) {
	_, found, err := s.d.Store.JobByVersion(ctx, file, version)
	return found, err
}

func LooksLikeNotice(text string) bool {
	low := strings.ToLower(text)
	for _, phrase := range []string{
		"hearing", "trial", "courtroom", "scheduling order", "scheduled for",
		"set for", "notice of hearing", "notice of trial", "appearance", "docket",
	} {
		if strings.Contains(low, phrase) {
			return true
		}
	}
	return false
}

func (s *Service) prepareMatter(ctx context.Context, src *Source) error {
	if s.d.Matter == nil || src.MatterID.IsZero() {
		return nil
	}
	status, _, err := s.d.Matter(ctx, src.MatterID)
	if err != nil {
		src.MatterStatus = "unknown"
		return nil
	}
	if src.MatterStatus == "" {
		src.MatterStatus = status
	}
	return nil
}

func (s *Service) rules(ctx context.Context) ([]Rule, error) {
	if s.d.Rules != nil {
		rows, err := s.d.Rules(ctx)
		if err != nil || len(rows) > 0 {
			return rows, err
		}
	}
	return s.d.Store.Rules(ctx)
}

func (s *Service) clearMissing(ctx context.Context, src Source) {
	rows, err := s.d.Store.ByFile(ctx, src.FileID)
	if err != nil {
		return
	}
	want := ResMissing + "|" + string(src.FileID) + "|" + string(src.VersionID)
	for _, row := range rows {
		if row.Fingerprint != want || row.Status == StatusMerged {
			continue
		}
		_, _ = s.d.Store.Update(ctx, row.ID, func(_ context.Context, p Proposal) (Proposal, []Decision, error) {
			p.Status = StatusMerged
			return p, nil, nil
		})
	}
}

func (s *Service) hold(ctx context.Context, src Source, resolution, excerpt string) ([]Proposal, error) {
	id, err := s.id()
	if err != nil {
		return nil, err
	}
	fp := resolution + "|" + string(src.FileID) + "|" + string(src.VersionID)
	if resolution == ResExtract {
		fp = fp + "|" + string(id)
	}
	p := Proposal{
		ID: id, FileID: src.FileID, VersionID: src.VersionID, RenditionID: src.RenditionID, MatterID: src.MatterID,
		Fingerprint: fp, Kind: KindMention, Title: "Court document needs review", Status: StatusNeeds, Resolution: resolution,
		AttorneyOnly: src.AttorneyOnly, Excerpt: excerpt, CreatedAt: s.now(),
		Sources: []SourceRef{{FileID: src.FileID, VersionID: src.VersionID}},
	}
	if src.MatterID.IsZero() && resolution == ResMissing {
		p.Resolution = ResUnmatched
	}
	row, created, err := s.d.Store.Insert(ctx, p)
	if err != nil || !created {
		return nil, err
	}
	s.announce(ctx, src)
	return []Proposal{row}, nil
}

func (s *Service) build(ctx context.Context, src Source, c Candidate) (Proposal, error) {
	id, err := s.id()
	if err != nil {
		return Proposal{}, err
	}
	title := c.Title
	if title == "" {
		title = "Court date"
	}
	p := Proposal{
		ID: id, CreatedAt: s.now(), FileID: src.FileID, VersionID: src.VersionID, RenditionID: src.RenditionID,
		MatterID: src.MatterID, Kind: c.Kind, Title: title, Date: c.Date, Time: c.Time, EndTime: c.EndTime,
		Location: c.Location, Page: c.Page, Excerpt: c.Excerpt, Anchor: c.Anchor, Resolution: c.Resolution,
		AttorneyOnly: src.AttorneyOnly, Status: StatusPending, Calculated: c.Calculated,
		Sources: []SourceRef{{FileID: src.FileID, VersionID: src.VersionID}},
	}
	if c.Kind == KindDeadline || c.Kind == KindRelative {
		p.DueOn = c.Date
	}
	p.Fingerprint = fingerprint(p)
	if p.Resolution != "" {
		p.Status = StatusNeeds
	}
	if p.Resolution != ResInvalid {
		if src.MatterID.IsZero() {
			p.Status, p.Resolution = StatusNeeds, ResUnmatched
		} else if src.MatterStatus == "closed" {
			p.Status, p.Resolution = StatusNeeds, ResClosed
		}
	}
	return s.relate(ctx, src, p), nil
}

func fingerprint(p Proposal) string {
	group := p.Kind
	switch p.Kind {
	case KindHearing, KindAppearance, KindTrial:
		group = "setting"
	}
	who := string(p.MatterID)
	if p.MatterID.IsZero() {
		who = "file:" + string(p.FileID)
	}
	if p.Kind == KindRelative {
		return "relative|" + strings.ToLower(p.Anchor) + "|" + who
	}
	extra := "|" + slug(p.Title)
	if !p.Supersedes.IsZero() {
		// A replacement for an accepted date can share its day, clock and title, so
		// it keeps a print of its own while both rows are open.
		extra += "|after:" + string(p.Supersedes)
	}
	return group + "|" + p.Date + "|" + p.Time + extra + "|" + who
}

func slug(s string) string {
	s = strings.ToLower(strings.Join(strings.Fields(s), " "))
	if len(s) > 40 {
		s = s[:40]
	}
	return s
}

func (s *Service) relate(ctx context.Context, src Source, p Proposal) Proposal {
	if s.d.Cal == nil || src.MatterID.IsZero() || p.Date == "" {
		return p
	}
	who := s.d.System
	if who.UserID.IsZero() {
		return p
	}
	start, ok := atClock(p.Date, p.Time, s.d.Zone())
	if !ok {
		return p
	}
	from, to := s.eventWindow(src.Text, start)
	evs, err := s.d.Cal.ListEvents(ctx, who, calendar.EventFilter{
		From: from, To: to, MatterID: src.MatterID,
	})
	if err != nil {
		return p
	}
	if p.Kind == KindCancel || p.Kind == KindReschedule {
		hits := matchEvents(p, evs, src.Text, s.d.Zone())
		switch len(hits) {
		case 1:
			p.TargetEventID = hits[0].ID
			p.Anchor = "event " + string(hits[0].ID)
		default:
			p.TargetEventID = ""
			if p.Resolution == "" || p.Resolution == ResUnclassified {
				p.Status, p.Resolution = StatusNeeds, ResAmbiguous
			}
		}
	}
	for _, e := range evs {
		if e.ID == p.TargetEventID {
			continue
		}
		if overlaps(start, p, e) && e.MatterID == p.MatterID {
			p.Conflict = "another event on this matter"
			break
		}
	}
	return p
}

// eventWindow covers every date written in the notice, so a March setting that
// moves to April is still in the list. A window around only the new date is not.
func (s *Service) eventWindow(text string, start time.Time) (time.Time, time.Time) {
	from, to := start.AddDate(0, 0, -1), start.AddDate(0, 0, 2)
	for _, c := range Extract(text, 0) {
		if c.Date == "" {
			continue
		}
		day, ok := atClock(c.Date, "", s.d.Zone())
		if !ok {
			continue
		}
		if day.AddDate(0, 0, -1).Before(from) {
			from = day.AddDate(0, 0, -1)
		}
		if day.AddDate(0, 0, 2).After(to) {
			to = day.AddDate(0, 0, 2)
		}
	}
	return from, to
}

func isSetting(kind string) bool {
	return kind == KindHearing || kind == KindAppearance || kind == KindTrial
}

func matchEvents(p Proposal, evs []calendar.Event, source string, loc *time.Location) []calendar.Event {
	var hits []calendar.Event
	for _, e := range evs {
		if matchCalendarEvent(p, e, source, loc) {
			hits = append(hits, e)
		}
	}
	return hits
}

func eventClock(t time.Time) string {
	h := t.Hour()
	ampm := "AM"
	if h >= 12 {
		ampm = "PM"
	}
	if h == 0 {
		h = 12
	} else if h > 12 {
		h -= 12
	}
	return strconv.Itoa(h) + ":" + pad2(t.Minute()) + " " + ampm
}

func pad2(n int) string {
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}

func titleAgrees(proposal, event string) bool {
	a, b := significant(proposal), significant(event)
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	for word := range a {
		if b[word] {
			return true
		}
	}
	return false
}

func significant(s string) map[string]bool {
	stop := map[string]bool{"the": true, "a": true, "an": true, "on": true, "at": true, "for": true, "set": true, "hearing": true, "is": true, "to": true}
	out := map[string]bool{}
	for _, w := range strings.Fields(strings.ToLower(s)) {
		w = strings.Trim(w, ".,;:")
		if len(w) < 4 || stop[w] {
			continue
		}
		out[w] = true
	}
	return out
}

func overlaps(start time.Time, p Proposal, e calendar.Event) bool {
	if p.Time == "" {
		return e.Start().Format("2006-01-02") == p.Date && !e.AllDay
	}
	end := start.Add(time.Hour)
	return start.Before(e.End()) && end.After(e.Start())
}

func applyRules(text string, cands []Candidate, rules []Rule) []Candidate {
	low, back := foldIndex(text)
	drop := map[string]int{}
	for _, rule := range rules {
		phrase := strings.ToLower(strings.TrimSpace(rule.Phrase))
		if !rule.Active || phrase == "" || rule.OffsetDays == 0 || !strings.Contains(low, phrase) {
			continue
		}
		from := 0
		for {
			at := strings.Index(low[from:], phrase)
			if at < 0 {
				break
			}
			abs := from + at
			from = abs + len(phrase)
			if abs >= len(back) {
				break
			}
			endAt := abs + len(phrase) - 1
			if endAt >= len(back) {
				endAt = len(back) - 1
			}
			clause := clauseAt(text, back[abs], back[endAt]+1)
			anchors := uniqueNamed(clause, cands, rule.Anchor)
			if len(anchors) != 1 {
				continue
			}
			due, err := addDays(anchors[0], rule.OffsetDays)
			if err != nil {
				continue
			}
			title := rule.Title
			if title == "" {
				title = "Deadline"
			}
			cands = append(cands, Candidate{
				Kind: KindDeadline, Title: title, Date: due, Excerpt: clause,
				Anchor: strconv.Itoa(rule.OffsetDays) + " days after " + anchors[0], Calculated: true,
			})
			drop[phrase]++
		}
	}
	if len(drop) == 0 {
		return cands
	}
	var out []Candidate
	for _, c := range cands {
		if c.Kind == KindRelative {
			a := strings.ToLower(c.Anchor)
			for phrase, n := range drop {
				if n > 0 && (strings.Contains(a, phrase) || strings.Contains(phrase, a)) {
					drop[phrase] = n - 1
					c.Kind = ""
					break
				}
			}
			if c.Kind == "" {
				continue
			}
		}
		out = append(out, c)
	}
	return out
}

func uniqueNamed(clause string, cands []Candidate, anchor string) []string {
	var named []string
	seen := map[string]bool{}
	for _, c := range cands {
		if c.Date == "" || c.Resolution != "" || !anchorMatches(anchor, c.Kind) || seen[c.Date] {
			continue
		}
		if clause == "" || !dateAppearsIn(c.Date, clause, 0) {
			continue
		}
		seen[c.Date] = true
		named = append(named, c.Date)
	}
	if len(named) == 1 {
		return named
	}
	return nil
}

func anchorMatches(anchor, kind string) bool {
	switch anchor {
	case "trial":
		return kind == KindTrial
	case "filing":
		return kind == KindFiling
	case "date":
		return kind != KindRelative
	default:
		return isSetting(kind)
	}
}

func addDays(iso string, n int) (string, error) {
	t, err := time.Parse("2006-01-02", iso)
	if err != nil {
		return "", err
	}
	return t.AddDate(0, 0, n).Format("2006-01-02"), nil
}

// Queue lists unresolved proposals the caller may read.
func (s *Service) Queue(ctx context.Context, p domain.Principal, f ListFilter) ([]Proposal, error) {
	f.Unresolved = true
	rows, err := s.d.Store.List(ctx, f)
	if err != nil {
		return nil, err
	}
	var out []Proposal
	for _, row := range rows {
		shown, err := s.redact(ctx, p, row)
		if err != nil {
			continue
		}
		out = append(out, shown)
	}
	return out, nil
}

// Get returns one proposal the caller may read. Sources the caller cannot open are omitted.
func (s *Service) Get(ctx context.Context, p domain.Principal, id domain.ID) (Proposal, error) {
	row, err := s.d.Store.Get(ctx, id)
	if err != nil {
		return Proposal{}, err
	}
	return s.redact(ctx, p, row)
}

// redact returns the proposal a caller may see. It does not change the stored row.
// A file that has moved drops the old matter and any target on that matter. A source
// the caller cannot open is omitted. The check uses the caller's matter access.
func canReviewCourt(p domain.Principal) bool {
	return p.HasRole(domain.RoleAdmin) || p.HasRole(domain.RoleAttorney) || p.HasRole(domain.RoleStaff)
}

func (s *Service) redact(ctx context.Context, p domain.Principal, row Proposal) (Proposal, error) {
	if !canReviewCourt(p) {
		return Proposal{}, domain.NotFound("court calendar proposal")
	}
	out := row
	out.Sources = append([]SourceRef(nil), row.Sources...)
	if s.d.CanRead != nil {
		if err := s.d.CanRead(ctx, p, out.FileID); err != nil {
			return Proposal{}, domain.NotFound("court calendar proposal")
		}
		var keep []SourceRef
		for _, src := range out.Sources {
			if src.FileID == out.FileID {
				keep = append(keep, src)
				continue
			}
			if err := s.d.CanRead(ctx, p, src.FileID); err != nil {
				continue
			}
			keep = append(keep, src)
		}
		out.Sources = keep
	}
	moved := false
	if s.d.Placement != nil && !out.FileID.IsZero() {
		matter, err := s.d.Placement(ctx, out.FileID)
		if err != nil || matter.IsZero() || (!out.MatterID.IsZero() && matter != out.MatterID) {
			moved = true
		}
	}
	if moved {
		out.MatterID = ""
		out.TargetEventID = ""
		out.Conflict = ""
		out.ResultEventID = ""
		out.ResultDeadlineID = ""
	} else if s.d.SeeMatter != nil && !out.MatterID.IsZero() {
		if err := s.d.SeeMatter(ctx, p, out.MatterID); err != nil {
			return Proposal{}, domain.NotFound("court calendar proposal")
		}
	}
	out = releaseText(out, s.rowRestricted(ctx, out), s.hideBorrowedTime(ctx, p, out), audAPI)
	return out, nil
}

// Preview is the source text when the caller may read the file.
func (s *Service) Preview(ctx context.Context, p domain.Principal, id domain.ID, read func(context.Context, Proposal) (string, error)) (string, error) {
	row, err := s.Get(ctx, p, id)
	if err != nil {
		return "", err
	}
	if read == nil {
		return row.Excerpt, nil
	}
	return read(ctx, row)
}

// Accept writes the calendar row as p and records the decision. A second accept
// returns the same calendar row and does not create another.
func (s *Service) Accept(ctx context.Context, p domain.Principal, id domain.ID, ed Edits) (Proposal, error) {
	return s.withUndo(ctx, func(ctx context.Context) (Proposal, error) {
		return s.decide(ctx, p, id, "accept", ed)
	})
}

// Decline keeps the proposal and writes nothing to the calendar.
func (s *Service) Decline(ctx context.Context, p domain.Principal, id domain.ID, ed Edits) (Proposal, error) {
	return s.withUndo(ctx, func(ctx context.Context) (Proposal, error) {
		return s.decide(ctx, p, id, "decline", ed)
	})
}

// Defer leaves the proposal in the queue.
func (s *Service) Defer(ctx context.Context, p domain.Principal, id domain.ID, ed Edits) (Proposal, error) {
	return s.withUndo(ctx, func(ctx context.Context) (Proposal, error) {
		return s.decide(ctx, p, id, "defer", ed)
	})
}

func (s *Service) withUndo(ctx context.Context, fn func(context.Context) (Proposal, error)) (Proposal, error) {
	ctx, finish := calendar.CollectUndo(ctx)
	row, err := fn(ctx)
	if ferr := finish(err); ferr != nil {
		err = ferr
	}
	return row, err
}

// Bulk accepts or declines every id, or writes nothing. One failure rolls the
// batch back, including calendar rows the earlier items created.
func (s *Service) Bulk(ctx context.Context, p domain.Principal, ids []domain.ID, action string, seen map[domain.ID]string) ([]Proposal, []domain.ID, error) {
	if action != "accept" && action != "decline" {
		return nil, nil, domain.Invalid("action", "action must be accept or decline")
	}
	ctx, finish := calendar.CollectUndo(ctx)
	var done []Proposal
	err := s.d.Store.Lock(ctx, ids, func(ctx context.Context) error {
		for _, id := range ids {
			ed := Edits{}
			if raw, ok := seen[id]; ok {
				stamp := raw
				ed.SeenUpdatedAt = &stamp
			}
			row, e := s.decide(ctx, p, id, action, ed)
			if e != nil {
				return domain.BatchRejected(e)
			}
			done = append(done, row)
		}
		return nil
	})
	if ferr := finish(err); ferr != nil {
		err = ferr
	}
	if err != nil {
		return nil, nil, err
	}
	return done, nil, nil
}

func (s *Service) decide(ctx context.Context, p domain.Principal, id domain.ID, action string, ed Edits) (Proposal, error) {
	preview, err := s.d.Store.Get(ctx, id)
	if err != nil {
		return Proposal{}, err
	}
	var stale bool
	var row Proposal
	err = s.d.Store.Lock(ctx, s.cohort(ctx, preview), func(ctx context.Context) error {
		needles := s.markerNeedles(ctx, preview)
		var uerr error
		row, uerr = s.d.Store.Update(ctx, id, func(ctx context.Context, cur Proposal) (Proposal, []Decision, error) {
			if _, err := s.redact(ctx, p, cur); err != nil {
				return Proposal{}, nil, err
			}
			if cur.Status == StatusAccepted && action == "accept" {
				return cur, nil, nil
			}
			if cur.Status == StatusAccepted && (action == "decline" || action == "defer") {
				return Proposal{}, nil, domain.Conflict("this proposal was already accepted")
			}
			if cur.Status == StatusDeclined && action != "accept" {
				return cur, nil, nil
			}
			if cur.Status == StatusMerged {
				return Proposal{}, nil, domain.NotFound("court calendar proposal")
			}
			if err := s.current(ctx, cur); err != nil {
				if errors.Is(err, errStale) {
					stale = true
					cur.Status, cur.Resolution = StatusNeeds, ResSource
					return cur, []Decision{{At: s.now(), ProposalID: cur.ID, Actor: p.UserID, Action: action, Detail: ResSource}}, nil
				}
				return Proposal{}, nil, err
			}
			if err := seenRevision(cur, ed); err != nil {
				return Proposal{}, nil, err
			}
			cur = releaseText(cur, false, s.hideBorrowedTime(ctx, p, cur), audAPI)
			ed.extractedTitle = cur.Title
			applyEdits(&cur, ed)
			if sib, ok := s.acceptedSibling(ctx, cur); ok && action == "accept" && isSetting(cur.Kind) {
				cur.ResultEventID = sib
				cur.Status = StatusAccepted
				cur.DecidedBy, cur.DecidedAt = p.UserID, s.now()
				return cur, []Decision{{At: s.now(), ProposalID: cur.ID, Actor: p.UserID, Action: action, Detail: cur.Status}}, nil
			}
			var next Proposal
			switch action {
			case "decline":
				cur.Status = StatusDeclined
				cur.DecidedBy, cur.DecidedAt = p.UserID, s.now()
				next = cur
			case "defer":
				cur.Status = StatusDeferred
				cur.DecidedBy, cur.DecidedAt = p.UserID, s.now()
				next = cur
			case "accept":
				var err error
				next, err = s.writeCalendar(ctx, p, cur, ed, needles)
				if err != nil {
					return Proposal{}, nil, err
				}
			default:
				return Proposal{}, nil, domain.Invalid("action", "action must be accept, decline, or defer")
			}
			return next, []Decision{{At: s.now(), ProposalID: next.ID, Actor: p.UserID, Action: action, Detail: next.Status}}, nil
		})
		return uerr
	})
	if err != nil {
		return Proposal{}, err
	}
	shown, rerr := s.redact(ctx, p, row)
	if rerr != nil {
		return Proposal{}, rerr
	}
	if stale {
		return shown, domain.Conflict("this document has a newer version; review that one before accepting")
	}
	return shown, nil
}

var errStale = errors.New("courtcal: source version changed")

// current fails closed unless the stored version is still the file's current version.
func (s *Service) current(ctx context.Context, p Proposal) error {
	if s.d.Version == nil || p.VersionID.IsZero() {
		return domain.Conflict("the document version could not be verified")
	}
	cur, err := s.d.Version(ctx, p.FileID)
	if err != nil || cur.IsZero() {
		return domain.Conflict("the document version could not be verified")
	}
	if cur != p.VersionID {
		return errStale
	}
	latest := map[domain.ID][]domain.ID{}
	for _, src := range p.Sources {
		if src.FileID.IsZero() || src.FileID == p.FileID || src.VersionID.IsZero() {
			continue
		}
		latest[src.FileID] = append(latest[src.FileID], src.VersionID)
	}
	for file, versions := range latest {
		got, err := s.d.Version(ctx, file)
		if err != nil || got.IsZero() || !versionListed(versions, got) {
			return domain.Conflict("an attachment that supplied this proposal could not be verified")
		}
	}
	if !p.TimeFrom.IsZero() && p.TimeFrom != p.FileID {
		got, err := s.d.Version(ctx, p.TimeFrom)
		if err != nil || got.IsZero() {
			return domain.Conflict("the attachment that stated the time could not be verified")
		}
		if versions := latest[p.TimeFrom]; len(versions) > 0 && !versionListed(versions, got) {
			return domain.Conflict("the attachment that stated the time has a newer version")
		}
	}
	if !p.LocationFrom.IsZero() && p.LocationFrom != p.FileID {
		got, err := s.d.Version(ctx, p.LocationFrom)
		if err != nil || got.IsZero() {
			return domain.Conflict("the attachment that stated the courtroom could not be verified")
		}
		if versions := latest[p.LocationFrom]; len(versions) > 0 && !versionListed(versions, got) {
			return domain.Conflict("the attachment that stated the courtroom has a newer version")
		}
	}
	if s.d.Placement != nil && !p.MatterID.IsZero() {
		matter, err := s.d.Placement(ctx, p.FileID)
		if err != nil || matter.IsZero() || matter != p.MatterID {
			return domain.Conflict("the document is no longer on this matter")
		}
	}
	return nil
}

func versionListed(versions []domain.ID, got domain.ID) bool {
	for _, v := range versions {
		if v == got {
			return true
		}
	}
	return false
}

func applyEdits(p *Proposal, ed Edits) {
	if ed.Title != nil && strings.TrimSpace(*ed.Title) != "" {
		p.Title = strings.TrimSpace(*ed.Title)
	}
	if ed.Kind != nil && *ed.Kind != "" && *ed.Kind != p.Kind {
		p.Kind = *ed.Kind
		if actionable(p.Kind) && (p.Resolution == ResUnclassified || p.Resolution == ResHistorical || p.Resolution == ResFiling || p.Resolution == ResSuperseded) {
			p.Resolution = ""
		}
	}
	if ed.Date != nil && validISO(*ed.Date) {
		p.Date = *ed.Date
		if p.Kind == KindDeadline {
			p.DueOn = *ed.Date
		}
	}
	if ed.Time != nil {
		p.Time = normTime(*ed.Time)
	}
	if ed.EndTime != nil {
		p.EndTime = normTime(*ed.EndTime)
	}
	if ed.Location != nil {
		p.Location = strings.TrimSpace(*ed.Location)
	}
	if ed.MatterID != nil && !ed.MatterID.IsZero() {
		p.MatterID = *ed.MatterID
		if p.Resolution == ResUnmatched || p.Resolution == ResClosed {
			p.Resolution = ""
		}
	}
	if ed.DueOn != nil && validISO(*ed.DueOn) {
		p.DueOn = *ed.DueOn
		if p.Resolution == ResRelative {
			p.Resolution = ""
			p.Kind = KindDeadline
		}
	}
	if ed.TargetEventID != nil && !ed.TargetEventID.IsZero() {
		p.TargetEventID = *ed.TargetEventID
		if p.Resolution == ResAmbiguous {
			p.Resolution = ""
		}
	}
	if ed.ConfirmSource && p.Resolution == ResInvalid {
		p.Resolution = ""
	}
	if p.Resolution == "" && p.Status == StatusNeeds {
		p.Status = StatusPending
	}
}

func actionable(kind string) bool {
	switch kind {
	case KindHearing, KindAppearance, KindTrial, KindDeadline, KindCancel, KindReschedule:
		return true
	}
	return false
}

func (s *Service) writeCalendar(ctx context.Context, p domain.Principal, row Proposal, ed Edits, needles []string) (Proposal, error) {
	if row.Status == StatusDeclined {
		return Proposal{}, domain.Conflict("this proposal was declined")
	}
	if !actionable(row.Kind) || row.Resolution != "" {
		return Proposal{}, domain.Invalid("status", "this proposal still needs a matter, a date, or a clearer reading before it can be accepted")
	}
	if row.MatterID.IsZero() {
		return Proposal{}, domain.Invalid("matter_id", "choose a matter")
	}
	if s.d.Matter != nil {
		status, _, err := s.d.Matter(ctx, row.MatterID)
		if err != nil {
			return Proposal{}, err
		}
		if status == "closed" {
			return Proposal{}, domain.Invalid("matter_id", "that matter is closed")
		}
	}
	if s.d.SeeMatter != nil {
		if err := s.d.SeeMatter(ctx, p, row.MatterID); err != nil {
			return Proposal{}, err
		}
	}
	withhold := false
	if s.d.Placement != nil {
		filed, err := s.d.Placement(ctx, row.FileID)
		if err != nil {
			return Proposal{}, domain.Conflict("the document's matter could not be verified")
		}
		if !filed.IsZero() && filed != row.MatterID {
			return Proposal{}, domain.Invalid("matter_id", "that file is not filed on this matter")
		}
		// An unfiled source can be assigned a matter, but its title and place stay
		// off that matter's calendar. The file's readers are not that matter's readers.
		if filed.IsZero() {
			withhold = true
		}
	}
	if s.d.Cal == nil {
		return Proposal{}, errors.New("courtcal: calendar is not configured")
	}
	row.AttorneyOnly = s.rowRestricted(ctx, row)
	safe := releaseText(row, row.AttorneyOnly || withhold, false, audCalendar)
	if row.AttorneyOnly || withhold {
		// A reviewer may type a different title or place. The flag that confirms
		// the extracted words does not copy them onto the calendar.
		if ed.Title != nil && !ed.ConfirmCalendarText {
			// The form sends the extracted title back unchanged; only a title the
			// reviewer typed replaces the generic one.
			if typed := strings.TrimSpace(*ed.Title); typed != "" && typed != safe.Title && typed != strings.TrimSpace(ed.extractedTitle) {
				safe.Title = typed
			}
		}
		if ed.Location != nil {
			if typed := strings.TrimSpace(*ed.Location); typed != "" && typed != row.Location {
				safe.Location = typed
			}
		}
	}
	if isSetting(row.Kind) {
		if id, ok := s.findMarked(ctx, p, row, needles); ok {
			row.ResultEventID = id
			row.Status = StatusAccepted
			row.DecidedBy, row.DecidedAt = p.UserID, s.now()
			return row, nil
		}
	}
	switch row.Kind {
	case KindDeadline:
		due := row.DueOn
		if due == "" {
			due = row.Date
		}
		if !validISO(due) {
			return Proposal{}, domain.Invalid("due_on", "a due date is required")
		}
		if err := requireDeadlineWrite(p); err != nil {
			return Proposal{}, err
		}
		who := s.attendee(ctx, p, row)
		title := safe.Title
		if title != "Deadline" {
			if existing, err := s.d.Cal.ListDeadlines(ctx, p, calendar.DeadlineFilter{MatterID: row.MatterID, From: due, To: due}); err == nil {
				for _, dl := range existing {
					if dl.Status == calendar.StatusOpen && dl.Title == title && dl.DueOn == due && dl.ResponsibleUserID == who {
						row.ResultDeadlineID = dl.ID
						row.Status = StatusAccepted
						row.DecidedBy, row.DecidedAt = p.UserID, s.now()
						return row, nil
					}
				}
			}
		}
		dl, err := s.d.Cal.CreateDeadline(ctx, p, calendar.DeadlineInput{
			MatterID: row.MatterID, Title: title, DueOn: due, ResponsibleUserID: who,
		})
		if err != nil {
			return Proposal{}, err
		}
		row.ResultDeadlineID = dl.ID
	case KindCancel:
		ev, err := s.boundEvent(ctx, p, row)
		if err != nil {
			return Proposal{}, err
		}
		if err := s.d.Cal.DeleteEvent(ctx, p, ev.ID); err != nil {
			return Proposal{}, err
		}
		row.ResultEventID = ev.ID
	case KindReschedule:
		ev, err := s.boundEvent(ctx, p, row)
		if err != nil {
			return Proposal{}, err
		}
		start, end, allDay, err := s.span(safe)
		if err != nil {
			return Proposal{}, err
		}
		title, loc := safe.Title, safe.Location
		patch := calendar.EventPatch{Title: &title, StartsAt: &start, EndsAt: &end, AllDay: &allDay, Location: &loc}
		updated, err := s.d.Cal.UpdateEvent(ctx, p, ev.ID, patch)
		if err != nil {
			return Proposal{}, err
		}
		row.ResultEventID = updated.ID
	default:
		start, end, allDay, err := s.span(safe)
		if err != nil {
			return Proposal{}, err
		}
		title, loc := safe.Title, safe.Location
		ev, err := s.d.Cal.CreateEvent(ctx, p, calendar.EventInput{
			Title: title, Kind: calendar.KindCourtDate, StartsAt: start, EndsAt: end, AllDay: allDay,
			MatterID: row.MatterID, Location: loc, Notes: s.notes(row), Attendees: []domain.ID{s.attendee(ctx, p, row)},
		})
		if err != nil {
			return Proposal{}, err
		}
		row.ResultEventID = ev.ID
	}
	row.Status = StatusAccepted
	row.Resolution = ""
	row.DecidedBy, row.DecidedAt = p.UserID, s.now()
	return row, nil
}

func seenRevision(cur Proposal, ed Edits) error {
	want := strconv.FormatInt(domain.UnixMicroUTC(cur.UpdatedAt), 10)
	if ed.SeenUpdatedAt == nil || *ed.SeenUpdatedAt != want {
		return domain.Conflict("this proposal changed while you were reading it; open it again")
	}
	return nil
}

func requireDeadlineWrite(p domain.Principal) error {
	if len(p.Scopes) == 0 {
		return nil
	}
	for _, scope := range p.Scopes {
		if scope == "deadlines:write" {
			return nil
		}
	}
	return domain.Forbidden("accepting a deadline needs the deadlines:write scope")
}

func (s *Service) attendee(ctx context.Context, approver domain.Principal, row Proposal) domain.ID {
	if s.d.Matter != nil {
		_, who, err := s.d.Matter(ctx, row.MatterID)
		if err == nil && !who.IsZero() {
			person := domain.Principal{UserID: who, Roles: []domain.Role{domain.RoleAttorney}, Source: domain.SourceUI}
			if s.d.CanRead == nil || s.d.CanRead(ctx, person, row.FileID) == nil {
				return who
			}
		}
	}
	return approver.UserID
}

func (s *Service) boundEvent(ctx context.Context, p domain.Principal, row Proposal) (calendar.Event, error) {
	if row.TargetEventID.IsZero() {
		return calendar.Event{}, domain.Invalid("target_event_id", "choose the event this notice changes")
	}
	ev, err := s.d.Cal.GetEvent(ctx, p, row.TargetEventID)
	if err != nil {
		return calendar.Event{}, err
	}
	if !row.MatterID.IsZero() && ev.MatterID != row.MatterID {
		return calendar.Event{}, domain.Invalid("target_event_id", "that event is on a different matter")
	}
	evidence := row.Excerpt + "\n" + row.Title + "\n" + row.Anchor
	if !matchCalendarEvent(row, ev, evidence, s.d.Zone()) {
		return calendar.Event{}, domain.Invalid("target_event_id", "that event is not the setting this notice describes")
	}
	return ev, nil
}

const (
	relDifferent = iota
	relSame
	relUncertain
)

func (s *Service) saveProposal(ctx context.Context, src Source, p Proposal) (Proposal, bool, error) {
	rows, err := s.d.Store.List(ctx, ListFilter{})
	if err != nil {
		return Proposal{}, false, err
	}
	revised, handled, err := s.sameFileRevision(ctx, src, p, rows)
	if err != nil || handled {
		return revised, false, err
	}
	p = revised
	for _, old := range rows {
		if old.Status == StatusMerged || old.ID == p.ID {
			continue
		}
		rel := relateProposal(old, p, s.linked(ctx, old.FileID, src.FileID))
		if rel != relSame && lenderRevision(old, src, p) {
			rel = relSame
		}
		switch rel {
		case relSame:
			return s.refresh(ctx, old, src, p)
		case relUncertain:
			if p.Resolution == "" {
				p.Status, p.Resolution = StatusNeeds, ResAmbiguous
				p.Anchor = "may match " + string(old.ID)
			}
		}
	}
	if p.ID.IsZero() {
		id, err := s.id()
		if err != nil {
			return Proposal{}, false, err
		}
		p.ID = id
	}
	return s.d.Store.Insert(ctx, p)
}

func (s *Service) refresh(ctx context.Context, old Proposal, src Source, incoming Proposal) (Proposal, bool, error) {
	if old.Status == StatusAccepted {
		return s.supersede(ctx, old, src, incoming)
	}
	row, err := s.d.Store.Update(ctx, old.ID, func(_ context.Context, p Proposal) (Proposal, []Decision, error) {
		if !unresolved(p.Status) {
			return p, nil, nil
		}
		sameFile := src.FileID == p.FileID
		if sameFile && !src.VersionID.IsZero() {
			p.VersionID = src.VersionID
			if !src.RenditionID.IsZero() {
				p.RenditionID = src.RenditionID
			}
			if incoming.AttorneyOnly {
				p.AttorneyOnly = true
			}
			p.Date = incoming.Date
			p.DueOn = incoming.DueOn
			p.Kind = incoming.Kind
			p.Title = incoming.Title
			p.Time = incoming.Time
			p.EndTime = incoming.EndTime
			p.Location = incoming.Location
			p.Excerpt = incoming.Excerpt
			p.Page = incoming.Page
			p.Anchor = incoming.Anchor
			p.Resolution = incoming.Resolution
			if incoming.Status != "" {
				p.Status = incoming.Status
			}
			p.TimeFrom, p.LocationFrom = "", ""
			p.Fingerprint = fingerprint(p)
			return p, nil, nil
		}
		// The clock and courtroom are whatever the attachment's current text still
		// states. A new version that omits either drops what it lent.
		safe := releaseText(incoming, s.sourceRestricted(ctx, src.FileID, incoming.AttorneyOnly), false, audCalendar)
		p = borrowFrom(p, src.FileID, safe)
		return p, nil, nil
	})
	if err != nil {
		return Proposal{}, false, err
	}
	if err := s.d.Store.AddSource(ctx, row.ID, src.FileID, src.VersionID); err != nil {
		return Proposal{}, false, err
	}
	return row, false, nil
}

// borrowFrom applies what file's current version states to p's borrowed clock and
// courtroom. A file that already lent a value updates or clears it. A file that
// lent nothing fills a missing clock, and the courtroom with it.
func borrowFrom(p Proposal, file domain.ID, safe Proposal) Proposal {
	lentTime, lentPlace := file == p.TimeFrom, file == p.LocationFrom
	if lentTime || lentPlace {
		if lentTime {
			if safe.Time == "" {
				p.Time, p.EndTime, p.TimeFrom = "", "", ""
			} else {
				p.Time, p.EndTime = safe.Time, safe.EndTime
			}
		}
		switch {
		case lentPlace && safe.Location == "":
			p.Location, p.LocationFrom = "", ""
		case lentPlace:
			p.Location = safe.Location
		case p.Location == "" && safe.Location != "" && p.TimeFrom == file:
			p.Location, p.LocationFrom = safe.Location, file
		}
		p.Fingerprint = fingerprint(p)
		return p
	}
	if safe.Time != "" && p.Time == "" {
		p.Time, p.EndTime = safe.Time, safe.EndTime
		p.TimeFrom = file
		if p.Location == "" && safe.Location != "" {
			p.Location, p.LocationFrom = safe.Location, file
		}
		p.Fingerprint = fingerprint(p)
	}
	return p
}

// lender is the file that first stated a value: the file a row borrowed it from,
// or the row's own file.
func lender(from, own domain.ID) domain.ID {
	if !from.IsZero() {
		return from
	}
	return own
}

// lenderRevision reports whether src is a newer version of the attachment that
// lent old its clock or courtroom, for the same setting on the same day. A changed
// clock from that attachment updates the row instead of reading as another hearing.
func lenderRevision(old Proposal, src Source, p Proposal) bool {
	if src.FileID.IsZero() || src.VersionID.IsZero() || src.FileID == old.FileID {
		return false
	}
	if old.TimeFrom != src.FileID && old.LocationFrom != src.FileID {
		return false
	}
	if old.MatterID != p.MatterID || settingGroup(old.Kind) == "" || settingGroup(old.Kind) != settingGroup(p.Kind) {
		return false
	}
	if old.Date == "" || old.Date != p.Date {
		return false
	}
	seen, ok := sourceVersion(old, src.FileID)
	return ok && seen != src.VersionID
}

func sourceVersion(p Proposal, file domain.ID) (domain.ID, bool) {
	for _, ref := range p.Sources {
		if ref.FileID == file {
			return ref.VersionID, true
		}
	}
	return "", false
}

// supersededLine is the line added to an accepted calendar entry when a newer
// version of the attachment that lent its clock or courtroom says something else.
// It names no file and quotes nothing from the document.
const supersededLine = "Superseded: a newer version of the attached document changed this date's time or courtroom. Review it on the matter: "

// supersedeConflict is shown beside the replacement in the review queue.
const supersedeConflict = "the superseded calendar entry"

func matterLink(matter domain.ID) string {
	return "/practice/matters/" + string(matter)
}

// supersede handles a newer version of an attachment that lent an accepted row
// its clock or courtroom. The accepted calendar entry keeps its time and place.
// It gains one Superseded line, and a new proposal with the new values waits for
// review. A version already handled changes nothing.
func (s *Service) supersede(ctx context.Context, acc Proposal, src Source, incoming Proposal) (Proposal, bool, error) {
	touched := []domain.ID{acc.ID}
	finish := func(out Proposal, created bool) (Proposal, bool, error) {
		for _, id := range touched {
			if err := s.d.Store.AddSource(ctx, id, src.FileID, src.VersionID); err != nil {
				return Proposal{}, false, err
			}
		}
		return out, created, nil
	}
	if src.FileID == acc.FileID || (acc.TimeFrom != src.FileID && acc.LocationFrom != src.FileID) {
		return finish(acc, false)
	}
	if seen, ok := sourceVersion(acc, src.FileID); ok && seen == src.VersionID {
		return acc, false, nil
	}
	rows, err := s.d.Store.List(ctx, ListFilter{MatterID: acc.MatterID})
	if err != nil {
		return Proposal{}, false, err
	}
	// Walk to the newest entry for this setting. A replacement still waiting for
	// review takes the newer version itself.
	cur := acc
	for hops := 0; hops < len(rows); hops++ {
		// A replacement still open wins over one already accepted. A declined one
		// leaves cur as the newest entry.
		var next *Proposal
		for i := range rows {
			r := &rows[i]
			if r.Supersedes != cur.ID {
				continue
			}
			if unresolved(r.Status) {
				next = r
				break
			}
			if r.Status == StatusAccepted && next == nil {
				next = r
			}
		}
		if next == nil {
			break
		}
		if unresolved(next.Status) {
			if err := s.d.Store.AddSource(ctx, acc.ID, src.FileID, src.VersionID); err != nil {
				return Proposal{}, false, err
			}
			return s.refresh(ctx, *next, src, incoming)
		}
		cur = *next
		touched = append(touched, cur.ID)
	}
	safe := releaseText(incoming, s.sourceRestricted(ctx, src.FileID, incoming.AttorneyOnly), false, audCalendar)
	want := borrowFrom(cur, src.FileID, safe)
	if want.Time == cur.Time && want.EndTime == cur.EndTime && want.Location == cur.Location {
		return finish(cur, false)
	}
	if err := s.markSuperseded(ctx, cur); err != nil {
		return Proposal{}, false, err
	}
	id, err := s.id()
	if err != nil {
		return Proposal{}, false, err
	}
	next := want
	next.ID, next.CreatedAt, next.UpdatedAt = id, s.now(), time.Time{}
	next.Status, next.Resolution, next.Conflict = StatusPending, "", supersedeConflict
	next.TargetEventID, next.ResultEventID, next.ResultDeadlineID = "", "", ""
	next.DecidedBy, next.DecidedAt = "", time.Time{}
	next.Supersedes = cur.ID
	next.Sources = nil
	for _, ref := range cur.Sources {
		if ref.FileID != src.FileID {
			next.Sources = append(next.Sources, ref)
		}
	}
	next.Sources = append(next.Sources, SourceRef{FileID: src.FileID, VersionID: src.VersionID})
	next.Fingerprint = fingerprint(next)
	row, created, err := s.d.Store.Insert(ctx, next)
	if err != nil {
		return Proposal{}, false, err
	}
	// Ingest announces a created row, so the firm hears about the replacement.
	return finish(row, created)
}

// markSuperseded adds the Superseded line to the accepted calendar entry once. The
// existing notes are kept; the line is appended. Deadlines have no notes field, so
// a deadline is left as it is and the replacement proposal carries the change.
func (s *Service) markSuperseded(ctx context.Context, row Proposal) error {
	if s.d.Cal == nil || row.ResultEventID.IsZero() {
		return nil
	}
	who := s.d.System
	if who.UserID.IsZero() {
		return nil
	}
	ev, err := s.d.Cal.GetEvent(ctx, who, row.ResultEventID)
	if err != nil {
		// An entry someone already deleted has nothing to mark; the replacement
		// still goes to review.
		var api *domain.APIError
		if errors.As(err, &api) && api.Code == domain.CodeNotFound {
			return nil
		}
		return err
	}
	matter := row.MatterID
	if matter.IsZero() {
		matter = ev.MatterID
	}
	line := supersededLine + matterLink(matter)
	if strings.Contains(ev.Notes, line) {
		return nil
	}
	notes := line
	if strings.TrimSpace(ev.Notes) != "" {
		notes = strings.TrimRight(ev.Notes, "\n") + "\n" + line
	}
	_, err = s.d.Cal.UpdateEvent(ctx, who, ev.ID, calendar.EventPatch{Notes: &notes})
	return err
}

// sameFileRevision updates the one unresolved proposal for this file when a
// later version states a different date or time. The old row does not stay
// behind on a version that can no longer be declined.
func (s *Service) sameFileRevision(ctx context.Context, src Source, p Proposal, rows []Proposal) (Proposal, bool, error) {
	if src.FileID.IsZero() || src.VersionID.IsZero() || settingGroup(p.Kind) == "" {
		return p, false, nil
	}
	var match *Proposal
	n := 0
	for i := range rows {
		old := &rows[i]
		if old.Status == StatusMerged || old.FileID != src.FileID || !unresolved(old.Status) {
			continue
		}
		if settingGroup(old.Kind) != settingGroup(p.Kind) || old.VersionID == src.VersionID {
			continue
		}
		n++
		match = old
	}
	if n == 1 {
		return s.refresh(ctx, *match, src, p)
	}
	if !isSetting(p.Kind) {
		return p, false, nil
	}
	var hits []Proposal
	for i := range rows {
		old := rows[i]
		if old.FileID != src.FileID || old.Status != StatusAccepted || !isSetting(old.Kind) || old.ResultEventID.IsZero() {
			continue
		}
		if settingGroup(old.Kind) != settingGroup(p.Kind) {
			continue
		}
		if old.Date == p.Date && (p.Time == "" || old.Time == "" || old.Time == p.Time) {
			continue
		}
		hits = append(hits, old)
	}
	if len(hits) != 1 {
		return p, false, nil
	}
	p.Kind = KindReschedule
	p.TargetEventID = hits[0].ResultEventID
	p.Anchor = "revised order\n" + hits[0].Title
	p.Status = StatusPending
	p.Resolution = ""
	return p, false, nil
}

func relateProposal(old, next Proposal, linked bool) int {
	if linked && old.MatterID == next.MatterID && settingGroup(old.Kind) != "" && settingGroup(old.Kind) == settingGroup(next.Kind) && old.Date != "" && old.Date == next.Date {
		if old.Time != "" && next.Time != "" && old.Time != next.Time {
			return relUncertain
		}
		// The same filing, day, and clock is one hearing even when the notice and
		// the attachment describe it with different words.
		if old.Time != "" && old.Time == next.Time {
			return relSame
		}
		if titlesCompatible(old.Title, next.Title) {
			return relSame
		}
		return relDifferent
	}
	if old.MatterID != next.MatterID {
		return relDifferent
	}
	if settingGroup(old.Kind) == "" || settingGroup(old.Kind) != settingGroup(next.Kind) {
		return relDifferent
	}
	if old.Date == "" || next.Date == "" || old.Date != next.Date {
		return relDifferent
	}
	if old.Time != "" && next.Time != "" && old.Time != next.Time {
		return relDifferent
	}
	if titlesCompatible(old.Title, next.Title) {
		return relSame
	}
	if old.Time == "" && next.Time == "" {
		return relDifferent
	}
	if old.Time == "" || next.Time == "" {
		return relUncertain
	}
	return relDifferent
}

func settingGroup(kind string) string {
	switch kind {
	case KindHearing, KindAppearance, KindTrial:
		return "setting"
	case KindCancel:
		return "cancel"
	case KindReschedule:
		return "reschedule"
	case KindDeadline:
		return "deadline"
	default:
		return ""
	}
}

// priorSetting reports whether source names day as the setting being moved,
// not merely a date that happens to appear in the notice.
func priorSetting(source, day string) bool {
	if !dateAppearsIn(day, source, 0) {
		return false
	}
	for _, part := range regexp.MustCompile(`[\n.]+`).Split(source, -1) {
		part = strings.TrimSpace(part)
		if part == "" || !dateAppearsIn(day, part, 0) {
			continue
		}
		if head, ok := beforeMove(part); ok {
			if dateAppearsIn(day, head, 0) {
				return true
			}
			continue
		}
		low := strings.ToLower(part)
		if strings.Contains(low, "was set for") || strings.Contains(low, "previously") || strings.Contains(low, "original") {
			return true
		}
	}
	return false
}

// priorClock is the clock written with the prior date, before "continued to".
// The proposal's own time is the new setting and is not used here.
func priorClock(source, day string) string {
	for _, part := range regexp.MustCompile(`[\n.]+`).Split(source, -1) {
		part = strings.TrimSpace(part)
		head, ok := beforeMove(part)
		if !ok || !dateAppearsIn(day, head, 0) {
			continue
		}
		m := regexp.MustCompile(`(?i)(\d{1,2}:\d{2}\s*[ap]\.?\s*m\.?)`).FindStringSubmatch(head)
		if m == nil {
			return ""
		}
		return normTime(m[1])
	}
	return ""
}

// span builds the event window. A stated start with no stated end is held for one
// hour so the calendar can store it; the note says the court did not state the end.
// ponytail: ceiling: one hour when the order gives a start and no end. Upgrade path:
// store an open-ended event once the calendar allows a start without an end. trigger:
// calendar events accept a start time with no end time.
func (s *Service) span(row Proposal) (start, end time.Time, allDay bool, err error) {
	loc := s.d.Zone()
	if row.Date == "" {
		return time.Time{}, time.Time{}, false, domain.Invalid("date", "a date is required")
	}
	start, ok := atClock(row.Date, row.Time, loc)
	if !ok {
		return time.Time{}, time.Time{}, false, domain.Invalid("date", "the date is not a real calendar day")
	}
	if row.Time == "" {
		end = start.AddDate(0, 0, 1)
		return start, end, true, nil
	}
	if row.EndTime != "" {
		end, ok = atClock(row.Date, row.EndTime, loc)
		if !ok || !end.After(start) {
			return time.Time{}, time.Time{}, false, domain.Invalid("end_time", "the end time is not after the start")
		}
		return start, end, false, nil
	}
	return start, start.Add(time.Hour), false, nil
}

func (s *Service) notes(row Proposal) string {
	var b strings.Builder
	b.WriteString("Proposed from a court document.")
	if row.Time != "" && row.EndTime == "" {
		b.WriteString(" The court did not state an end time; this hold is one hour.")
	}
	if row.Page != "" {
		b.WriteString(" Page " + row.Page + ".")
	}
	b.WriteString("\n")
	b.WriteString(markerPrefix)
	b.WriteString(string(row.ID))
	return b.String()
}

func (s *Service) markerNeedles(ctx context.Context, row Proposal) []string {
	needles := []string{markerPrefix + string(row.ID)}
	if row.ID.IsZero() || row.Time == "" || row.MatterID.IsZero() {
		if row.ID.IsZero() {
			return nil
		}
		return needles
	}
	others, err := s.d.Store.List(ctx, ListFilter{MatterID: row.MatterID})
	if err != nil {
		return needles
	}
	replaced := supersededChain(others, row)
	for _, other := range others {
		if row.Kind == KindCancel || row.Kind == KindReschedule || !isSetting(other.Kind) || settingGroup(other.Kind) != settingGroup(row.Kind) {
			continue
		}
		if other.ID == row.ID || replaced[other.ID] || other.Date != row.Date || other.Time == "" || other.Time != row.Time {
			continue
		}
		if !s.sharesFiling(ctx, row, other) {
			continue
		}
		needles = append(needles, markerPrefix+string(other.ID))
	}
	return needles
}

func (s *Service) cohort(ctx context.Context, row Proposal) []domain.ID {
	ids := []domain.ID{row.ID}
	rows, err := s.d.Store.List(ctx, ListFilter{})
	if err != nil {
		return ids
	}
	for _, other := range rows {
		if other.ID == row.ID || other.Status == StatusMerged {
			continue
		}
		sameSetting := other.MatterID == row.MatterID && other.Date != "" && other.Date == row.Date && settingGroup(other.Kind) != "" && settingGroup(other.Kind) == settingGroup(row.Kind)
		if sameSetting || s.sharesFiling(ctx, row, other) {
			ids = append(ids, other.ID)
		}
	}
	return ids
}

func (s *Service) acceptedSibling(ctx context.Context, row Proposal) (domain.ID, bool) {
	if !isSetting(row.Kind) || row.Date == "" || row.Time == "" {
		return "", false
	}
	rows, err := s.d.Store.List(ctx, ListFilter{MatterID: row.MatterID})
	if err != nil {
		return "", false
	}
	// The entries a replacement supersedes are the ones it must not be folded into.
	replaced := supersededChain(rows, row)
	for _, other := range rows {
		if other.ID == row.ID || replaced[other.ID] || other.Status != StatusAccepted || other.ResultEventID.IsZero() || !isSetting(other.Kind) {
			continue
		}
		if other.Date != row.Date || other.Time != row.Time {
			continue
		}
		if s.sharesFiling(ctx, row, other) || titleAgrees(row.Title, other.Title) {
			return other.ResultEventID, true
		}
	}
	return "", false
}

// supersededChain is every earlier row that row replaces, following Supersedes.
func supersededChain(rows []Proposal, row Proposal) map[domain.ID]bool {
	out := map[domain.ID]bool{}
	byID := make(map[domain.ID]Proposal, len(rows))
	for _, r := range rows {
		byID[r.ID] = r
	}
	for at := row.Supersedes; !at.IsZero() && !out[at]; {
		out[at] = true
		at = byID[at].Supersedes
	}
	return out
}

func (s *Service) findMarked(ctx context.Context, p domain.Principal, row Proposal, needles []string) (domain.ID, bool) {
	if row.MatterID.IsZero() {
		return "", false
	}
	evs, err := s.d.Cal.ListEvents(ctx, p, calendar.EventFilter{
		From: s.now().AddDate(-2, 0, 0), To: s.now().AddDate(2, 0, 0), MatterID: row.MatterID,
	})
	if err != nil {
		return "", false
	}
	if len(needles) == 0 {
		needles = []string{markerPrefix + string(row.ID)}
	}
	for _, e := range evs {
		for _, needle := range needles {
			if needle != "" && strings.Contains(e.Notes, needle) {
				return e.ID, true
			}
		}
	}
	return "", false
}

func (s *Service) sharesFiling(ctx context.Context, a, b Proposal) bool {
	if a.FileID == b.FileID || sourceHas(a, b.FileID) || sourceHas(b, a.FileID) {
		return true
	}
	if s.linked(ctx, a.FileID, b.FileID) {
		return true
	}
	for _, src := range a.Sources {
		if src.FileID == b.FileID || s.linked(ctx, src.FileID, b.FileID) {
			return true
		}
		for _, other := range b.Sources {
			if src.FileID == other.FileID || s.linked(ctx, src.FileID, other.FileID) {
				return true
			}
		}
	}
	return false
}

func atClock(date, clock string, loc *time.Location) (time.Time, bool) {
	if loc == nil {
		loc = time.UTC
	}
	day, err := time.ParseInLocation("2006-01-02", date, loc)
	if err != nil {
		return time.Time{}, false
	}
	if clock == "" {
		return time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, loc), true
	}
	m := regexp.MustCompile(`^(\d{1,2}):(\d{2}) ([AP]M)$`).FindStringSubmatch(clock)
	if m == nil {
		return time.Time{}, false
	}
	h, _ := strconv.Atoi(m[1])
	min, _ := strconv.Atoi(m[2])
	if h < 1 || h > 12 || min > 59 {
		return time.Time{}, false
	}
	if m[3] == "PM" && h < 12 {
		h += 12
	}
	if m[3] == "AM" && h == 12 {
		h = 0
	}
	return time.Date(day.Year(), day.Month(), day.Day(), h, min, 0, 0, loc), true
}

func (s *Service) announce(ctx context.Context, src Source) {
	if s.d.Notify == nil && s.d.Mail == nil {
		return
	}
	var people []domain.Principal
	if s.d.Readers != nil {
		people, _ = s.d.Readers(ctx, src.MatterID)
	}
	link := "/calendar/court-proposals?file=" + string(src.FileID)
	safe := releaseText(Proposal{Title: "Court dates to review", Excerpt: src.Text, Kind: KindHearing}, s.sourceRestricted(ctx, src.FileID, src.AttorneyOnly), false, audNotice)
	title := safe.Title
	body := "A court document has dates waiting for review."
	if safe.Excerpt != "" {
		body = safe.Excerpt
	}
	for _, person := range people {
		if s.d.CanRead != nil && s.d.CanRead(ctx, person, src.FileID) != nil {
			continue
		}
		if s.d.Notify != nil && s.want(ctx, person.UserID, "in_app") {
			_ = s.d.Notify(ctx, Notice{User: person.UserID, Title: title, Body: body, Link: link, Matter: src.MatterID})
		}
		if s.d.Mail != nil && s.d.Address != nil && s.want(ctx, person.UserID, "email") {
			if addr, err := s.d.Address(ctx, person.UserID); err == nil && addr != "" {
				_ = s.d.Mail(ctx, addr, title, body+" Open Court dates to review in Togavsu.")
			}
		}
	}
}

func (s *Service) want(ctx context.Context, user domain.ID, channel string) bool {
	if s.d.Wants == nil {
		return channel == "in_app"
	}
	ok, err := s.d.Wants(ctx, user, channel)
	return err == nil && ok
}

// RunOnce claims one due job and proposes from its text. A worker that stopped
// mid-job can be claimed again after its lease ends. Proposals already stored for
// that version are not created again.
func (s *Service) RunOnce(ctx context.Context) (ran bool, err error) {
	timing := s.jobTiming(ctx)
	j, ok, err := s.d.Store.Claim(ctx, s.d.Worker, s.now(), timing.Lease)
	if err != nil || !ok {
		return false, err
	}
	defer func() {
		if rec := recover(); rec != nil {
			ran = true
			_, _ = s.hold(ctx, Source{FileID: j.FileID, VersionID: j.VersionID, RenditionID: j.RenditionID, MatterID: j.MatterID}, ResExtract, "Date extraction did not finish.")
			err = s.requeueClaim(ctx, j, jobFailed, "extraction stopped", s.now())
		}
	}()
	if j.RenditionID.IsZero() {
		if s.publicationStopped(ctx, j, timing) {
			src := Source{FileID: j.FileID, VersionID: j.VersionID, RenditionID: j.RenditionID, MatterID: j.MatterID}
			if _, ierr := s.hold(ctx, src, ResMissing, "The document was not published."); ierr != nil {
				return true, ierr
			}
			return true, s.finishClaim(ctx, j)
		}
		return true, s.requeueClaim(ctx, j, jobQueued, "waiting for the published copy", s.now().Add(timing.Retry))
	}
	text := ""
	if s.d.Text != nil {
		text, err = s.d.Text(ctx, j)
	}
	if err != nil || strings.TrimSpace(text) == "" {
		if j.Attempts >= timing.MissingAttempts {
			src := Source{FileID: j.FileID, VersionID: j.VersionID, RenditionID: j.RenditionID, MatterID: j.MatterID}
			if _, ierr := s.hold(ctx, src, ResMissing, "The document's text was not available."); ierr != nil {
				return true, ierr
			}
			return true, s.finishClaim(ctx, j)
		}
		return true, s.requeueClaim(ctx, j, jobQueued, "source text is not ready", s.now().Add(timing.Retry))
	}
	status := ""
	if s.d.Matter != nil && !j.MatterID.IsZero() {
		status, _, _ = s.d.Matter(ctx, j.MatterID)
	}
	src := Source{
		FileID: j.FileID, VersionID: j.VersionID, RenditionID: j.RenditionID, MatterID: j.MatterID,
		MatterStatus: status, Text: text, RefYear: s.now().Year(), ExpectCourt: true,
	}
	if s.d.Restricted != nil {
		only, rerr := s.d.Restricted(ctx, j.FileID)
		if rerr != nil {
			return true, s.requeueClaim(ctx, j, jobQueued, rerr.Error(), s.now().Add(timing.Retry))
		}
		src.AttorneyOnly = only
	}
	if _, err = s.Ingest(ctx, src); err != nil {
		if j.Attempts >= timing.ExtractAttempts {
			_ = s.requeueClaim(ctx, j, jobFailed, err.Error(), s.now())
			_, _ = s.hold(ctx, Source{FileID: j.FileID, VersionID: j.VersionID, RenditionID: j.RenditionID, MatterID: j.MatterID}, ResExtract, "Date extraction did not finish.")
			return true, nil
		}
		return true, s.requeueClaim(ctx, j, jobQueued, err.Error(), s.now().Add(timing.Retry))
	}
	return true, s.finishClaim(ctx, j)
}

// publicationStopped is true when Doc Tender will not publish this version, or
// the wait has used the same retry limit as missing text. A closed matter and a
// terminal precheck never produce a rendition.
func (s *Service) publicationStopped(ctx context.Context, j Job, timing JobTiming) bool {
	if j.Attempts >= timing.MissingAttempts {
		return true
	}
	if s.d.Matter == nil || j.MatterID.IsZero() {
		return false
	}
	status, _, err := s.d.Matter(ctx, j.MatterID)
	return err == nil && status == "closed"
}

func (s *Service) finishClaim(ctx context.Context, j Job) error {
	return s.d.Store.Finish(ctx, j.ID, j.LeaseOwner, j.ClaimToken)
}

func (s *Service) requeueClaim(ctx context.Context, j Job, status, errText string, next time.Time) error {
	return s.d.Store.Requeue(ctx, j.ID, j.LeaseOwner, j.ClaimToken, status, errText, next)
}

// Run processes jobs until ctx ends. A job error leaves the row queued or failed
// and the loop keeps going; stopping here would drop later notices until restart.
func (s *Service) Run(ctx context.Context) error {
	poll := s.jobTiming(ctx).Poll
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		_, _ = s.RunOnce(ctx)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

// NoteLinked records that two files are the same filing. Proposals for the same
// date and matter collapse to one row so a notice and its attachment are not two hearings.
func (s *Service) NoteLinked(ctx context.Context, a, b domain.ID) error {
	rows, err := s.d.Store.List(ctx, ListFilter{})
	if err != nil {
		return err
	}
	var ids []domain.ID
	for _, row := range rows {
		if row.FileID == a || row.FileID == b || sourceHas(row, a) || sourceHas(row, b) {
			ids = append(ids, row.ID)
		}
	}
	return s.d.Store.Lock(ctx, ids, func(ctx context.Context) error {
		if err := s.d.Store.Link(ctx, a, b); err != nil {
			return err
		}
		rows, err = s.d.Store.List(ctx, ListFilter{})
		if err != nil {
			return err
		}
		var keep []Proposal
		for _, row := range rows {
			if row.Status == StatusMerged {
				continue
			}
			if row.FileID == a || row.FileID == b || sourceHas(row, a) || sourceHas(row, b) {
				keep = append(keep, row)
			}
		}
		for i := range keep {
			for j := i + 1; j < len(keep); j++ {
				if keep[i].Status == StatusMerged || keep[j].Status == StatusMerged {
					continue
				}
				if relateProposal(keep[i], keep[j], true) != relSame {
					continue
				}
				winner, loser := keep[i], keep[j]
				_, merged, err := s.d.Store.Combine(ctx, winner.ID, loser.ID, func(_ context.Context, p Proposal) (Proposal, error) {
					if p.Time == "" && loser.Time != "" {
						p.Time, p.EndTime = loser.Time, loser.EndTime
						p.TimeFrom = lender(loser.TimeFrom, loser.FileID)
						if p.Location == "" && loser.Location != "" {
							p.Location = loser.Location
							p.LocationFrom = lender(loser.LocationFrom, loser.FileID)
						}
						p.Fingerprint = fingerprint(p)
					}
					return p, nil
				})
				if err != nil {
					return err
				}
				if !merged {
					freshW, werr := s.d.Store.Get(ctx, winner.ID)
					freshL, lerr := s.d.Store.Get(ctx, loser.ID)
					if werr != nil || lerr != nil {
						return err
					}
					var drop Proposal
					switch {
					case freshW.Status == StatusAccepted && unresolved(freshL.Status):
						drop = freshL
					case freshL.Status == StatusAccepted && unresolved(freshW.Status):
						drop = freshW
					default:
						continue
					}
					_, err = s.d.Store.Update(ctx, drop.ID, func(_ context.Context, p Proposal) (Proposal, []Decision, error) {
						p.Status = StatusMerged
						p.Fingerprint = "merged|" + string(p.ID)
						return p, nil, nil
					})
					if err != nil {
						return err
					}
					continue
				}
				if err := s.d.Store.AddSource(ctx, winner.ID, loser.FileID, loser.VersionID); err != nil {
					return err
				}
				keep[j].Status = StatusMerged
			}
		}
		return nil
	})
}

func (s *Service) linked(ctx context.Context, a, b domain.ID) bool {
	if a.IsZero() || b.IsZero() || a == b {
		return false
	}
	ids, err := s.d.Store.Linked(ctx, a)
	if err != nil {
		return false
	}
	for _, id := range ids {
		if id == b {
			return true
		}
	}
	return false
}

// ImportResult is a manual drop. Waiting is set when the bytes are not text yet
// and a job will read them after Doc Tender publishes the Markdown copy.
type ImportResult struct {
	Proposals []Proposal
	Waiting   bool
	JobID     domain.ID
}

// Import proposes from text the person dropped, or queues the file until its text exists.
func (s *Service) Import(ctx context.Context, _ domain.Principal, src Source) (ImportResult, error) {
	// A dropped file waits for Doc Tender's published rendition. Reading the raw
	// bytes here would call the model before that screening and could approve a
	// date with no rendition.
	src.Text = ""
	ok, err := s.Enqueue(ctx, Job{FileID: src.FileID, VersionID: src.VersionID, RenditionID: src.RenditionID, MatterID: src.MatterID})
	if err != nil {
		return ImportResult{}, err
	}
	_ = ok
	j, found, err := s.d.Store.JobByVersion(ctx, src.FileID, src.VersionID)
	if err != nil {
		return ImportResult{}, err
	}
	res := ImportResult{Waiting: true}
	if found {
		res.JobID = j.ID
	}
	return res, nil
}
