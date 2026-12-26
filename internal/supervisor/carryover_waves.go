package supervisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/fieldkey"
	"github.com/CharitonMedia/togavsu/internal/ledgerseal"
)

// A module's records are written in a session signed in as that module, never as the
// core's role or the admin: module code (a trigger, a domain check, a default, a cast)
// that leaves the role it runs as with RESET ROLE then reaches only the module's
// rights. The core's tables are written in a session signed in as the core's role, as
// before. A job that writes module records runs one session per owner, and the sessions
// commit together with PostgreSQL's two phase commit: each prepares its transaction, the
// job records that every one did, and only then commits them all. Records that point
// across owners go in steps (waves), parents first for records added and children first
// for records deleted, and each step is prepared and committed by itself.

// ErrCarryRestartNeeded is a job that writes module records on a database whose
// max_prepared_transactions is lower than the sessions it needs at once. PostgreSQL reads
// that setting only when it starts, from the install's compose.yaml, so an install on
// older files needs the new files and not only a restart.
var ErrCarryRestartNeeded = errors.New("The database is missing a setting Togavsu uses to bring back module records safely. Restarting Togavsu does not add it on an install with older files. Replace compose.yaml and the deploy files with the ones from the new release, following Upgrade an older install in docs/release/INSTALL.md, then bring these back again.")

// The phases of a step (CarryWrite.Phase).
const (
	// CarryPhasePreparing is a step whose sessions are writing and preparing. Nothing of
	// it is committed, and recovery rolls back whatever of it was prepared.
	CarryPhasePreparing = "preparing"
	// CarryPhaseCommitting is a step whose sessions all prepared: it is committed, and
	// recovery commits whatever of it is still prepared.
	CarryPhaseCommitting = "committing"
	// carryPhaseCommitted is a step the database committed; the job moves its items to
	// Written and clears Write.
	carryPhaseCommitted = "committed"
)

// carryOwner is a module role a write signs in as: its password as core.modules keeps
// it sealed, a schema it owns, where its session makes its work tables, and whether it
// can log in now.
type carryOwner struct {
	Sealed string `json:"sealed"`
	Schema string `json:"schema"`
	Login  bool   `json:"login"`
}

// carryOwners says which session reads and writes each table: the core's (core is the
// core's role, App or the admin's role when App is ""; a sealed ledger table goes
// with it, written as App) or a module's, by the module role that owns the table.
type carryOwners struct {
	core    string
	modules map[string]carryOwner
}

// reader is the session that reads r: the module's role for a module's table, else ""
// (the core's session, as before).
func (o carryOwners) reader(r carryRel) string {
	if r.Owner != o.core && r.Owner != ledgerseal.Owner {
		if _, ok := o.modules[r.Owner]; ok {
			return r.Owner
		}
	}
	return ""
}

// writer is the session that writes r. A table that belongs to neither the core's role
// nor a module's (one a superuser or an unknown role owns) is refused: Togavsu writes
// it as no one.
func (o carryOwners) writer(r carryRel) (string, error) {
	if r.Owner == o.core || r.Owner == ledgerseal.Owner {
		return "", nil
	}
	if _, ok := o.modules[r.Owner]; ok {
		return r.Owner, nil
	}
	return "", fmt.Errorf("carry-over apply: table %s belongs to the database role %s, which is neither the core's role nor a module's, so Togavsu doesn't write it: %w", r.full(), r.Owner, ErrBadRequest)
}

// coreRole is the core's role: App, or the admin's role me when the core logs in as the
// admin.
func (p PsqlCarry) coreRole(me string) string {
	if p.App != "" {
		return p.App
	}
	return me
}

// carryModulesSQL reads, for each module in core.modules that still has a database
// password, its role's sealed password, the first schema the role owns and whether it
// can log in now. A database without core.modules has no modules.
const carryModulesSQL = `SELECT to_regclass('core.modules') IS NOT NULL AS carry_has \gset
\if :carry_has
SELECT coalesce(json_object_agg(r.rolname, json_build_object('sealed', m.db_password, 'login', r.rolcanlogin,
  'schema', (SELECT n.nspname FROM pg_catalog.pg_namespace n WHERE n.nspowner = r.oid ORDER BY n.nspname LIMIT 1))), '{}')
  FROM core.modules m JOIN pg_catalog.pg_roles r ON r.rolname = m.db_role
  WHERE m.db_role <> '' AND m.db_password <> '';
\else
SELECT '{}';
\endif
`

// owners reads the module roles when one of tables belongs to a role other than the
// core's; otherwise it reads nothing.
func (p PsqlCarry) owners(ctx context.Context, me string, tables []carryRel) (carryOwners, error) {
	o := carryOwners{core: p.coreRole(me), modules: map[string]carryOwner{}}
	need := false
	for _, r := range tables {
		if r.Owner != o.core && r.Owner != ledgerseal.Owner {
			need = true
		}
	}
	if !need {
		return o, nil
	}
	out, stderr, err := p.run(ctx, carrySession+carryModulesSQL)
	if err != nil {
		return o, fmt.Errorf("carry-over modules: psql: %w: %s", err, carryPsqlError(stderr))
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &o.modules); err != nil {
		return o, fmt.Errorf("carry-over modules: %w", err)
	}
	return o, nil
}

// carryItemRels are the tables items name, and the tables that point at a table one of
// them deletes from, which a delete's check reads.
func carryItemRels(rels map[string]carryRel, items []CarryItem) []carryRel {
	seen := map[string]bool{}
	var out []carryRel
	add := func(r carryRel) {
		if !seen[r.full()] {
			seen[r.full()] = true
			out = append(out, r)
		}
	}
	for _, it := range items {
		r, ok := rels[it.Table]
		if !ok {
			continue
		}
		add(r)
		if it.Op == CarryDeleted {
			for _, rc := range carryRefChildren(rels, r) {
				add(rc.child)
			}
		}
	}
	return out
}

// carryHooks is what a running job lends the database side through the context: locked
// is the logins it turned off (a module session turns its role's login on just long
// enough to sign in), next the number of the first step this write records, and save
// records a step (nil clears it; a committed step moves its items to the job's Written).
type carryHooks struct {
	locked []string
	next   int
	save   func(*CarryWrite) error
}

type carryHooksKey struct{}

// carryWithHooks lends h to the database calls made with the returned context.
func carryWithHooks(ctx context.Context, h carryHooks) context.Context {
	return context.WithValue(ctx, carryHooksKey{}, h)
}

// carryHooksOf is the hooks of ctx: none locked, steps from 1, nothing saved, when the
// caller lent none.
func carryHooksOf(ctx context.Context) carryHooks {
	h, _ := ctx.Value(carryHooksKey{}).(carryHooks)
	if h.next < 1 {
		h.next = 1
	}
	if h.save == nil {
		h.save = func(*CarryWrite) error { return nil }
	}
	return h
}

// carryUnit is the work of one owner on one table in one phase (adds and changes, or
// deletes) of a write in steps, and the step it goes in.
type carryUnit struct {
	group string
	table string
	del   bool
	items []CarryItem
}

// carryWave is one step of a write: by owner ("" the core's session), the items its
// session writes and the reference checks it runs for deletes another session makes.
type carryWave struct {
	items   map[string][]CarryItem
	foreign map[string][]carryForeignCheck
}

// groups are the sessions of the step: module roles by name, then the core's session,
// which every step has, since it records the step.
func (w carryWave) groups() []string {
	var out []string
	for g := range w.items {
		if g != "" {
			out = append(out, g)
		}
	}
	for g := range w.foreign {
		if g != "" && !slices.Contains(out, g) {
			out = append(out, g)
		}
	}
	sort.Strings(out)
	return append(out, "")
}

// carryEdge says step(to) >= step(from) + gap.
type carryEdge struct{ from, to, gap int }

// carryLevels gives each of n units the least step every edge allows, or false when the
// edges ask for a step after itself (records of two owners that point at each other).
func carryLevels(n int, edges []carryEdge) ([]int, bool) {
	lv := make([]int, n)
	for round := 0; ; round++ {
		changed := false
		for _, e := range edges {
			if lv[e.to] < lv[e.from]+e.gap {
				lv[e.to] = lv[e.from] + e.gap
				changed = true
			}
		}
		if !changed {
			return lv, true
		}
		if round > n {
			return nil, false
		}
	}
}

// carryPoints reports whether child has a foreign key to parent.
func carryPoints(child carryRel, parent string) bool {
	for _, ref := range child.Refs {
		if ref.Schema+"."+ref.Name == parent {
			return true
		}
	}
	return false
}

// carryPlanWaves splits a write into steps by owner. It returns staged false, and no
// steps, when every item belongs to the core's session and every table a delete's check
// reads does too: such a job keeps its one session. Otherwise:
//
//   - adds and changes go first, deletes after, never in one step;
//   - a table that points at a table another owner adds to goes in a later step than it,
//     and one of the same owner in the same step or later (the session orders them);
//   - a table another owner deletes from goes in a later step than the tables of other
//     owners that point at it, children first;
//   - two owners' deletes that a lock of one would hold up in the other (a table that
//     points at both, locked by its owner's session) go in different steps.
//
// So no session of a step ever waits for a lock another session of the same step holds,
// which, once that session prepared, it would hold until the step commits. A delete's
// check of a table of another owner runs in that owner's session in the delete's step,
// against the key values as data (carryForeignCheck).
func carryPlanWaves(rels map[string]carryRel, items []CarryItem, forced map[string]carryLive, o carryOwners) ([]carryWave, bool, error) {
	var units []*carryUnit
	index := map[string]*carryUnit{}
	staged := false
	for _, it := range items {
		r, ok := rels[it.Table]
		if !ok {
			return nil, false, fmt.Errorf("carry-over apply: item %s: table %s is not in the live database: %w", it.Key, it.Table, ErrBadRequest)
		}
		g, err := o.writer(r)
		if err != nil {
			return nil, false, err
		}
		del := it.Op == CarryDeleted
		k := fmt.Sprintf("%t\x00%s", del, it.Table)
		u := index[k]
		if u == nil {
			u = &carryUnit{group: g, table: it.Table, del: del}
			index[k] = u
			units = append(units, u)
		}
		u.items = append(u.items, it)
		if g != "" {
			staged = true
		}
		if del {
			for _, rc := range carryRefChildren(rels, r) {
				if o.reader(rc.child) != g {
					staged = true
				}
			}
		}
	}
	if !staged {
		return nil, false, nil
	}
	sort.SliceStable(units, func(i, j int) bool {
		if units[i].del != units[j].del {
			return !units[i].del
		}
		return units[i].table < units[j].table
	})
	gap := func(a, b *carryUnit) int {
		if a.group == b.group {
			return 0
		}
		return 1
	}
	var edges []carryEdge
	for i, u := range units {
		for j, v := range units {
			if i == j || u.del != v.del || u.table == v.table {
				continue
			}
			if !u.del && carryPoints(rels[v.table], u.table) {
				// v points at u: parents are added first.
				edges = append(edges, carryEdge{i, j, gap(u, v)})
			}
			if u.del && carryPoints(rels[u.table], v.table) {
				// u points at v: children are deleted first.
				edges = append(edges, carryEdge{i, j, gap(u, v)})
			}
		}
	}
	// held is the tables a delete's session locks: its table, and the tables of its
	// owner that point at it. reads is the tables PostgreSQL's check of the delete
	// reads: every table that points at it.
	held := func(u *carryUnit) map[string]bool {
		out := map[string]bool{u.table: true}
		for name, c := range rels {
			if name != u.table && carryPoints(c, u.table) && o.reader(c) == u.group {
				out[name] = true
			}
		}
		return out
	}
	reads := func(u *carryUnit) map[string]bool {
		out := map[string]bool{}
		for name, c := range rels {
			if name != u.table && carryPoints(c, u.table) {
				out[name] = true
			}
		}
		return out
	}
	meets := func(a, b map[string]bool) bool {
		for k := range a {
			if b[k] {
				return true
			}
		}
		return false
	}
	var lv []int
	for {
		var ok bool
		if lv, ok = carryLevels(len(units), edges); !ok {
			return nil, true, fmt.Errorf("carry-over apply: these records of a module and of the core point at each other, so Togavsu can't write them in steps: %w", ErrBadRequest)
		}
		added := false
		for i, u := range units {
			for j := i + 1; j < len(units); j++ {
				v := units[j]
				if !u.del || !v.del || u.group == v.group || lv[i] != lv[j] {
					continue
				}
				if meets(reads(u), held(v)) || meets(reads(v), held(u)) {
					edges = append(edges, carryEdge{i, j, 1})
					added = true
				}
			}
		}
		if !added {
			break
		}
	}
	// Deletes go after every add, so their steps start past the last add's.
	last := -1
	for i, u := range units {
		if !u.del && lv[i] > last {
			last = lv[i]
		}
	}
	for i, u := range units {
		if u.del {
			lv[i] += last + 1
		}
	}
	steps := map[int]*carryWave{}
	wave := func(n int) *carryWave {
		if steps[n] == nil {
			steps[n] = &carryWave{items: map[string][]CarryItem{}, foreign: map[string][]carryForeignCheck{}}
		}
		return steps[n]
	}
	place, err := carryHistoryLevels(rels, units, lv)
	if err != nil {
		return nil, true, err
	}
	for i, u := range units {
		for _, it := range u.items {
			n, ok := place[it.Key]
			if !ok {
				n = lv[i]
			}
			w := wave(n)
			w.items[u.group] = append(w.items[u.group], it)
		}
		if !u.del {
			continue
		}
		w := wave(lv[i])
		for _, rc := range carryRefChildren(rels, rels[u.table]) {
			cg := o.reader(rc.child)
			if cg == u.group {
				continue
			}
			fc := carryForeignCheck{child: rc.child, fk: rc.fk}
			for _, it := range u.items {
				vals, err := carryRefValues(it, forced, rc.fk.RefColumns)
				if err != nil {
					return nil, true, err
				}
				fc.values = append(fc.values, vals)
				fc.keys = append(fc.keys, it.Key)
			}
			w.foreign[cg] = append(w.foreign[cg], fc)
		}
	}
	var order []int
	for n := range steps {
		order = append(order, n)
	}
	sort.Ints(order)
	out := make([]carryWave, 0, len(order))
	for _, n := range order {
		out = append(out, *steps[n])
	}
	return out, true, nil
}

// carryHistoryLevels places history, mirror and replay rows in the step of the records
// they describe, so a step that fails never leaves such a row written without its
// record: an audit row or event goes with the record its entity names, and a replay
// record (an Idempotency-Key's stored answer) must commit with every record
// its answer names. A row stays in its table's step when no record of the job
// is its, when it is a delete, or when another table of the job points at its table,
// since moving it later could leave a row that points at it without its parent.
func carryHistoryLevels(rels map[string]carryRel, units []*carryUnit, lv []int) (map[string]int, error) {
	pointed := map[string]bool{}
	var evals []carryEval
	at := map[string]int{}
	byKey := map[string]int{}
	for i, u := range units {
		for _, v := range units {
			if v.table != u.table && carryPoints(rels[v.table], u.table) {
				pointed[u.table] = true
			}
		}
		for _, it := range u.items {
			evals = append(evals, carryEval{item: it})
			byKey[it.Key] = lv[i]
			if !it.History {
				if n, ok := at[it.RecordID]; !ok || lv[i] > n {
					at[it.RecordID] = lv[i]
				}
			}
		}
	}
	covers, _ := carryIdemCovers(evals)
	out := map[string]int{}
	for i := range evals {
		e := &evals[i]
		it := e.item
		if !it.History || it.Op == CarryDeleted || pointed[it.Table] {
			continue
		}
		n, found := -1, false
		for _, id := range carryHistoryRecords(e, covers) {
			if m, ok := at[id]; ok && m > n {
				n, found = m, true
			}
		}
		if found {
			out[it.Key] = n
		}
	}
	// Check the final placement, including replay rows whose table's
	// dependencies prevent moving them. Refuse before any step writes.
	for entry, records := range covers {
		level, moved := out[entry.item.Key]
		if !moved {
			level = byKey[entry.item.Key]
		}
		for _, record := range records {
			if byKey[record.item.Key] != level {
				return nil, fmt.Errorf("carry-over: a prior request and the records it wrote cannot be brought back together in one step; nothing was written: %w", ErrBadRequest)
			}
		}
	}
	levelOf := func(e *carryEval) int {
		if level, moved := out[e.item.Key]; moved {
			return level
		}
		return byKey[e.item.Key]
	}
	for entry, records := range carryNoGoNeeds(evals) {
		for _, record := range records {
			if levelOf(entry) != levelOf(record) {
				return nil, fmt.Errorf("carry-over: a Conflict No-Go decision cannot be brought back in separate steps: %w", ErrBadRequest)
			}
		}
	}
	return out, nil
}

// carryRefValues are the values of cols in the row a delete removes: the live row the
// admin chose to replace when the item is forced, else the row the restore left.
func carryRefValues(it CarryItem, forced map[string]carryLive, cols []string) ([]string, error) {
	rowCols, row := it.RestoredColumns, it.Restored
	if was, ok := forced[it.Key]; ok && was.found {
		rowCols, row = carryLiveColumns(it), was.row
	}
	at := carryIndex(rowCols)
	out := make([]string, len(cols))
	for i, c := range cols {
		j, ok := at[c]
		if !ok || j >= len(row) {
			return nil, fmt.Errorf("carry-over apply: %s item %s: the row being deleted lacks column %s, which a row of a module points at, so Togavsu can't check it: %w", it.Table, it.Key, c, ErrBadRequest)
		}
		out[i] = row[j]
	}
	return out, nil
}

// carryWaveRecord is the commit record of step n of job: what core.togavsu_carry_commit
// holds once the step committed. Its sessions and prepared transactions are named for it
// (carryWaveGid).
func carryWaveRecord(job string, n int) string {
	return job + "-w" + strconv.Itoa(n)
}

// carryWaveGid is the name of session i of step n of job, which is also the name of the
// transaction it prepares.
func carryWaveGid(job string, n, i int) string {
	return carryWriteName(carryWaveRecord(job, n)) + "-" + strconv.Itoa(i)
}

// carryWaveSession is one session of a step, ready to run.
type carryWaveSession struct {
	group  string // the module role, "" for the core's session
	plan   carryApplyPlan
	script string
	gid    string
	marker string
}

// buildCarryWave builds the sessions of step n of job: every module's first, the core's
// last. Each script ends by dropping its work tables and preparing its transaction under
// its gid instead of committing; the core's records the step first.
func (p PsqlCarry) buildCarryWave(rels map[string]carryRel, o carryOwners, w carryWave, forced map[string]carryLive, job string, n int, storage map[string]carryStorageCheck) ([]carryWaveSession, error) {
	var out []carryWaveSession
	for i, g := range w.groups() {
		part := carryPart{items: w.items[g], foreign: w.foreign[g], scratch: ledgerseal.QuoteIdent("core")}
		group := g
		part.own = func(r carryRel) bool { return o.reader(r) == group }
		if g == "" {
			part.role = carryRole{ledger: p.App}
			part.storage = storage
		} else {
			mod := o.modules[g]
			if mod.Schema == "" {
				return nil, fmt.Errorf("carry-over apply: the module role %s owns no schema to work in: %w", g, ErrBadRequest)
			}
			marker, err := carryMarker()
			if err != nil {
				return nil, err
			}
			part.role = carryRole{module: true}
			part.marker = marker
			part.scratch = ledgerseal.QuoteIdent(mod.Schema)
		}
		plan, err := buildCarryPart(rels, part, forced)
		if err != nil {
			return nil, err
		}
		script, ok := strings.CutSuffix(plan.script.b.String(), "COMMIT;\n")
		if !ok {
			return nil, fmt.Errorf("carry-over apply: the script has no commit")
		}
		gid := carryWaveGid(job, n, i)
		if g == "" {
			script += "INSERT INTO " + carryCommitTable + " (job_id) VALUES (" + carryLiteral(carryWaveRecord(job, n)) + ");\n"
		}
		script += "PREPARE TRANSACTION " + carryLiteral(gid) + ";\n"
		out = append(out, carryWaveSession{group: g, plan: plan, script: script, gid: gid, marker: part.marker})
	}
	return out, nil
}

// carryWaveMax is the most sessions any step needs at once: each prepares a transaction.
func carryWaveMax(waves []carryWave) int {
	most := 0
	for _, w := range waves {
		most = max(most, len(w.groups()))
	}
	return most
}

// preparedRoom reads max_prepared_transactions, the prepared transactions the database
// can hold at once.
func (p PsqlCarry) preparedRoom(ctx context.Context) (int, error) {
	out, stderr, err := p.run(ctx, "SHOW max_prepared_transactions;\n")
	if err != nil {
		return 0, fmt.Errorf("carry-over setting: psql: %w: %s", err, carryPsqlError(stderr))
	}
	n, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return 0, fmt.Errorf("carry-over setting: max_prepared_transactions reads %q", strings.TrimSpace(out))
	}
	return n, nil
}

// carryStagedWrite is a write in steps, planned and checked: everything Apply needs
// before it changes anything.
type carryStagedWrite struct {
	rels      map[string]carryRel
	owners    carryOwners
	staged    bool
	waves     []carryWave
	passwords map[string]string
}

// planStaged reads the live tables and the module roles and plans items; staged is false
// for a job that keeps one session. For a job in steps it checks, before anything is
// stopped or written, that the database can hold every session's prepared transaction
// (ErrCarryRestartNeeded), that each module's password opens with the field key, and
// that each module whose login the job hasn't turned off can log in; a module the job
// turned off (locked) is signed in for its write alone.
func (p PsqlCarry) planStaged(ctx context.Context, items []CarryItem, forced map[string]carryLive, locked []string) (*carryStagedWrite, error) {
	rels, me, err := p.schema(ctx)
	if err != nil {
		return nil, err
	}
	o, err := p.owners(ctx, me, carryItemRels(rels, items))
	if err != nil {
		return nil, err
	}
	waves, staged, err := carryPlanWaves(rels, items, forced, o)
	if err != nil {
		return nil, err
	}
	sw := &carryStagedWrite{rels: rels, owners: o, staged: staged, waves: waves, passwords: map[string]string{}}
	if !staged {
		return sw, nil
	}
	room, err := p.preparedRoom(ctx)
	if err != nil {
		return nil, err
	}
	if room < carryWaveMax(waves) {
		return nil, ErrCarryRestartNeeded
	}
	for _, w := range waves {
		for _, g := range w.groups() {
			if g == "" || sw.passwords[g] != "" {
				continue
			}
			if !o.modules[g].Login && !slices.Contains(locked, g) {
				return nil, fmt.Errorf("carry-over apply: the database login of the module role %s is off (a disabled module's), so Togavsu can't sign in as it to bring back its records. Turn the module back on, then bring these back again: %w", g, ErrBadRequest)
			}
			pw, err := p.modulePassword(ctx, o.modules[g].Sealed)
			if err != nil {
				return nil, fmt.Errorf("carry-over apply: the module role %s: %w", g, err)
			}
			sw.passwords[g] = pw
		}
	}
	return sw, nil
}

// modulePassword opens a module's sealed password with the field key.
func (p PsqlCarry) modulePassword(ctx context.Context, sealed string) (string, error) {
	if p.FieldKey == nil {
		return "", errors.New("Togavsu has no field key to open the module's database password with")
	}
	key, err := p.FieldKey(ctx)
	if err != nil {
		return "", fmt.Errorf("read the field key: %w", err)
	}
	if len(key) == 0 {
		return "", errors.New("Togavsu has no field key to open the module's database password with")
	}
	pw, err := fieldkey.OpenModuleSecret(key, sealed)
	if err != nil {
		return "", errors.New("the module's database password doesn't open with the field key")
	}
	return pw, nil
}

// WriteReady checks, before a job stops anything, that its write can run: for a job
// that writes module records, that the database setting allows its sessions
// (ErrCarryRestartNeeded), and that Togavsu can sign in as each module (planStaged). A
// job that writes only the core's tables needs nothing.
func (p PsqlCarry) WriteReady(ctx context.Context, items []CarryItem, forced map[string]carryLive) error {
	if len(items) == 0 {
		return nil
	}
	_, err := p.planStaged(ctx, items, forced, carryHooksOf(ctx).locked)
	return err
}

// applyStaged writes the job in steps (carryPlanWaves). Each step's sessions run at once;
// the step is saved as preparing before any starts, as committing once every one has
// prepared, and committed once the database committed them all. A session that fails
// leaves the step preparing and rolls back its prepared transactions. Once saving
// committing has been attempted, settlement must follow the durable decision.
func (p PsqlCarry) applyStaged(ctx context.Context, job string, items []CarryItem, forced map[string]carryLive, sw *carryStagedWrite) error {
	h := carryHooksOf(ctx)
	storage, _ := ctx.Value(carryStorageKey{}).(map[string]carryStorageCheck)
	var built [][]carryWaveSession
	for i, w := range sw.waves {
		s, err := p.buildCarryWave(sw.rels, sw.owners, w, forced, job, h.next+i, storage)
		if err != nil {
			return err
		}
		built = append(built, s)
	}
	if _, stderr, err := p.run(ctx, buildCarryCommitTable(p.App)); err != nil {
		return fmt.Errorf("carry-over apply: commit record table: psql: %w: %s", err, carryPsqlError(stderr))
	}
	for i, sessions := range built {
		var keys []string
		for _, g := range sw.waves[i].groups() {
			for _, it := range sw.waves[i].items[g] {
				keys = append(keys, it.Key)
			}
		}
		if err := p.runWave(ctx, job, h.next+i, sessions, keys, sw.passwords, h); err != nil {
			if len(built) > 1 {
				return fmt.Errorf("step %d of %d: %w", i+1, len(built), err)
			}
			return err
		}
	}
	return nil
}

// runWave runs the sessions of step n and commits them together.
func (p PsqlCarry) runWave(ctx context.Context, job string, n int, sessions []carryWaveSession, keys []string, passwords map[string]string, h carryHooks) error {
	gids := make([]string, len(sessions))
	for i, s := range sessions {
		gids[i] = s.gid
	}
	w := &CarryWrite{Wave: n, Phase: CarryPhasePreparing, Gids: gids, Items: keys}
	if err := h.save(w); err != nil {
		return fmt.Errorf("carry-over apply: Togavsu couldn't record the step it was about to write: %w", err)
	}
	errs := make([]error, len(sessions))
	var wg sync.WaitGroup
	for i, s := range sessions {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = p.runWaveSession(ctx, s, passwords[s.group], h.locked)
		}()
	}
	wg.Wait()
	record := carryWaveRecord(job, n)
	if err := errors.Join(errs...); err != nil {
		if rerr := p.endWave(ctx, record, nil); rerr != nil {
			return errors.Join(err, fmt.Errorf("carry-over apply: roll back the step's prepared transactions: %w", rerr))
		}
		if serr := h.save(nil); serr != nil {
			return errors.Join(err, serr)
		}
		return err
	}
	w.Phase = CarryPhaseCommitting
	if err := h.save(w); err != nil {
		// The rename may have succeeded before directory sync failed. Keep every
		// participant prepared until recovery can confirm the decision durably.
		return fmt.Errorf("carry-over apply: Togavsu couldn't confirm the step's commit decision: %w", err)
	}
	if err := p.endWave(ctx, record, gids); err != nil {
		return fmt.Errorf("carry-over apply: commit the step: %w", err)
	}
	w.Phase = carryPhaseCommitted
	// The step is committed in the database, and its record there says so: a save that
	// fails here is caught up by the job's next save, or by recovery from the record.
	_ = h.save(w)
	return nil
}

// runWaveSession runs one session of a step: the core's logged in as the core's role,
// a module's signed in as the module.
func (p PsqlCarry) runWaveSession(ctx context.Context, s carryWaveSession, password string, locked []string) error {
	var stderr string
	var err error
	if s.group == "" {
		url := p.AppURL
		if url == "" {
			url = p.URL
		}
		_, stderr, err = p.psql(ctx, url, nil, s.gid, s.script, nil)
	} else {
		_, stderr, err = p.runModule(ctx, s.group, password, s.gid, s.script, s.plan.split, s.marker, locked)
	}
	if err == nil {
		return nil
	}
	if strings.Contains(stderr, carryLockBusyMessage) {
		err = errors.Join(ErrCarryLockBusy, err)
	}
	return fmt.Errorf("carry-over apply%s: psql: %w: %s", s.plan.where(stderr), err, carryPsqlError(stderr))
}

// carryStage is a point in a script where psql stops being fed until hold returns: the
// script up to at runs, psql reports marker with its process id, hold runs with that id,
// and the rest is fed only when hold returns nil.
type carryStage struct {
	at     int
	marker string
	hold   func(pid int) error
}

// carryMarkerWriter keeps what psql writes to stderr and reports the process id of the
// first line that starts with marker.
type carryMarkerWriter struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	marker string
	pid    chan int
	sent   bool
}

func (w *carryMarkerWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(b)
	if w.sent || w.marker == "" {
		return len(b), nil
	}
	for _, line := range strings.Split(w.buf.String(), "\n") {
		rest, ok := strings.CutPrefix(line, w.marker+" ")
		if !ok {
			continue
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(rest)); err == nil {
			w.sent = true
			w.pid <- pid
			break
		}
	}
	return len(b), nil
}

func (w *carryMarkerWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// psql runs script in one psql session on url as run does, with env added to its
// environment and the session named app (PGAPPNAME, so it carries the name from the
// moment it connects). With stage it feeds the script in two parts (carryStage).
func (p PsqlCarry) psql(ctx context.Context, url string, env []string, app, script string, stage *carryStage) (string, string, error) {
	if url == "" {
		return "", "", fmt.Errorf("carry-over database URL: %w", ErrBadRequest)
	}
	cmd := exec.CommandContext(ctx, p.bin(), "-X", "-q", "--no-align", "--tuples-only", "-v", "ON_ERROR_STOP=1", "-f", "-", "--dbname", url)
	if len(env) > 0 || app != "" {
		cmd.Env = append(cmd.Environ(), env...)
		if app != "" {
			cmd.Env = append(cmd.Env, "PGAPPNAME="+app)
		}
	}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if stage == nil {
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		cmd.Stdin = strings.NewReader(script)
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	}
	stderr := &carryMarkerWriter{marker: stage.marker, pid: make(chan int, 1)}
	cmd.Stderr = stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return "", "", err
	}
	if err := cmd.Start(); err != nil {
		return "", "", err
	}
	fed := make(chan struct{})
	go func() {
		defer close(fed)
		_, _ = io.WriteString(in, script[:stage.at])
	}()
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	select {
	case pid := <-stderr.pid:
		<-fed
		if herr := stage.hold(pid); herr != nil {
			// Closing psql's input ends the session; its open transaction rolls back.
			_ = in.Close()
			werr := <-exited
			return stdout.String(), stderr.String(), errors.Join(herr, werr)
		}
		_, _ = io.WriteString(in, script[stage.at:])
		_ = in.Close()
		err = <-exited
	case err = <-exited:
		<-fed
		_ = in.Close()
		if herr := stage.hold(0); herr != nil {
			err = errors.Join(err, herr)
		}
		if err == nil {
			err = errors.New("psql ended before the session reported in")
		}
	}
	return stdout.String(), stderr.String(), err
}

// moduleURL is the admin's URL signed in as role instead, with no password in it: the
// password goes to psql through PGPASSWORD alone.
func (p PsqlCarry) moduleURL(role string) (string, error) {
	u, err := url.Parse(p.URL)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return "", fmt.Errorf("carry-over: the database URL isn't a postgres URL: %w", ErrBadRequest)
	}
	u.User = url.User(role)
	q := u.Query()
	for _, k := range []string{"user", "password", "passfile"} {
		q.Del(k)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// runModule runs script in a session signed in as the module role, password in the
// environment of that one psql process. When the job turned the role's login off
// (locked), it turns it on just before the session signs in, and once the session
// reports at split (marker), holding its locks when it writes, turns it off again and
// ends every other session of the role, waiting until none is left, before the rest of
// the script runs. Every way out turns the login off again.
func (p PsqlCarry) runModule(ctx context.Context, role, password, app, script string, split int, marker string, locked []string) (string, string, error) {
	url, err := p.moduleURL(role)
	if err != nil {
		return "", "", err
	}
	env := []string{"PGPASSWORD=" + password}
	if !slices.Contains(locked, role) {
		return p.psql(ctx, url, env, app, script, nil)
	}
	if _, stderr, err := p.run(ctx, carrySession+"ALTER ROLE "+ledgerseal.QuoteIdent(role)+" LOGIN;\n"); err != nil {
		// The login may have turned on all the same; it is turned off again.
		return "", "", errors.Join(fmt.Errorf("carry-over: turn the login of %s on: psql: %w: %s", role, err, carryPsqlError(stderr)), p.cutLogins(ctx, []string{role}, 0))
	}
	if split <= 0 || marker == "" {
		return "", "", errors.Join(errors.New("carry-over: the module's script reports no point to turn its login off at"), p.cutLogins(ctx, []string{role}, 0))
	}
	stage := &carryStage{at: split, marker: marker, hold: func(pid int) error {
		return p.cutLogins(ctx, []string{role}, pid)
	}}
	return p.psql(ctx, url, env, app, script, stage)
}

// runAs runs a read script in the session that reads group's tables: the core's role
// (runApp) for "", else signed in as the module (runModule), which reports right after
// the session settings, before the read's transaction starts.
func (p PsqlCarry) runAs(ctx context.Context, o carryOwners, group, script string) (string, string, error) {
	if group == "" {
		return p.runApp(ctx, script)
	}
	pw, err := p.modulePassword(ctx, o.modules[group].Sealed)
	if err != nil {
		return "", "", fmt.Errorf("carry-over: the module role %s: %w", group, err)
	}
	marker, err := carryMarker()
	if err != nil {
		return "", "", err
	}
	rest, ok := strings.CutPrefix(script, carrySession)
	if !ok {
		return "", "", errors.New("carry-over: the read has no session settings")
	}
	head := carrySession + carryMarkerLines(marker)
	locked := carryHooksOf(ctx).locked
	return p.runModule(ctx, group, pw, "", head+rest, len(head), marker, locked)
}

// carryOpenSQL counts the sessions, other than the one asking, whose name is name or
// starts with name and a hyphen: a write's session, or a session of one of its steps.
func carryOpenSQL(name string) string {
	return "SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid() AND (application_name = " +
		carryLiteral(name) + " OR starts_with(application_name, " + carryLiteral(name+"-") + "));\n"
}

// carryPreparedSQL lists the prepared transactions in this database whose name starts
// with prefix.
func carryPreparedSQL(prefix string) string {
	return "SELECT gid FROM pg_prepared_xacts WHERE database = current_database() AND starts_with(gid, " + carryLiteral(prefix) + ") ORDER BY gid;\n"
}

// openWrite reports whether a session of name's write is still in the database.
func (p PsqlCarry) openWrite(ctx context.Context, name string) (bool, error) {
	out, stderr, err := p.run(ctx, carryOpenSQL(name))
	if err != nil {
		return false, fmt.Errorf("carry-over sessions: psql: %w: %s", err, carryPsqlError(stderr))
	}
	return strings.TrimSpace(out) != "0", nil
}

// prepared lists the prepared transactions of name's write.
func (p PsqlCarry) prepared(ctx context.Context, name string) ([]string, error) {
	out, stderr, err := p.run(ctx, carryPreparedSQL(name+"-"))
	if err != nil {
		return nil, fmt.Errorf("carry-over prepared transactions: psql: %w: %s", err, carryPsqlError(stderr))
	}
	var gids []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			gids = append(gids, l)
		}
	}
	return gids, nil
}

// finishPrepared rolls back the write when commit is empty. For a commit decision,
// all remaining participants must belong to it. No session may still be preparing.
func (p PsqlCarry) finishPrepared(ctx context.Context, name string, commit []string) error {
	gids, err := p.prepared(ctx, name)
	if err != nil {
		return err
	}
	var s strings.Builder
	for _, gid := range gids {
		if len(commit) == 0 {
			s.WriteString("ROLLBACK PREPARED " + carryLiteral(gid) + ";\n")
		} else if slices.Contains(commit, gid) {
			s.WriteString("COMMIT PREPARED " + carryLiteral(gid) + ";\n")
		} else {
			return fmt.Errorf("carry-over prepared transaction %q has no recorded commit decision", gid)
		}
	}
	if s.Len() == 0 {
		return nil
	}
	if _, stderr, err := p.run(ctx, s.String()); err != nil {
		return fmt.Errorf("carry-over prepared transactions: psql: %w: %s", err, carryPsqlError(stderr))
	}
	return nil
}

// endWave waits until no session of the step record is left (each has ended; one that
// could still prepare is waited for however long it takes), then settles that step.
func (p PsqlCarry) endWave(ctx context.Context, record string, commit []string) error {
	name := carryWriteName(record)
	for {
		open, err := p.openWrite(ctx, name)
		if err != nil {
			return err
		}
		if !open {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(carryCutPause):
		}
	}
	return p.finishPrepared(ctx, name, commit)
}

// EndPrepared settles the prepared transactions job's write left according to commit,
// once no session of the write is left
// (ErrCarryWriteOpen until then).
func (p PsqlCarry) EndPrepared(ctx context.Context, job string, commit []string) error {
	name := carryWriteName(job)
	open, err := p.openWrite(ctx, name)
	if err != nil {
		return err
	}
	if open {
		return ErrCarryWriteOpen
	}
	return p.finishPrepared(ctx, name, commit)
}
