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
	// Matter returns the matter status and its responsible attorney.
	Matter  func(ctx context.Context, id domain.ID) (status string, responsible domain.ID, err error)
	Readers func(ctx context.Context, matter domain.ID) ([]domain.Principal, error)
	Wants   func(ctx context.Context, user domain.ID, channel string) (bool, error)
	Notify  func(ctx context.Context, n Notice) error
	Mail    func(ctx context.Context, to, subject, body string) error
	Address func(ctx context.Context, user domain.ID) (string, error)
	System  domain.Principal
	Worker  string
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

// Ingest proposes dates from src. The same fingerprint on the same matter is one
// proposal; a later copy only adds its file as another source.
func (s *Service) Ingest(ctx context.Context, src Source) ([]Proposal, error) {
	if strings.TrimSpace(src.Text) == "" {
		return s.holdMissing(ctx, src)
	}
	if src.RefYear == 0 {
		src.RefYear = s.now().Year()
	}
	found := Extract(src.Text, src.RefYear)
	if s.d.Model != nil {
		extra, err := s.d.Model.Extract(ctx, src.Text)
		if err == nil {
			found = MergeVerified(src.Text, found, extra, src.RefYear)
		}
	}
	rules, err := s.d.Store.Rules(ctx)
	if err != nil {
		return nil, err
	}
	found = applyRules(src.Text, found, rules)
	var made []Proposal
	for _, c := range found {
		p, err := s.build(ctx, src, c)
		if err != nil {
			return nil, err
		}
		row, created, err := s.d.Store.Insert(ctx, p)
		if err != nil {
			return nil, err
		}
		if !created {
			if err := s.d.Store.AddSource(ctx, row.ID, src.FileID, src.VersionID); err != nil {
				return nil, err
			}
			continue
		}
		made = append(made, row)
	}
	if len(found) > 0 {
		s.clearMissing(ctx, src)
	}
	if len(made) > 0 {
		s.announce(ctx, src)
	}
	return made, nil
}

func (s *Service) clearMissing(ctx context.Context, src Source) {
	rows, err := s.d.Store.ByFile(ctx, src.FileID)
	if err != nil {
		return
	}
	want := "missing|" + string(src.FileID) + "|" + string(src.VersionID)
	for _, row := range rows {
		if row.Fingerprint != want || row.Status == StatusMerged {
			continue
		}
		_, _ = s.d.Store.Update(ctx, row.ID, func(p Proposal) (Proposal, error) {
			p.Status = StatusMerged
			return p, nil
		})
	}
}

func (s *Service) holdMissing(ctx context.Context, src Source) ([]Proposal, error) {
	p := Proposal{
		FileID: src.FileID, VersionID: src.VersionID, RenditionID: src.RenditionID, MatterID: src.MatterID,
		Fingerprint: "missing|" + string(src.FileID) + "|" + string(src.VersionID),
		Kind:        KindMention, Title: "Court document needs review", Status: StatusNeeds, Resolution: ResMissing,
		AttorneyOnly: src.AttorneyOnly, Excerpt: "The document's text was not available.",
		CreatedAt: s.now(), Sources: []SourceRef{{FileID: src.FileID, VersionID: src.VersionID}},
	}
	if src.MatterID.IsZero() {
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
	extra := ""
	if p.Kind == KindDeadline {
		extra = "|" + slug(p.Title)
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
	evs, err := s.d.Cal.ListEvents(ctx, who, calendar.EventFilter{
		From: start.AddDate(0, 0, -1), To: start.AddDate(0, 0, 2), MatterID: src.MatterID,
	})
	if err != nil {
		return p
	}
	if p.Kind == KindCancel || p.Kind == KindReschedule {
		hits := matchEvents(p, evs)
		switch len(hits) {
		case 1:
			p.TargetEventID = hits[0].ID
		default:
			if len(hits) > 1 {
				p.Status, p.Resolution = StatusNeeds, ResAmbiguous
			}
		}
	}
	for _, e := range evs {
		if e.ID == p.TargetEventID {
			continue
		}
		if overlaps(start, p, e) {
			p.Conflict = e.Title
			break
		}
	}
	if isSetting(p.Kind) || p.Kind == KindReschedule {
		prior, err := s.d.Store.ByFile(ctx, src.FileID)
		if err != nil {
			return p
		}
		var moved []Proposal
		for _, old := range prior {
			if old.Status == StatusAccepted && isSetting(old.Kind) && old.Date != "" && old.Date != p.Date && !old.ResultEventID.IsZero() {
				moved = append(moved, old)
			}
		}
		switch len(moved) {
		case 1:
			p.Kind = KindReschedule
			p.TargetEventID = moved[0].ResultEventID
			p.Fingerprint = fingerprint(p)
			if p.Resolution == "" || p.Resolution == ResUnclassified {
				p.Status = StatusPending
				p.Resolution = ""
			}
		default:
			if len(moved) > 1 {
				p.Status, p.Resolution = StatusNeeds, ResAmbiguous
			}
		}
	}
	return p
}

func isSetting(kind string) bool {
	return kind == KindHearing || kind == KindAppearance || kind == KindTrial
}

func matchEvents(p Proposal, evs []calendar.Event) []calendar.Event {
	var hits []calendar.Event
	for _, e := range evs {
		day := e.Start().Format("2006-01-02")
		if p.Kind == KindReschedule {
			if strings.Contains(strings.ToLower(e.Title), strings.ToLower(firstWord(p.Title))) && firstWord(p.Title) != "" {
				hits = append(hits, e)
			}
			continue
		}
		if day == p.Date {
			hits = append(hits, e)
		}
	}
	return hits
}

func firstWord(s string) string {
	f := strings.Fields(s)
	if len(f) == 0 {
		return ""
	}
	return f[0]
}

func overlaps(start time.Time, p Proposal, e calendar.Event) bool {
	if p.Time == "" {
		return e.Start().Format("2006-01-02") == p.Date && !e.AllDay
	}
	end := start.Add(time.Hour)
	return start.Before(e.End()) && end.After(e.Start())
}

func applyRules(text string, cands []Candidate, rules []Rule) []Candidate {
	low := strings.ToLower(text)
	var drop []string
	for _, rule := range rules {
		phrase := strings.ToLower(strings.TrimSpace(rule.Phrase))
		if !rule.Active || phrase == "" || rule.OffsetDays == 0 || !strings.Contains(low, phrase) {
			continue
		}
		anchor := ""
		for _, c := range cands {
			if c.Date == "" || !anchorMatches(rule.Anchor, c.Kind) {
				continue
			}
			if anchor == "" || c.Date < anchor {
				anchor = c.Date
			}
		}
		if anchor == "" {
			continue
		}
		due, err := addDays(anchor, rule.OffsetDays)
		if err != nil {
			continue
		}
		title := rule.Title
		if title == "" {
			title = "Deadline"
		}
		cands = append(cands, Candidate{
			Kind: KindDeadline, Title: title, Date: due, Excerpt: rule.Phrase,
			Anchor: strconv.Itoa(rule.OffsetDays) + " days after " + anchor, Calculated: true,
		})
		drop = append(drop, phrase)
	}
	if len(drop) == 0 {
		return cands
	}
	var out []Candidate
	for _, c := range cands {
		if c.Kind == KindRelative {
			a := strings.ToLower(c.Anchor)
			skip := false
			for _, phrase := range drop {
				if strings.Contains(a, phrase) || strings.Contains(phrase, a) {
					skip = true
				}
			}
			if skip {
				continue
			}
		}
		out = append(out, c)
	}
	return out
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
		if s.allowed(ctx, p, row) {
			out = append(out, row)
		}
	}
	return out, nil
}

// Get returns one proposal the caller may read.
func (s *Service) Get(ctx context.Context, p domain.Principal, id domain.ID) (Proposal, error) {
	row, err := s.d.Store.Get(ctx, id)
	if err != nil {
		return Proposal{}, err
	}
	if !s.allowed(ctx, p, row) {
		return Proposal{}, domain.NotFound("court calendar proposal")
	}
	return row, nil
}

func (s *Service) allowed(ctx context.Context, p domain.Principal, row Proposal) bool {
	if s.d.CanRead == nil {
		return true
	}
	return s.d.CanRead(ctx, p, row.FileID) == nil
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
	return s.decide(ctx, p, id, "accept", ed)
}

// Decline keeps the proposal and writes nothing to the calendar.
func (s *Service) Decline(ctx context.Context, p domain.Principal, id domain.ID) (Proposal, error) {
	return s.decide(ctx, p, id, "decline", Edits{})
}

// Defer leaves the proposal in the queue.
func (s *Service) Defer(ctx context.Context, p domain.Principal, id domain.ID) (Proposal, error) {
	return s.decide(ctx, p, id, "defer", Edits{})
}

// Bulk applies action to each id. One failure does not undo the others.
func (s *Service) Bulk(ctx context.Context, p domain.Principal, ids []domain.ID, action string) (done []Proposal, failed []domain.ID, err error) {
	if action != "accept" && action != "decline" {
		return nil, nil, domain.Invalid("action", "action must be accept or decline")
	}
	for _, id := range ids {
		var row Proposal
		var e error
		if action == "accept" {
			row, e = s.Accept(ctx, p, id, Edits{})
		} else {
			row, e = s.Decline(ctx, p, id)
		}
		if e != nil {
			failed = append(failed, id)
			continue
		}
		done = append(done, row)
	}
	return done, failed, nil
}

func (s *Service) decide(ctx context.Context, p domain.Principal, id domain.ID, action string, ed Edits) (Proposal, error) {
	var stale bool
	row, err := s.d.Store.Update(ctx, id, func(cur Proposal) (Proposal, error) {
		if !s.allowed(ctx, p, cur) {
			return Proposal{}, domain.NotFound("court calendar proposal")
		}
		if cur.Status == StatusAccepted && action == "accept" {
			return cur, nil
		}
		if cur.Status == StatusDeclined && action != "accept" {
			return cur, nil
		}
		if cur.Status == StatusMerged {
			return Proposal{}, domain.NotFound("court calendar proposal")
		}
		if s.stale(ctx, cur) {
			stale = true
			cur.Status, cur.Resolution = StatusNeeds, ResSource
			return cur, nil
		}
		applyEdits(&cur, ed)
		cur.Fingerprint = fingerprint(cur)
		switch action {
		case "decline":
			cur.Status = StatusDeclined
			cur.DecidedBy, cur.DecidedAt = p.UserID, s.now()
			return cur, nil
		case "defer":
			if cur.Status == StatusAccepted {
				return Proposal{}, domain.Conflict("this proposal was already accepted")
			}
			cur.Status = StatusDeferred
			cur.DecidedBy, cur.DecidedAt = p.UserID, s.now()
			return cur, nil
		default:
			return s.writeCalendar(ctx, p, cur)
		}
	})
	if err != nil {
		return Proposal{}, err
	}
	if err := s.d.Store.AddDecision(ctx, Decision{At: s.now(), ProposalID: row.ID, Actor: p.UserID, Action: action, Detail: row.Status}); err != nil {
		return Proposal{}, err
	}
	if stale {
		return row, domain.Conflict("this document has a newer version; review that one before accepting")
	}
	return row, nil
}

func (s *Service) stale(ctx context.Context, p Proposal) bool {
	if s.d.Version == nil || p.VersionID.IsZero() {
		return false
	}
	cur, err := s.d.Version(ctx, p.FileID)
	if err != nil || cur.IsZero() {
		return false
	}
	return cur != p.VersionID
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

func (s *Service) writeCalendar(ctx context.Context, p domain.Principal, row Proposal) (Proposal, error) {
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
	if s.d.Cal == nil {
		return Proposal{}, errors.New("courtcal: calendar is not configured")
	}
	if id, ok := s.findMarked(ctx, p, row); ok {
		row.ResultEventID = id
		row.Status = StatusAccepted
		row.DecidedBy, row.DecidedAt = p.UserID, s.now()
		return row, nil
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
		who := rowResponsible(ctx, s, row, p)
		dl, err := s.d.Cal.CreateDeadline(ctx, p, calendar.DeadlineInput{
			MatterID: row.MatterID, Title: row.Title, DueOn: due, ResponsibleUserID: who,
		})
		if err != nil {
			return Proposal{}, err
		}
		row.ResultDeadlineID = dl.ID
	case KindCancel:
		if row.TargetEventID.IsZero() {
			return Proposal{}, domain.Invalid("target_event_id", "choose the event this notice cancels")
		}
		if _, err := s.d.Cal.GetEvent(ctx, p, row.TargetEventID); err != nil {
			return Proposal{}, err
		}
		if err := s.d.Cal.DeleteEvent(ctx, p, row.TargetEventID); err != nil {
			return Proposal{}, err
		}
		row.ResultEventID = row.TargetEventID
	case KindReschedule:
		if row.TargetEventID.IsZero() {
			return Proposal{}, domain.Invalid("target_event_id", "choose the event this notice moves")
		}
		start, end, allDay, err := s.span(row)
		if err != nil {
			return Proposal{}, err
		}
		title, loc := row.Title, row.Location
		patch := calendar.EventPatch{Title: &title, StartsAt: &start, EndsAt: &end, AllDay: &allDay, Location: &loc}
		ev, err := s.d.Cal.UpdateEvent(ctx, p, row.TargetEventID, patch)
		if err != nil {
			return Proposal{}, err
		}
		row.ResultEventID = ev.ID
	default:
		start, end, allDay, err := s.span(row)
		if err != nil {
			return Proposal{}, err
		}
		ev, err := s.d.Cal.CreateEvent(ctx, p, calendar.EventInput{
			Title: row.Title, Kind: calendar.KindCourtDate, StartsAt: start, EndsAt: end, AllDay: allDay,
			MatterID: row.MatterID, Location: row.Location, Notes: s.notes(row),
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

func rowResponsible(ctx context.Context, s *Service, row Proposal, p domain.Principal) domain.ID {
	if s.d.Matter != nil {
		_, who, err := s.d.Matter(ctx, row.MatterID)
		if err == nil && !who.IsZero() {
			return who
		}
	}
	return p.UserID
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

func (s *Service) findMarked(ctx context.Context, p domain.Principal, row Proposal) (domain.ID, bool) {
	if row.Date == "" {
		return "", false
	}
	start, ok := atClock(row.Date, row.Time, s.d.Zone())
	if !ok {
		return "", false
	}
	evs, err := s.d.Cal.ListEvents(ctx, p, calendar.EventFilter{
		From: start.AddDate(0, 0, -1), To: start.AddDate(0, 0, 2), MatterID: row.MatterID,
	})
	if err != nil {
		return "", false
	}
	needle := markerPrefix + string(row.ID)
	for _, e := range evs {
		if strings.Contains(e.Notes, needle) {
			return e.ID, true
		}
	}
	return "", false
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
	const title = "Court dates to review"
	const body = "A court document has dates waiting for review."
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
func (s *Service) RunOnce(ctx context.Context) (bool, error) {
	j, ok, err := s.d.Store.Claim(ctx, s.d.Worker, s.now(), 2*time.Minute)
	if err != nil || !ok {
		return false, err
	}
	text := ""
	if s.d.Text != nil {
		text, err = s.d.Text(ctx, j)
	}
	if err != nil || strings.TrimSpace(text) == "" {
		if j.Attempts >= 8 {
			src := Source{FileID: j.FileID, VersionID: j.VersionID, RenditionID: j.RenditionID, MatterID: j.MatterID}
			if _, ierr := s.holdMissing(ctx, src); ierr != nil {
				return true, ierr
			}
			return true, s.d.Store.Finish(ctx, j.ID)
		}
		next := s.now().Add(15 * time.Second)
		return true, s.d.Store.Requeue(ctx, j.ID, jobQueued, "source text is not ready", next)
	}
	status := ""
	if s.d.Matter != nil && !j.MatterID.IsZero() {
		status, _, _ = s.d.Matter(ctx, j.MatterID)
	}
	if _, err = s.Ingest(ctx, Source{
		FileID: j.FileID, VersionID: j.VersionID, RenditionID: j.RenditionID, MatterID: j.MatterID,
		MatterStatus: status, Text: text, RefYear: s.now().Year(),
	}); err != nil {
		if j.Attempts >= 5 {
			_ = s.d.Store.Requeue(ctx, j.ID, jobFailed, err.Error(), s.now())
			_, _ = s.holdMissing(ctx, Source{FileID: j.FileID, VersionID: j.VersionID, RenditionID: j.RenditionID, MatterID: j.MatterID})
			return true, nil
		}
		return true, s.d.Store.Requeue(ctx, j.ID, jobQueued, err.Error(), s.now().Add(time.Minute))
	}
	return true, s.d.Store.Finish(ctx, j.ID)
}

// Run processes jobs until ctx ends. A job error leaves the row queued or failed
// and the loop keeps going; stopping here would drop later notices until restart.
func (s *Service) Run(ctx context.Context) error {
	t := time.NewTicker(2 * time.Second)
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
	type key struct{ fp string }
	first := map[key]Proposal{}
	for _, row := range rows {
		if row.Status == StatusMerged {
			continue
		}
		if !sourceHas(row, a) && !sourceHas(row, b) && row.FileID != a && row.FileID != b {
			continue
		}
		k := key{row.Fingerprint}
		if prev, ok := first[k]; ok && prev.ID != row.ID {
			keep, drop := prev, row
			if err := s.d.Store.AddSource(ctx, keep.ID, drop.FileID, drop.VersionID); err != nil {
				return err
			}
			_, err = s.d.Store.Update(ctx, drop.ID, func(p Proposal) (Proposal, error) {
				p.Status = StatusMerged
				return p, nil
			})
			if err != nil {
				return err
			}
			continue
		}
		first[k] = row
	}
	return nil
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
	if strings.TrimSpace(src.Text) != "" {
		rows, err := s.Ingest(ctx, src)
		return ImportResult{Proposals: rows}, err
	}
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
