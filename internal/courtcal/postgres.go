package courtcal

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Postgres is the Store on the core pool. Writes join an open audit transaction
// so a Doc Tender publication and its extraction job commit together.
type Postgres struct{ DB *sql.DB }

// NewPostgres returns the store on pool.
func NewPostgres(pool *sql.DB) *Postgres { return &Postgres{DB: pool} }

func (p *Postgres) q(ctx context.Context) audit.Querier { return audit.Conn(ctx, p.DB) }

func bit(b bool) int {
	if b {
		return 1
	}
	return 0
}

// enqueueSQL inserts a job or, when that file version already has one, attaches the
// committed rendition inside the same statement. A unique-violation error would abort
// the publication transaction, so the conflict is handled in SQL.
const enqueueSQL = `INSERT INTO court_calendar_jobs
(id, created_at, updated_at, file_id, version_id, rendition_id, matter_id, status, attempts, next_at)
VALUES ($1,$2,$2,$3,$4,$5,$6,$7,0,$8)
ON CONFLICT (file_id, version_id) DO UPDATE SET
  updated_at = EXCLUDED.updated_at,
  rendition_id = CASE WHEN EXCLUDED.rendition_id <> '' THEN EXCLUDED.rendition_id ELSE court_calendar_jobs.rendition_id END,
  matter_id = CASE WHEN EXCLUDED.matter_id <> '' THEN EXCLUDED.matter_id ELSE court_calendar_jobs.matter_id END,
  status = CASE
    WHEN (EXCLUDED.rendition_id <> '' AND EXCLUDED.rendition_id <> court_calendar_jobs.rendition_id)
      OR (EXCLUDED.matter_id <> '' AND EXCLUDED.matter_id <> court_calendar_jobs.matter_id)
    THEN 'queued'
    ELSE court_calendar_jobs.status END,
  next_at = CASE
    WHEN (EXCLUDED.rendition_id <> '' AND EXCLUDED.rendition_id <> court_calendar_jobs.rendition_id)
      OR (EXCLUDED.matter_id <> '' AND EXCLUDED.matter_id <> court_calendar_jobs.matter_id)
    THEN EXCLUDED.next_at
    ELSE court_calendar_jobs.next_at END,
  last_error = CASE
    WHEN (EXCLUDED.rendition_id <> '' AND EXCLUDED.rendition_id <> court_calendar_jobs.rendition_id)
      OR (EXCLUDED.matter_id <> '' AND EXCLUDED.matter_id <> court_calendar_jobs.matter_id)
    THEN ''
    ELSE court_calendar_jobs.last_error END,
  lease_owner = CASE
    WHEN (EXCLUDED.rendition_id <> '' AND EXCLUDED.rendition_id <> court_calendar_jobs.rendition_id)
      OR (EXCLUDED.matter_id <> '' AND EXCLUDED.matter_id <> court_calendar_jobs.matter_id)
    THEN ''
    ELSE court_calendar_jobs.lease_owner END,
  claim_token = CASE
    WHEN (EXCLUDED.rendition_id <> '' AND EXCLUDED.rendition_id <> court_calendar_jobs.rendition_id)
      OR (EXCLUDED.matter_id <> '' AND EXCLUDED.matter_id <> court_calendar_jobs.matter_id)
    THEN ''
    ELSE court_calendar_jobs.claim_token END,
  lease_until = CASE
    WHEN (EXCLUDED.rendition_id <> '' AND EXCLUDED.rendition_id <> court_calendar_jobs.rendition_id)
      OR (EXCLUDED.matter_id <> '' AND EXCLUDED.matter_id <> court_calendar_jobs.matter_id)
    THEN 0
    ELSE court_calendar_jobs.lease_until END
RETURNING (xmax = 0)`

func (p *Postgres) Enqueue(ctx context.Context, j Job) (bool, error) {
	now := domain.UnixMicroUTC(time.Now().UTC())
	if !j.CreatedAt.IsZero() {
		now = domain.UnixMicroUTC(j.CreatedAt)
	}
	var inserted bool
	err := p.q(ctx).QueryRowContext(ctx, enqueueSQL,
		string(j.ID), now, string(j.FileID), string(j.VersionID), string(j.RenditionID), string(j.MatterID), jobQueued, now).Scan(&inserted)
	return inserted, err
}

func (p *Postgres) Claim(ctx context.Context, owner string, now time.Time, lease time.Duration) (Job, bool, error) {
	at := domain.UnixMicroUTC(now)
	until := domain.UnixMicroUTC(now.Add(lease))
	var id string
	token, err := domain.NewID()
	if err != nil {
		return Job{}, false, err
	}
	err = p.q(ctx).QueryRowContext(ctx, `UPDATE court_calendar_jobs SET status = $1, lease_owner = $2, lease_until = $3, claim_token = $4, updated_at = $5, attempts = attempts + 1
WHERE id = (
  SELECT id FROM court_calendar_jobs
  WHERE next_at <= $5 AND ((status = $6) OR (status = $1 AND lease_until < $5))
  ORDER BY next_at, created_at, id
  LIMIT 1
  FOR UPDATE SKIP LOCKED
) RETURNING id`, jobRunning, owner, until, string(token), at, jobQueued).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, err
	}
	j, err := p.job(ctx, domain.ID(id))
	return j, err == nil, err
}

func (p *Postgres) job(ctx context.Context, id domain.ID) (Job, error) {
	var j Job
	var created, next, lease int64
	var file, version, rendition, matter string
	err := p.q(ctx).QueryRowContext(ctx, `SELECT id, created_at, file_id, version_id, rendition_id, matter_id, status, attempts, next_at, last_error, lease_owner, lease_until, claim_token
FROM court_calendar_jobs WHERE id = $1`, string(id)).Scan(
		&j.ID, &created, &file, &version, &rendition, &matter, &j.Status, &j.Attempts, &next, &j.LastError, &j.LeaseOwner, &lease, &j.ClaimToken)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, domain.NotFound("court calendar job")
	}
	if err != nil {
		return Job{}, err
	}
	j.CreatedAt = domain.FromUnixMicro(created)
	j.FileID, j.VersionID, j.RenditionID, j.MatterID = domain.ID(file), domain.ID(version), domain.ID(rendition), domain.ID(matter)
	j.NextAt = domain.FromUnixMicro(next)
	j.LeaseUntil = domain.FromUnixMicro(lease)
	return j, nil
}

func (p *Postgres) Requeue(ctx context.Context, id domain.ID, owner, token, status, errText string, next time.Time) error {
	at := domain.UnixMicroUTC(time.Now().UTC())
	_, err := p.q(ctx).ExecContext(ctx, `UPDATE court_calendar_jobs SET status = $2, last_error = $3, next_at = $4, updated_at = $5, lease_owner = '', lease_until = 0, claim_token = ''
WHERE id = $1 AND lease_owner = $6 AND claim_token = $7 AND claim_token <> ''`,
		string(id), status, errText, domain.UnixMicroUTC(next), at, owner, token)
	return err
}

func (p *Postgres) Finish(ctx context.Context, id domain.ID, owner, token string) error {
	at := domain.UnixMicroUTC(time.Now().UTC())
	// Only this claim may finish the job. A newer rendition clears the token, and
	// a later claim has its own, so the old worker updates nothing.
	_, err := p.q(ctx).ExecContext(ctx, `UPDATE court_calendar_jobs SET status = $2, last_error = '', updated_at = $3, lease_owner = '', lease_until = 0, claim_token = ''
WHERE id = $1 AND status = $4 AND lease_owner = $5 AND claim_token = $6 AND claim_token <> ''`,
		string(id), jobDone, at, jobRunning, owner, token)
	return err
}

func (p *Postgres) JobByVersion(ctx context.Context, file, version domain.ID) (Job, bool, error) {
	var id string
	err := p.q(ctx).QueryRowContext(ctx, `SELECT id FROM court_calendar_jobs WHERE file_id = $1 AND version_id = $2`, string(file), string(version)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, err
	}
	j, err := p.job(ctx, domain.ID(id))
	return j, err == nil, err
}

func (p *Postgres) Insert(ctx context.Context, prop Proposal) (Proposal, bool, error) {
	now := domain.UnixMicroUTC(prop.CreatedAt)
	if now == 0 {
		now = domain.UnixMicroUTC(time.Now().UTC())
	}
	_, err := p.q(ctx).ExecContext(ctx, `INSERT INTO court_calendar_proposals (
id, created_at, updated_at, file_id, version_id, rendition_id, matter_id, fingerprint, kind, title,
date_on, time_at, end_time, due_on, location, page_label, excerpt, anchor_text, status, resolution, conflict,
attorney_only, calculated, target_event_id, result_event_id, result_deadline_id, decided_by, decided_at, time_file_id,
location_file_id, supersedes_id)
VALUES ($1,$2,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29,$30)`,
		string(prop.ID), now, string(prop.FileID), string(prop.VersionID), string(prop.RenditionID), string(prop.MatterID), prop.Fingerprint,
		prop.Kind, prop.Title, prop.Date, prop.Time, prop.EndTime, prop.DueOn, prop.Location, prop.Page, prop.Excerpt, prop.Anchor,
		prop.Status, prop.Resolution, prop.Conflict, bit(prop.AttorneyOnly), bit(prop.Calculated), string(prop.TargetEventID),
		string(prop.ResultEventID), string(prop.ResultDeadlineID), string(prop.DecidedBy), domain.UnixMicroUTC(prop.DecidedAt), string(prop.TimeFrom),
		string(prop.LocationFrom), string(prop.Supersedes))
	if unique(err) {
		have, err := p.byFingerprint(ctx, prop.Fingerprint)
		return have, false, err
	}
	if err != nil {
		return Proposal{}, false, err
	}
	for _, src := range prop.Sources {
		if err := p.AddSource(ctx, prop.ID, src.FileID, src.VersionID); err != nil {
			return Proposal{}, false, err
		}
	}
	got, err := p.Get(ctx, prop.ID)
	return got, true, err
}

func (p *Postgres) byFingerprint(ctx context.Context, fp string) (Proposal, error) {
	var id string
	err := p.q(ctx).QueryRowContext(ctx, `SELECT id FROM court_calendar_proposals WHERE fingerprint = $1 AND status <> 'merged'`, fp).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Proposal{}, domain.NotFound("court calendar proposal")
	}
	if err != nil {
		return Proposal{}, err
	}
	return p.Get(ctx, domain.ID(id))
}

func (p *Postgres) AddSource(ctx context.Context, id, file, version domain.ID) error {
	if _, err := p.q(ctx).ExecContext(ctx, `DELETE FROM court_calendar_sources WHERE proposal_id = $1 AND file_id = $2 AND version_id <> $3`,
		string(id), string(file), string(version)); err != nil {
		return err
	}
	_, err := p.q(ctx).ExecContext(ctx, `INSERT INTO court_calendar_sources (proposal_id, file_id, version_id) VALUES ($1,$2,$3)
ON CONFLICT DO NOTHING`, string(id), string(file), string(version))
	return err
}

func (p *Postgres) Get(ctx context.Context, id domain.ID) (Proposal, error) {
	prop, err := p.scanOne(ctx, `SELECT `+propCols+` FROM court_calendar_proposals WHERE id = $1`, string(id))
	if err != nil {
		return Proposal{}, err
	}
	prop.Sources, err = p.sources(ctx, id)
	return prop, err
}

func (p *Postgres) sources(ctx context.Context, id domain.ID) ([]SourceRef, error) {
	rows, err := p.q(ctx).QueryContext(ctx, `SELECT file_id, version_id FROM court_calendar_sources WHERE proposal_id = $1 ORDER BY file_id`, string(id))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SourceRef
	for rows.Next() {
		var f, v string
		if err := rows.Scan(&f, &v); err != nil {
			return nil, err
		}
		out = append(out, SourceRef{FileID: domain.ID(f), VersionID: domain.ID(v)})
	}
	return out, rows.Err()
}

const propCols = `id, created_at, updated_at, file_id, version_id, rendition_id, matter_id, fingerprint, kind, title,
date_on, time_at, end_time, due_on, location, page_label, excerpt, anchor_text, status, resolution, conflict,
attorney_only, calculated, target_event_id, result_event_id, result_deadline_id, decided_by, decided_at, time_file_id,
location_file_id, supersedes_id`

func (p *Postgres) scanOne(ctx context.Context, query string, args ...any) (Proposal, error) {
	rows, err := p.q(ctx).QueryContext(ctx, query, args...)
	if err != nil {
		return Proposal{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return Proposal{}, err
		}
		return Proposal{}, domain.NotFound("court calendar proposal")
	}
	return scanProp(rows)
}

type scanner interface{ Scan(...any) error }

func scanProp(rows scanner) (Proposal, error) {
	var prop Proposal
	var created, updated, decided int64
	var file, version, rendition, matter, target, resultE, resultD, decidedBy, timeFrom, placeFrom, supersedes string
	var attorney, calculated int
	err := rows.Scan(&prop.ID, &created, &updated, &file, &version, &rendition, &matter, &prop.Fingerprint, &prop.Kind, &prop.Title,
		&prop.Date, &prop.Time, &prop.EndTime, &prop.DueOn, &prop.Location, &prop.Page, &prop.Excerpt, &prop.Anchor, &prop.Status, &prop.Resolution,
		&prop.Conflict, &attorney, &calculated, &target, &resultE, &resultD, &decidedBy, &decided, &timeFrom,
		&placeFrom, &supersedes)
	if err != nil {
		return Proposal{}, err
	}
	prop.CreatedAt = domain.FromUnixMicro(created)
	prop.UpdatedAt = domain.FromUnixMicro(updated)
	prop.DecidedAt = domain.FromUnixMicro(decided)
	prop.FileID, prop.VersionID, prop.RenditionID, prop.MatterID = domain.ID(file), domain.ID(version), domain.ID(rendition), domain.ID(matter)
	prop.TimeFrom = domain.ID(timeFrom)
	prop.LocationFrom, prop.Supersedes = domain.ID(placeFrom), domain.ID(supersedes)
	prop.TargetEventID, prop.ResultEventID, prop.ResultDeadlineID, prop.DecidedBy = domain.ID(target), domain.ID(resultE), domain.ID(resultD), domain.ID(decidedBy)
	prop.AttorneyOnly, prop.Calculated = attorney == 1, calculated == 1
	return prop, nil
}

func (p *Postgres) List(ctx context.Context, f ListFilter) ([]Proposal, error) {
	q := `SELECT ` + propCols + ` FROM court_calendar_proposals WHERE status <> 'merged'`
	var args []any
	if f.Unresolved {
		q += ` AND status IN ('pending', 'deferred', 'needs_resolution')`
	}
	if !f.FileID.IsZero() {
		args = append(args, string(f.FileID))
		q += ` AND (file_id = $` + itoa(len(args)) + ` OR id IN (SELECT proposal_id FROM court_calendar_sources WHERE file_id = $` + itoa(len(args)) + `))`
	}
	if !f.MatterID.IsZero() {
		args = append(args, string(f.MatterID))
		q += ` AND matter_id = $` + itoa(len(args))
	}
	q += ` ORDER BY created_at, id`
	rows, err := p.q(ctx).QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Proposal
	for rows.Next() {
		prop, err := scanProp(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, prop)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	// Source reads may use the same transaction connection as the proposal query.
	for i := range out {
		out[i].Sources, err = p.sources(ctx, out[i].ID)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func itoa(n int) string {
	if n < 10 {
		return string(rune('0' + n))
	}
	return itoa(n/10) + string(rune('0'+n%10))
}

func (p *Postgres) ByFile(ctx context.Context, file domain.ID) ([]Proposal, error) {
	return p.List(ctx, ListFilter{FileID: file})
}

func (p *Postgres) Update(ctx context.Context, id domain.ID, fn func(context.Context, Proposal) (Proposal, []Decision, error)) (Proposal, error) {
	var out Proposal
	err := audit.WithTx(ctx, p.DB, func(ctx context.Context) error {
		var locked string
		err := p.q(ctx).QueryRowContext(ctx, `SELECT id FROM court_calendar_proposals WHERE id = $1 FOR UPDATE`, string(id)).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NotFound("court calendar proposal")
		}
		if err != nil {
			return err
		}
		cur, err := p.Get(ctx, id)
		if err != nil {
			return err
		}
		next, decisions, err := fn(ctx, cur)
		if err != nil {
			return err
		}
		now := domain.UnixMicroUTC(time.Now().UTC())
		_, err = p.q(ctx).ExecContext(ctx, `UPDATE court_calendar_proposals SET updated_at=$2, matter_id=$3, fingerprint=$4, kind=$5, title=$6,
date_on=$7, time_at=$8, end_time=$9, due_on=$10, location=$11, page_label=$12, excerpt=$13, anchor_text=$14, status=$15, resolution=$16,
conflict=$17, attorney_only=$18, calculated=$19, target_event_id=$20, result_event_id=$21, result_deadline_id=$22, decided_by=$23, decided_at=$24,
version_id=$25, rendition_id=$26, time_file_id=$27, location_file_id=$28, supersedes_id=$29
WHERE id=$1`, string(id), now, string(next.MatterID), next.Fingerprint, next.Kind, next.Title, next.Date, next.Time, next.EndTime, next.DueOn,
			next.Location, next.Page, next.Excerpt, next.Anchor, next.Status, next.Resolution, next.Conflict, bit(next.AttorneyOnly), bit(next.Calculated),
			string(next.TargetEventID), string(next.ResultEventID), string(next.ResultDeadlineID), string(next.DecidedBy), domain.UnixMicroUTC(next.DecidedAt),
			string(next.VersionID), string(next.RenditionID), string(next.TimeFrom),
			string(next.LocationFrom), string(next.Supersedes))
		if err != nil {
			return err
		}
		for _, d := range decisions {
			if d.ID.IsZero() {
				d.ID, err = domain.NewID()
				if err != nil {
					return err
				}
			}
			at := domain.UnixMicroUTC(d.At)
			if at == 0 {
				at = now
			}
			if _, err = p.q(ctx).ExecContext(ctx, `INSERT INTO court_calendar_decisions (id, created_at, proposal_id, actor_id, action, detail) VALUES ($1,$2,$3,$4,$5,$6)`,
				string(d.ID), at, string(d.ProposalID), string(d.Actor), d.Action, d.Detail); err != nil {
				return err
			}
		}
		out, err = p.Get(ctx, id)
		return err
	})
	return out, err
}

func (p *Postgres) AddDecision(ctx context.Context, d Decision) error {
	if d.ID.IsZero() {
		id, err := domain.NewID()
		if err != nil {
			return err
		}
		d.ID = id
	}
	at := domain.UnixMicroUTC(d.At)
	if at == 0 {
		at = domain.UnixMicroUTC(time.Now().UTC())
	}
	_, err := p.q(ctx).ExecContext(ctx, `INSERT INTO court_calendar_decisions (id, created_at, proposal_id, actor_id, action, detail) VALUES ($1,$2,$3,$4,$5,$6)`,
		string(d.ID), at, string(d.ProposalID), string(d.Actor), d.Action, d.Detail)
	return err
}

func (p *Postgres) Decisions(ctx context.Context, id domain.ID) ([]Decision, error) {
	rows, err := p.q(ctx).QueryContext(ctx, `SELECT id, created_at, proposal_id, actor_id, action, detail FROM court_calendar_decisions WHERE proposal_id = $1 ORDER BY created_at, id`, string(id))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Decision
	for rows.Next() {
		var d Decision
		var at int64
		var prop, actor string
		if err := rows.Scan(&d.ID, &at, &prop, &actor, &d.Action, &d.Detail); err != nil {
			return nil, err
		}
		d.At = domain.FromUnixMicro(at)
		d.ProposalID, d.Actor = domain.ID(prop), domain.ID(actor)
		out = append(out, d)
	}
	return out, rows.Err()
}

func (p *Postgres) Rules(ctx context.Context) ([]Rule, error) {
	rows, err := p.q(ctx).QueryContext(ctx, `SELECT id, phrase, anchor, offset_days, title, active FROM court_calendar_rules WHERE active = 1 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Rule
	for rows.Next() {
		var r Rule
		var active int
		if err := rows.Scan(&r.ID, &r.Phrase, &r.Anchor, &r.OffsetDays, &r.Title, &active); err != nil {
			return nil, err
		}
		r.Active = active == 1
		out = append(out, r)
	}
	return out, rows.Err()
}

func (p *Postgres) PutRule(ctx context.Context, r Rule) error {
	_, err := p.q(ctx).ExecContext(ctx, `INSERT INTO court_calendar_rules (id, phrase, anchor, offset_days, title, active) VALUES ($1,$2,$3,$4,$5,$6)
ON CONFLICT (id) DO UPDATE SET phrase = $2, anchor = $3, offset_days = $4, title = $5, active = $6`,
		string(r.ID), r.Phrase, r.Anchor, r.OffsetDays, r.Title, bit(r.Active))
	return err
}

func (p *Postgres) Combine(ctx context.Context, keep, drop domain.ID, fn func(context.Context, Proposal) (Proposal, error)) (Proposal, bool, error) {
	var out Proposal
	var merged bool
	err := audit.WithTx(ctx, p.DB, func(ctx context.Context) error {
		first, second := keep, drop
		if string(second) < string(first) {
			first, second = second, first
		}
		for _, id := range []domain.ID{first, second} {
			var locked string
			err := p.q(ctx).QueryRowContext(ctx, `SELECT id FROM court_calendar_proposals WHERE id = $1 FOR UPDATE`, string(id)).Scan(&locked)
			if err != nil {
				return err
			}
		}
		winner, err := p.Get(ctx, keep)
		if err != nil {
			return err
		}
		loser, err := p.Get(ctx, drop)
		if err != nil {
			return err
		}
		if !unresolved(winner.Status) || !unresolved(loser.Status) {
			out = winner
			return nil
		}
		now := domain.UnixMicroUTC(time.Now().UTC())
		if _, err = p.q(ctx).ExecContext(ctx, `UPDATE court_calendar_proposals SET status = $2, fingerprint = $3, updated_at = $4 WHERE id = $1`,
			string(drop), StatusMerged, "merged|"+string(drop), now); err != nil {
			return err
		}
		next, err := fn(ctx, winner)
		if err != nil {
			return err
		}
		_, err = p.q(ctx).ExecContext(ctx, `UPDATE court_calendar_proposals SET updated_at=$2, matter_id=$3, fingerprint=$4, kind=$5, title=$6,
date_on=$7, time_at=$8, end_time=$9, due_on=$10, location=$11, page_label=$12, excerpt=$13, anchor_text=$14, status=$15, resolution=$16,
conflict=$17, attorney_only=$18, calculated=$19, target_event_id=$20, result_event_id=$21, result_deadline_id=$22, decided_by=$23, decided_at=$24,
version_id=$25, rendition_id=$26, time_file_id=$27, location_file_id=$28, supersedes_id=$29
WHERE id=$1`, string(keep), now, string(next.MatterID), next.Fingerprint, next.Kind, next.Title, next.Date, next.Time, next.EndTime, next.DueOn,
			next.Location, next.Page, next.Excerpt, next.Anchor, next.Status, next.Resolution, next.Conflict, bit(next.AttorneyOnly), bit(next.Calculated),
			string(next.TargetEventID), string(next.ResultEventID), string(next.ResultDeadlineID), string(next.DecidedBy), domain.UnixMicroUTC(next.DecidedAt),
			string(next.VersionID), string(next.RenditionID), string(next.TimeFrom),
			string(next.LocationFrom), string(next.Supersedes))
		if err != nil {
			return err
		}
		out, err = p.Get(ctx, keep)
		merged = err == nil
		return err
	})
	return out, merged, err
}

func (p *Postgres) Lock(ctx context.Context, ids []domain.ID, fn func(context.Context) error) error {
	return audit.WithTx(ctx, p.DB, func(ctx context.Context) error {
		sorted := append([]domain.ID(nil), ids...)
		sort.Slice(sorted, func(i, j int) bool { return string(sorted[i]) < string(sorted[j]) })
		seen := map[domain.ID]bool{}
		for _, id := range sorted {
			if id.IsZero() || seen[id] {
				continue
			}
			seen[id] = true
			var locked string
			err := p.q(ctx).QueryRowContext(ctx, `SELECT id FROM court_calendar_proposals WHERE id = $1 FOR UPDATE`, string(id)).Scan(&locked)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
		}
		return fn(ctx)
	})
}

func (p *Postgres) Link(ctx context.Context, a, b domain.ID) error {
	x, y := orderedFiles(a, b)
	if x == "" || x == y {
		return nil
	}
	_, err := p.q(ctx).ExecContext(ctx, `INSERT INTO court_calendar_links (file_a, file_b, created_at) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`,
		x, y, domain.UnixMicroUTC(time.Now().UTC()))
	return err
}

func (p *Postgres) Linked(ctx context.Context, file domain.ID) ([]domain.ID, error) {
	rows, err := p.q(ctx).QueryContext(ctx, `SELECT file_b FROM court_calendar_links WHERE file_a = $1 UNION SELECT file_a FROM court_calendar_links WHERE file_b = $1`, string(file))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.ID
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, domain.ID(id))
	}
	return out, rows.Err()
}

func orderedFiles(a, b domain.ID) (string, string) {
	x, y := string(a), string(b)
	if x > y {
		x, y = y, x
	}
	return x, y
}

func unique(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}
