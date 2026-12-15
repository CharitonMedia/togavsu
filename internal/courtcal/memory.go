package courtcal

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

type memoryHold struct{}

func (m *Memory) enter(ctx context.Context) func() {
	if ctx != nil && ctx.Value(memoryHold{}) == m {
		return func() {}
	}
	m.mu.Lock()
	return m.mu.Unlock
}

func cloneProps(in []Proposal) []Proposal {
	out := make([]Proposal, len(in))
	for i := range in {
		out[i] = in[i]
		out[i].Sources = append([]SourceRef(nil), in[i].Sources...)
	}
	return out
}

// Memory is the Store used in tests. One lock is held for the whole Update call,
// including the calendar write the service makes there, so two approvals of the
// same proposal cannot both create an event.
type Memory struct {
	mu        sync.Mutex
	jobs      []Job
	props     []Proposal
	decisions []Decision
	rules     []Rule
	links     map[string]bool
	seq       uint64
}

// NewMemory returns an empty store.
func NewMemory() *Memory { return &Memory{links: map[string]bool{}} }

func (m *Memory) nextID() domain.ID {
	m.seq++
	id, err := domain.ComposeV7(1_767_000_000_000, 7, m.seq+400)
	if err != nil {
		panic(err)
	}
	return id
}

func (m *Memory) Enqueue(ctx context.Context, j Job) (bool, error) {
	defer m.enter(ctx)()
	now := time.Now().UTC()
	for i := range m.jobs {
		if m.jobs[i].FileID == j.FileID && m.jobs[i].VersionID == j.VersionID {
			adoptJob(&m.jobs[i], j, now)
			return false, nil
		}
	}
	if j.ID.IsZero() {
		j.ID = m.nextID()
	}
	if j.Status == "" {
		j.Status = jobQueued
	}
	m.jobs = append(m.jobs, j)
	return true, nil
}

// adoptJob keeps the same rule as the Postgres upsert: a new rendition or matter
// puts a running, done, or failed job back on the queue so Finish cannot skip it.
func adoptJob(have *Job, in Job, now time.Time) {
	rendition := !in.RenditionID.IsZero() && in.RenditionID != have.RenditionID
	matter := !in.MatterID.IsZero() && in.MatterID != have.MatterID
	if rendition {
		have.RenditionID = in.RenditionID
	}
	if matter {
		have.MatterID = in.MatterID
	}
	if !rendition && !matter {
		return
	}
	have.Status = jobQueued
	have.NextAt = now
	have.LastError = ""
	have.LeaseOwner = ""
	have.LeaseUntil = time.Time{}
	have.ClaimToken = ""
}

func (m *Memory) Claim(ctx context.Context, owner string, now time.Time, lease time.Duration) (Job, bool, error) {
	defer m.enter(ctx)()
	for i := range m.jobs {
		j := &m.jobs[i]
		due := !j.NextAt.After(now)
		queued := j.Status == jobQueued
		expired := j.Status == jobRunning && !j.LeaseUntil.After(now)
		if due && (queued || expired) {
			j.Status = jobRunning
			j.Attempts++
			j.LeaseOwner = owner
			j.LeaseUntil = now.Add(lease)
			j.ClaimToken = string(m.nextID())
			return *j, true, nil
		}
	}
	return Job{}, false, nil
}

func (m *Memory) holds(j Job, owner, token string) bool {
	return j.LeaseOwner == owner && owner != "" && j.ClaimToken == token && token != ""
}

func (m *Memory) Requeue(ctx context.Context, id domain.ID, owner, token, status, errText string, next time.Time) error {
	defer m.enter(ctx)()
	for i := range m.jobs {
		if m.jobs[i].ID != id {
			continue
		}
		if !m.holds(m.jobs[i], owner, token) {
			return nil
		}
		m.jobs[i].Status = status
		m.jobs[i].LastError = errText
		m.jobs[i].NextAt = next
		m.jobs[i].LeaseOwner = ""
		m.jobs[i].LeaseUntil = time.Time{}
		m.jobs[i].ClaimToken = ""
		return nil
	}
	return domain.NotFound("court calendar job")
}

func (m *Memory) Finish(ctx context.Context, id domain.ID, owner, token string) error {
	defer m.enter(ctx)()
	for i := range m.jobs {
		if m.jobs[i].ID != id {
			continue
		}
		if m.jobs[i].Status != jobRunning || !m.holds(m.jobs[i], owner, token) {
			return nil
		}
		m.jobs[i].Status = jobDone
		m.jobs[i].LeaseOwner = ""
		m.jobs[i].LeaseUntil = time.Time{}
		m.jobs[i].ClaimToken = ""
		return nil
	}
	return domain.NotFound("court calendar job")
}

func (m *Memory) JobByVersion(ctx context.Context, file, version domain.ID) (Job, bool, error) {
	defer m.enter(ctx)()
	for _, j := range m.jobs {
		if j.FileID == file && j.VersionID == version {
			return j, true, nil
		}
	}
	return Job{}, false, nil
}

func (m *Memory) Insert(ctx context.Context, p Proposal) (Proposal, bool, error) {
	defer m.enter(ctx)()
	for i := range m.props {
		if m.props[i].Status == StatusMerged {
			continue
		}
		if m.props[i].Fingerprint == p.Fingerprint {
			return m.props[i], false, nil
		}
	}
	if p.ID.IsZero() {
		p.ID = m.nextID()
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	p.UpdatedAt = p.CreatedAt
	m.props = append(m.props, p)
	return p, true, nil
}

func (m *Memory) AddSource(ctx context.Context, id, file, version domain.ID) error {
	defer m.enter(ctx)()
	for i := range m.props {
		if m.props[i].ID != id {
			continue
		}
		var kept []SourceRef
		for _, s := range m.props[i].Sources {
			if s.FileID == file {
				continue
			}
			kept = append(kept, s)
		}
		m.props[i].Sources = append(kept, SourceRef{FileID: file, VersionID: version})
		return nil
	}
	return domain.NotFound("court calendar proposal")
}

func (m *Memory) Get(ctx context.Context, id domain.ID) (Proposal, error) {
	defer m.enter(ctx)()
	for _, p := range m.props {
		if p.ID == id {
			return p, nil
		}
	}
	return Proposal{}, domain.NotFound("court calendar proposal")
}

func (m *Memory) List(ctx context.Context, f ListFilter) ([]Proposal, error) {
	defer m.enter(ctx)()
	var out []Proposal
	for _, p := range m.props {
		if p.Status == StatusMerged {
			continue
		}
		if f.Unresolved && !unresolved(p.Status) {
			continue
		}
		if !f.FileID.IsZero() && p.FileID != f.FileID && !sourceHas(p, f.FileID) {
			continue
		}
		if !f.MatterID.IsZero() && p.MatterID != f.MatterID {
			continue
		}
		out = append(out, p)
	}
	return out, nil
}

func sourceHas(p Proposal, file domain.ID) bool {
	if p.FileID == file {
		return true
	}
	for _, s := range p.Sources {
		if s.FileID == file {
			return true
		}
	}
	return false
}

func (m *Memory) ByFile(ctx context.Context, file domain.ID) ([]Proposal, error) {
	return m.List(ctx, ListFilter{FileID: file})
}

func (m *Memory) Update(ctx context.Context, id domain.ID, fn func(context.Context, Proposal) (Proposal, []Decision, error)) (Proposal, error) {
	defer m.enter(ctx)()
	for i := range m.props {
		if m.props[i].ID != id {
			continue
		}
		next, decisions, err := fn(ctx, m.props[i])
		if err != nil {
			return Proposal{}, err
		}
		next.UpdatedAt = time.Now().UTC()
		m.props[i] = next
		for _, d := range decisions {
			if d.ID.IsZero() {
				d.ID = m.nextID()
			}
			m.decisions = append(m.decisions, d)
		}
		return next, nil
	}
	return Proposal{}, domain.NotFound("court calendar proposal")
}

func (m *Memory) AddDecision(ctx context.Context, d Decision) error {
	defer m.enter(ctx)()
	if d.ID.IsZero() {
		d.ID = m.nextID()
	}
	m.decisions = append(m.decisions, d)
	return nil
}

func (m *Memory) Decisions(ctx context.Context, id domain.ID) ([]Decision, error) {
	defer m.enter(ctx)()
	var out []Decision
	for _, d := range m.decisions {
		if d.ProposalID == id {
			out = append(out, d)
		}
	}
	return out, nil
}

func (m *Memory) Rules(ctx context.Context) ([]Rule, error) {
	defer m.enter(ctx)()
	out := append([]Rule{}, m.rules...)
	return out, nil
}

func (m *Memory) PutRule(ctx context.Context, r Rule) error {
	defer m.enter(ctx)()
	if r.ID.IsZero() {
		r.ID = m.nextID()
	}
	for i := range m.rules {
		if m.rules[i].ID == r.ID {
			m.rules[i] = r
			return nil
		}
	}
	m.rules = append(m.rules, r)
	return nil
}

func (m *Memory) Combine(ctx context.Context, keep, drop domain.ID, fn func(context.Context, Proposal) (Proposal, error)) (Proposal, bool, error) {
	defer m.enter(ctx)()
	ki, di := -1, -1
	for i := range m.props {
		switch m.props[i].ID {
		case keep:
			ki = i
		case drop:
			di = i
		}
	}
	if ki < 0 || di < 0 {
		return Proposal{}, false, domain.NotFound("court calendar proposal")
	}
	if !unresolved(m.props[ki].Status) || !unresolved(m.props[di].Status) {
		return m.props[ki], false, nil
	}
	wasStatus := m.props[di].Status
	wasPrint := m.props[di].Fingerprint
	// The loser leaves the open unique index before the winner takes its fingerprint.
	m.props[di].Status = StatusMerged
	m.props[di].Fingerprint = "merged|" + string(drop)
	next, err := fn(ctx, m.props[ki])
	if err != nil {
		m.props[di].Status = wasStatus
		m.props[di].Fingerprint = wasPrint
		return Proposal{}, false, err
	}
	for i := range m.props {
		if i == ki || m.props[i].Status == StatusMerged {
			continue
		}
		if next.Fingerprint != "" && m.props[i].Fingerprint == next.Fingerprint {
			m.props[di].Status = wasStatus
			m.props[di].Fingerprint = wasPrint
			return Proposal{}, false, domain.Conflict("that court date is already proposed")
		}
	}
	next.UpdatedAt = time.Now().UTC()
	m.props[ki] = next
	return next, true, nil
}

func (m *Memory) Link(ctx context.Context, a, b domain.ID) error {
	defer m.enter(ctx)()
	x, y := orderedFiles(a, b)
	if x == "" || x == y {
		return nil
	}
	if m.links == nil {
		m.links = map[string]bool{}
	}
	m.links[x+"\n"+y] = true
	return nil
}

func (m *Memory) Linked(ctx context.Context, file domain.ID) ([]domain.ID, error) {
	defer m.enter(ctx)()
	var out []domain.ID
	for key := range m.links {
		x, y, ok := strings.Cut(key, "\n")
		if !ok {
			continue
		}
		switch string(file) {
		case x:
			out = append(out, domain.ID(y))
		case y:
			out = append(out, domain.ID(x))
		}
	}
	return out, nil
}

func (m *Memory) Lock(ctx context.Context, _ []domain.ID, fn func(context.Context) error) error {
	if ctx != nil && ctx.Value(memoryHold{}) == m {
		return fn(ctx)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	ctx = context.WithValue(ctx, memoryHold{}, m)
	props := cloneProps(m.props)
	decisions := append([]Decision(nil), m.decisions...)
	links := map[string]bool{}
	for k, v := range m.links {
		links[k] = v
	}
	err := fn(ctx)
	if err != nil {
		m.props = props
		m.decisions = decisions
		m.links = links
	}
	return err
}

// ExpireLease marks a running job's lease as already over, so another worker can claim it.
func (m *Memory) ExpireLease(id domain.ID) {
	defer m.enter(context.Background())()
	for i := range m.jobs {
		if m.jobs[i].ID == id {
			m.jobs[i].LeaseUntil = time.Unix(0, 0).UTC()
		}
	}
}
