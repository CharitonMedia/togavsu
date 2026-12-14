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
	// Matter returns the matter status and its responsible attorney.
	Matter func(ctx context.Context, id domain.ID) (status string, responsible domain.ID, err error)
	// Rules is the firm's configured deadline rules. Empty falls through to the store.
	Rules   func(ctx context.Context) ([]Rule, error)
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

// Ingest proposes dates from src. The same event on the same matter is one proposal.
// A later version of that event updates the reviewable source instead of leaving
// approval stuck on the old version.
func (s *Service) Ingest(ctx context.Context, src Source) ([]Proposal, error) {
	if err := s.prepareMatter(ctx, &src); err != nil {
		return s.hold(ctx, src, ResExtract, "the matter could not be read")
	}
	if strings.TrimSpace(src.Text) == "" {
		return s.hold(ctx, src, ResMissing, "The document's text was not available.")
	}
	if src.RefYear == 0 {
		src.RefYear = s.now().Year()
	}
	found := Extract(src.Text, src.RefYear)
	if s.d.Model != nil && src.MatterStatus != "closed" && src.MatterStatus != "unknown" {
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
	want := "missing|" + string(src.FileID) + "|" + string(src.VersionID)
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

func isSetting(kind string) bool {
	return kind == KindHearing || kind == KindAppearance || kind == KindTrial
}

func matchEvents(p Proposal, evs []calendar.Event, source string, loc *time.Location) []calendar.Event {
	if loc == nil {
		loc = time.UTC
	}
	var hits []calendar.Event
	for _, e := range evs {
		if !e.MatterID.IsZero() && e.MatterID != p.MatterID {
			continue
		}
		if e.Kind != "" && e.Kind != calendar.KindCourtDate && e.Kind != calendar.KindDeadline {
			continue
		}
		day := e.Start().In(loc).Format("2006-01-02")
		clock := eventClock(e.Start().In(loc))
		switch p.Kind {
		case KindCancel:
			if day != p.Date {
				continue
			}
			if p.Time != "" && clock != p.Time {
				continue
			}
			if p.Time == "" && !titleAgrees(p.Title, e.Title) {
				continue
			}
		case KindReschedule:
			if day == "" || day == p.Date || !dateAppearsIn(day, source, 0) {
				continue
			}
			if p.Time != "" && clock != "" && clock != p.Time && !titleAgrees(p.Title, e.Title) {
				continue
			}
		default:
			continue
		}
		hits = append(hits, e)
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
	low := strings.ToLower(text)
	var drop []string
	for _, rule := range rules {
		phrase := strings.ToLower(strings.TrimSpace(rule.Phrase))
		if !rule.Active || phrase == "" || rule.OffsetDays == 0 || !strings.Contains(low, phrase) {
			continue
		}
		anchors := uniqueNamed(text, phrase, cands, rule.Anchor)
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
			Kind: KindDeadline, Title: title, Date: due, Excerpt: rule.Phrase,
			Anchor: strconv.Itoa(rule.OffsetDays) + " days after " + anchors[0], Calculated: true,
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

func uniqueNamed(text, phrase string, cands []Candidate, anchor string) []string {
	low := strings.ToLower(text)
	at := indexOfPhrase(low, phrase)
	clause := ""
	if at >= 0 {
		clause = clauseAt(text, at, at+len(phrase))
	}
	var named, all []string
	seen := map[string]bool{}
	for _, c := range cands {
		if c.Date == "" || !anchorMatches(anchor, c.Kind) || seen[c.Date] {
			continue
		}
		seen[c.Date] = true
		all = append(all, c.Date)
		if clause != "" && dateAppearsIn(c.Date, clause, 0) {
			named = append(named, c.Date)
		}
	}
	if len(named) == 1 {
		return named
	}
	if len(named) > 1 {
		return nil
	}
	if len(all) == 1 {
		return all
	}
	return nil
}

func indexOfPhrase(low, phrase string) int {
	return strings.Index(low, phrase)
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
		if s.readable(ctx, p, &row) == nil {
			out = append(out, row)
		}
	}
	return out, nil
}

// Get returns one proposal the caller may read. Sources the caller cannot open are omitted.
func (s *Service) Get(ctx context.Context, p domain.Principal, id domain.ID) (Proposal, error) {
	row, err := s.d.Store.Get(ctx, id)
	if err != nil {
		return Proposal{}, err
	}
	if err := s.readable(ctx, p, &row); err != nil {
		return Proposal{}, err
	}
	return row, nil
}

func (s *Service) allowed(ctx context.Context, p domain.Principal, row Proposal) bool {
	return s.readable(ctx, p, &row) == nil
}

// readable checks the caller against every source the proposal would expose and
// against the proposal's matter. A failed check hides the row. Conflict text from
// an earlier matter is dropped when the file has moved.
func (s *Service) readable(ctx context.Context, p domain.Principal, row *Proposal) error {
	if s.d.CanRead != nil {
		if err := s.d.CanRead(ctx, p, row.FileID); err != nil {
			return domain.NotFound("court calendar proposal")
		}
		var keep []SourceRef
		for _, src := range row.Sources {
			if src.FileID == row.FileID {
				keep = append(keep, src)
				continue
			}
			if err := s.d.CanRead(ctx, p, src.FileID); err != nil {
				continue
			}
			keep = append(keep, src)
		}
		row.Sources = keep
	}
	if s.d.Matter != nil && !row.MatterID.IsZero() {
		if _, _, err := s.d.Matter(ctx, row.MatterID); err != nil {
			return domain.NotFound("court calendar proposal")
		}
	}
	if s.d.Placement != nil && !row.FileID.IsZero() {
		matter, err := s.d.Placement(ctx, row.FileID)
		if err != nil || matter.IsZero() {
			row.Conflict = ""
		} else if !row.MatterID.IsZero() && matter != row.MatterID {
			row.Conflict = ""
		}
	}
	return nil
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
	ctx, finish := calendar.CollectUndo(ctx)
	var stale bool
	row, err := s.d.Store.Update(ctx, id, func(ctx context.Context, cur Proposal) (Proposal, []Decision, error) {
		if err := s.readable(ctx, p, &cur); err != nil {
			return Proposal{}, nil, err
		}
		if cur.Status == StatusAccepted && action == "accept" {
			return cur, nil, nil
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
		applyEdits(&cur, ed)
		cur.Fingerprint = fingerprint(cur)
		var next Proposal
		switch action {
		case "decline":
			cur.Status = StatusDeclined
			cur.DecidedBy, cur.DecidedAt = p.UserID, s.now()
			next = cur
		case "defer":
			if cur.Status == StatusAccepted {
				return Proposal{}, nil, domain.Conflict("this proposal was already accepted")
			}
			cur.Status = StatusDeferred
			cur.DecidedBy, cur.DecidedAt = p.UserID, s.now()
			next = cur
		default:
			var err error
			next, err = s.writeCalendar(ctx, p, cur, ed)
			if err != nil {
				return Proposal{}, nil, err
			}
		}
		return next, []Decision{{At: s.now(), ProposalID: next.ID, Actor: p.UserID, Action: action, Detail: next.Status}}, nil
	})
	if ferr := finish(err); ferr != nil {
		err = ferr
	}
	if err != nil {
		return Proposal{}, err
	}
	if stale {
		return row, domain.Conflict("this document has a newer version; review that one before accepting")
	}
	return row, nil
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
	if s.d.Placement != nil && !p.MatterID.IsZero() {
		matter, err := s.d.Placement(ctx, p.FileID)
		if err != nil || matter.IsZero() || matter != p.MatterID {
			return domain.Conflict("the document is no longer on this matter")
		}
	}
	return nil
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

func (s *Service) writeCalendar(ctx context.Context, p domain.Principal, row Proposal, ed Edits) (Proposal, error) {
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
		who := s.attendee(ctx, p, row)
		title, _ := calendarCopy(row, ed)
		if existing, err := s.d.Cal.ListDeadlines(ctx, p, calendar.DeadlineFilter{MatterID: row.MatterID, From: due, To: due}); err == nil {
			for _, dl := range existing {
				if dl.Title == title && dl.DueOn == due && dl.ResponsibleUserID == who {
					row.ResultDeadlineID = dl.ID
					row.Status = StatusAccepted
					row.DecidedBy, row.DecidedAt = p.UserID, s.now()
					return row, nil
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
		start, end, allDay, err := s.span(row)
		if err != nil {
			return Proposal{}, err
		}
		title, loc := calendarCopy(row, ed)
		patch := calendar.EventPatch{Title: &title, StartsAt: &start, EndsAt: &end, AllDay: &allDay, Location: &loc}
		updated, err := s.d.Cal.UpdateEvent(ctx, p, ev.ID, patch)
		if err != nil {
			return Proposal{}, err
		}
		row.ResultEventID = updated.ID
	default:
		start, end, allDay, err := s.span(row)
		if err != nil {
			return Proposal{}, err
		}
		title, loc := calendarCopy(row, ed)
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

func calendarCopy(row Proposal, ed Edits) (title, location string) {
	if row.AttorneyOnly && !ed.ConfirmCalendarText {
		if row.Kind == KindDeadline {
			return "Deadline", ""
		}
		return "Court date", ""
	}
	return row.Title, row.Location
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
	if row.Kind == KindCancel {
		day := ev.Start().In(s.d.Zone()).Format("2006-01-02")
		if day != row.Date {
			return calendar.Event{}, domain.Invalid("target_event_id", "that event is not the date this notice cancels")
		}
		if row.Time != "" && eventClock(ev.Start().In(s.d.Zone())) != row.Time {
			return calendar.Event{}, domain.Invalid("target_event_id", "that event is not the time this notice cancels")
		}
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
	for _, old := range rows {
		if old.Status == StatusMerged || old.ID == p.ID {
			continue
		}
		switch relateProposal(old, p) {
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
	row, err := s.d.Store.Update(ctx, old.ID, func(_ context.Context, p Proposal) (Proposal, []Decision, error) {
		if !unresolved(p.Status) {
			return p, nil, nil
		}
		if p.Time == "" && incoming.Time != "" {
			p.Time = incoming.Time
			p.Fingerprint = fingerprint(p)
		}
		if src.FileID == p.FileID && !src.VersionID.IsZero() {
			p.VersionID = src.VersionID
			if !src.RenditionID.IsZero() {
				p.RenditionID = src.RenditionID
			}
			if incoming.Excerpt != "" {
				p.Excerpt = incoming.Excerpt
			}
			if incoming.Page != "" {
				p.Page = incoming.Page
			}
		}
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

func relateProposal(old, next Proposal) int {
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
	case KindHearing, KindAppearance, KindTrial, KindCancel, KindReschedule:
		return "setting"
	case KindDeadline:
		return "deadline"
	default:
		return ""
	}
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
			if _, ierr := s.hold(ctx, src, ResMissing, "The document's text was not available."); ierr != nil {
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
			_, _ = s.hold(ctx, Source{FileID: j.FileID, VersionID: j.VersionID, RenditionID: j.RenditionID, MatterID: j.MatterID}, ResExtract, "Date extraction did not finish.")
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
			_, err = s.d.Store.Update(ctx, drop.ID, func(_ context.Context, p Proposal) (Proposal, []Decision, error) {
				p.Status = StatusMerged
				return p, nil, nil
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
