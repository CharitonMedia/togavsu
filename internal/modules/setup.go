package modules

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"sync"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
)

// Setup is one approval for any number of modules. PlanSetup says exactly what would
// happen: which modules, in which versions, what each may see and do, and which would
// work together. StartSetup takes the admin's yes to that plan and carries it out in the
// background, one module at a time, so leaving or reloading the page stops nothing.

// What a plan does with a module.
const (
	SetupInstall = "install" // download it, approve it and start it
	SetupApprove = "approve" // it waits for its permissions
	SetupFinish  = "finish"  // approved earlier, but its install was cut off
	SetupUpdate  = "update"  // a newer version, with what it asks for
	SetupStart   = "start"   // turn it on, or try its start again
)

// States of a SetupJob.
const (
	JobWaiting = "waiting"
	JobRunning = "running"
	JobDone    = "done"
	JobFailed  = "failed"
)

// SetupModule is one module of a plan.
type SetupModule struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Action  string `json:"action"`
	Summary string `json:"summary"`
	// Optional is true for one that installing everything leaves out unless it is picked.
	Optional bool `json:"optional"`
	// AddedFor says why the plan has a module nobody asked for; blank for the others.
	AddedFor    string           `json:"added_for"`
	Permissions []PermissionView `json:"permissions"`
	PublicPages []string         `json:"public_pages"`
	// PublicOperations are the calls a visitor to those pages can make.
	PublicOperations []string `json:"public_operations"`
	// Price is what the module itself says it costs. Togavsu never charges it.
	Price   string `json:"price"`
	Warning string `json:"warning"`

	digest   string
	manifest Manifest
	verified *marketplace.Verified
}

// SetupLink is a pair of modules the plan lets work together.
type SetupLink struct {
	Contract     string `json:"contract"`
	For          string `json:"for"`
	ConsumerID   string `json:"consumer_id"`
	ConsumerName string `json:"consumer_name"`
	ProviderID   string `json:"provider_id"`
	ProviderName string `json:"provider_name"`
}

// SetupPlan is what StartSetup would do. ID changes when any part of it does.
type SetupPlan struct {
	ID      string        `json:"id"`
	Modules []SetupModule `json:"modules"`
	Links   []SetupLink   `json:"links"`
}

// SetupRequest is the admin's yes. PlanID, when given, must still name the plan. Decline
// lists optional permissions to refuse, by module. Shown, when given, are the modules
// PlanID's plan listed for the admin to pick Modules from.
type SetupRequest struct {
	Modules []string            `json:"modules"`
	All     bool                `json:"all"`
	PlanID  string              `json:"plan_id"`
	Decline map[string][]string `json:"decline"`
	Shown   []string            `json:"-"`
}

// SetupJob is the progress of one module.
type SetupJob struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Action  string `json:"action"`
	State   string `json:"state"`
	// Message says what went wrong, blank otherwise.
	Message string `json:"message"`

	ctx     context.Context
	by      domain.Principal
	module  SetupModule
	decline []string
	links   []SetupLink
}

func (j SetupJob) active() bool { return j.State == JobWaiting || j.State == JobRunning }

// ponytail: ceiling: the queue lives in this process, so a core restart forgets modules
// still waiting their turn; a module it cut off keeps its approvals and shows Finish.
// Upgrade path: a core.module_setup_jobs table read at start. trigger: a firm loses a
// queue to a restart, or a second core process serves one database.
type setupQueue struct {
	mu      sync.Mutex
	jobs    []*SetupJob
	working bool
}

// SetupJobs is the progress of the latest setup, in the order it runs.
func (s *Service) SetupJobs(p domain.Principal) ([]SetupJob, error) {
	if err := requireAdmin(p); err != nil {
		return nil, err
	}
	s.setup.mu.Lock()
	defer s.setup.mu.Unlock()
	out := []SetupJob{}
	for _, j := range s.setup.jobs {
		out = append(out, *j)
	}
	return out, nil
}

// lister is the marketplace's browse call (*marketplace.Service).
type lister interface {
	Listings(ctx context.Context, p domain.Principal, query string) ([]marketplace.Listing, error)
}

// PlanSetup says what installing or approving ids would do. all asks for every module on
// the marketplace that isn't running yet.
func (s *Service) PlanSetup(ctx context.Context, p domain.Principal, ids []string, all bool) (SetupPlan, error) {
	if err := requireAdmin(p); err != nil {
		return SetupPlan{}, err
	}
	present, err := s.presentModules(ctx)
	if err != nil {
		return SetupPlan{}, err
	}
	ids = slices.Clone(ids)
	if all {
		market, ok := s.d.Signing.(lister)
		if !ok {
			return SetupPlan{}, &domain.APIError{Code: "marketplace_unconfigured", Message: "no marketplace is configured"}
		}
		listings, err := market.Listings(ctx, p, "")
		if err != nil {
			return SetupPlan{}, err
		}
		for id, r := range present {
			if r.Status == StatusAwaiting {
				ids = append(ids, id)
			}
		}
		for _, l := range listings {
			if _, ok := present[l.ID]; !ok {
				ids = append(ids, l.ID)
			}
		}
		slices.Sort(ids)
	}
	ids, addedFor := withWorksThrough(ids, present)
	if demo.Enabled {
		for _, id := range ids {
			if !demo.VisitorInstallable(id) {
				return SetupPlan{}, domain.Forbidden(demo.Unavailable)
			}
		}
	}
	found := make([]*SetupModule, len(ids))
	errs := make([]error, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() { found[i], errs[i] = s.planModule(ctx, p, id, present) })
	}
	wg.Wait()
	plan := SetupPlan{Modules: []SetupModule{}, Links: []SetupLink{}}
	for i, m := range found {
		if errs[i] != nil {
			return SetupPlan{}, fmt.Errorf("%s: %w", ids[i], errs[i])
		}
		if m != nil {
			m.AddedFor = addedFor[m.ID]
			m.Optional = CatalogFor(m.ID).Option && m.Action == SetupInstall
			plan.Modules = append(plan.Modules, *m)
		}
	}
	if plan.Links, err = s.planLinks(ctx, p, plan.Modules); err != nil {
		return SetupPlan{}, err
	}
	plan.ID = plan.fingerprint()
	return plan, nil
}

// withWorksThrough drops repeats and adds the module that one of ids shows its work in,
// when no such module is there.
func withWorksThrough(ids []string, present map[string]modRow) ([]string, map[string]string) {
	var out []string
	addedFor := map[string]string{}
	for _, id := range ids {
		if id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	for i := zero; i < len(out); i++ {
		entry := CatalogFor(out[i])
		if len(entry.WorksThrough) == zero || slices.ContainsFunc(entry.WorksThrough, func(id string) bool {
			_, here := present[id]
			return here || slices.Contains(out, id)
		}) {
			continue
		}
		add := entry.WorksThrough[zero]
		out = append(out, add)
		addedFor[add] = entry.WorksThroughWhy
	}
	return out, addedFor
}

// presentModules are the rows a plan works from: installed, turned off or undecided.
func (s *Service) presentModules(ctx context.Context) (map[string]modRow, error) {
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT `+modSelect+` FROM core.modules WHERE status IN ('installed', 'disabled', 'awaiting_approval')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]modRow{}
	for rows.Next() {
		r, err := scanMod(rows)
		if err != nil {
			return nil, err
		}
		out[r.ID] = r
	}
	return out, rows.Err()
}

// planModule is id's part of a plan, or nil when there is nothing to do for it.
func (s *Service) planModule(ctx context.Context, p domain.Principal, id string, present map[string]modRow) (*SetupModule, error) {
	r, here := present[id]
	if here && r.Status != StatusAwaiting && r.PendingPackageID == "" {
		return s.planUpdate(ctx, p, r)
	}
	if !here {
		v, err := s.download(ctx, p, id, "")
		if err != nil {
			return nil, err
		}
		return planPackage(v, SetupInstall)
	}
	pid, action := r.PackageID, SetupApprove
	if r.PendingPackageID != "" {
		pid, action = r.PendingPackageID, SetupUpdate
	}
	pkg, err := s.loadPackage(ctx, pid)
	if err != nil {
		return nil, err
	}
	// A module's own view already carries each permission's reason and any earlier answer.
	v, err := s.view(ctx, r)
	if err != nil {
		return nil, err
	}
	if action == SetupApprove && !slices.ContainsFunc(v.Permissions, func(pv PermissionView) bool { return pv.Decision == "pending" }) {
		action = SetupFinish
	}
	m := &SetupModule{ID: r.ID, Name: pkg.Manifest.Name, Version: pkg.Version, Action: action, Summary: pkg.Manifest.Summary(),
		Permissions: v.Permissions, PublicPages: pagePaths(pkg.Manifest),
		PublicOperations: append([]string{}, pkg.Manifest.PublicOperations...), Price: pkg.Manifest.Price.Display(), digest: pkg.Digest, manifest: pkg.Manifest}
	return m, nil
}

// planUpdate offers the marketplace's version of an installed module when it is newer.
func (s *Service) planUpdate(ctx context.Context, p domain.Principal, r modRow) (*SetupModule, error) {
	v, err := s.download(ctx, p, r.ID, "")
	if err != nil {
		return nil, err
	}
	if !marketplace.NewerVersion(v.Version, r.Version) {
		return nil, nil
	}
	m, err := planPackage(v, SetupUpdate)
	if err != nil {
		return nil, err
	}
	current, err := s.permissions(ctx, r.ID)
	if err != nil {
		return nil, err
	}
	for i := range m.Permissions {
		for _, pv := range current {
			if pv.Scope == m.Permissions[i].Scope {
				m.Permissions[i].Approved, m.Permissions[i].Decision = pv.Approved, pv.Decision
			}
		}
	}
	return m, nil
}

func planPackage(v marketplace.Verified, action string) (*SetupModule, error) {
	pkg, _, err := CheckSigned(v)
	if err != nil {
		return nil, err
	}
	man := pkg.Manifest
	m := &SetupModule{ID: man.ID, Name: man.Name, Version: man.Version, Action: action, Summary: man.Summary(), PublicPages: pagePaths(man),
		PublicOperations: append([]string{}, man.PublicOperations...), Price: man.Price.Display(),
		Warning: v.Warning, Permissions: []PermissionView{}, digest: v.Digest, manifest: man, verified: &v}
	for _, perm := range man.requests() {
		pv := PermissionView{Scope: perm.Scope, Reason: perm.Reason, Required: perm.IsRequired(), Decision: "pending"}
		if entry, ok := networkRequest(perm.Scope, perm.Reason, perm.Required); ok {
			pv.Network, pv.NetworkLabel = &entry, entry.Description(man.Settings)
		}
		m.Permissions = append(m.Permissions, pv)
	}
	return m, nil
}

func pagePaths(m Manifest) []string {
	out := []string{}
	for _, pg := range m.PublicPages {
		out = append(out, pg.Path)
	}
	return out
}

// planLinks are the pairs that can work together once the planned modules run. A
// contract with one provider for the firm goes to the first.
func (s *Service) planLinks(ctx context.Context, p domain.Principal, planned []SetupModule) ([]SetupLink, error) {
	out := []SetupLink{}
	if len(planned) == zero {
		return out, nil
	}
	mods, err := s.linkableModules(ctx)
	if err != nil {
		return nil, err
	}
	links, err := s.ListContractLinks(ctx, p)
	if err != nil {
		return nil, err
	}
	byID := map[string]Manifest{}
	for _, in := range mods {
		if in.Enabled {
			byID[in.ID] = in.Manifest
		}
	}
	for _, m := range planned {
		byID[m.ID] = m.manifest
	}
	inPlan := func(id string) bool {
		return slices.ContainsFunc(planned, func(m SetupModule) bool { return m.ID == id })
	}
	var ids []string
	for id := range byID {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	providers := map[string][]string{}
	linked := map[ContractLinkWrite]bool{}
	for _, l := range links {
		providers[l.Contract] = append(providers[l.Contract], l.ProviderID)
		linked[ContractLinkWrite{Contract: l.Contract, ConsumerID: l.ConsumerID, ProviderID: l.ProviderID}] = true
	}
	for _, consumer := range ids {
		for _, uses := range byID[consumer].Consumes {
			for _, provider := range ids {
				offer, ok := byID[provider].Provide(uses.Contract)
				key := ContractLinkWrite{Contract: uses.Contract, ConsumerID: consumer, ProviderID: provider}
				if !ok || provider == consumer || linked[key] || (!inPlan(consumer) && !inPlan(provider)) {
					continue
				}
				if slices.ContainsFunc(providers[uses.Contract], func(other string) bool {
					theirs, ok := byID[other].Provide(uses.Contract)
					return other != provider && (!ok || !theirs.Many || !offer.Many)
				}) {
					continue
				}
				providers[uses.Contract] = append(providers[uses.Contract], provider)
				out = append(out, SetupLink{Contract: uses.Contract, For: ContractPhrase(uses.Contract), ConsumerID: consumer, ConsumerName: byID[consumer].Name,
					ProviderID: provider, ProviderName: byID[provider].Name})
			}
		}
	}
	return out, nil
}

// fingerprint names everything the admin was shown, down to the signed bytes.
func (pl SetupPlan) fingerprint() string {
	type part struct {
		ID, Action, Digest string
		Scopes             []string
	}
	var parts []part
	for _, m := range pl.Modules {
		mine := part{ID: m.ID, Action: m.Action, Digest: m.digest}
		for _, pv := range m.Permissions {
			mine.Scopes = append(mine.Scopes, pv.Scope+"="+pv.Decision)
		}
		parts = append(parts, mine)
	}
	raw, _ := json.Marshal([]any{parts, pl.Links})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// StartSetup carries out the plan for in and returns it at once; SetupJobs has the
// progress. A module already on its way isn't started twice.
func (s *Service) StartSetup(ctx context.Context, p domain.Principal, in SetupRequest) (SetupPlan, error) {
	ask := in.Modules
	if len(in.Shown) > zero {
		ask = in.Shown
	}
	plan, err := s.PlanSetup(ctx, p, ask, in.All)
	if err != nil {
		return SetupPlan{}, err
	}
	if in.PlanID != "" && in.PlanID != plan.ID {
		return SetupPlan{}, domain.Conflict("Something changed since this page was drawn, so nothing was installed. Look it over and approve it again.")
	}
	if plan, err = plan.pick(in); err != nil {
		return SetupPlan{}, err
	}
	for id, scopes := range in.Decline {
		at := slices.IndexFunc(plan.Modules, func(m SetupModule) bool { return m.ID == id })
		if at < zero {
			return SetupPlan{}, invalid("decline", id+" isn't part of this setup")
		}
		for _, scope := range scopes {
			if !slices.ContainsFunc(plan.Modules[at].Permissions, func(pv PermissionView) bool { return pv.Scope == scope && !pv.Required }) {
				return SetupPlan{}, invalid("decline", scope+" isn't an optional permission of "+id)
			}
		}
	}
	var jobs []*SetupJob
	for _, m := range plan.Modules {
		jobs = append(jobs, &SetupJob{ID: m.ID, Name: m.Name, Version: m.Version, Action: m.Action, module: m, decline: in.Decline[m.ID], links: plan.Links})
	}
	s.queueSetup(ctx, p, jobs)
	return plan, nil
}

// pick keeps the modules the admin picked from a plan that offered more, and the links
// between them. Installing everything keeps all but the options.
func (pl SetupPlan) pick(in SetupRequest) (SetupPlan, error) {
	picked := func(m SetupModule) bool { return true }
	switch {
	case len(in.Shown) > zero:
		picked = func(m SetupModule) bool { return slices.Contains(in.Modules, m.ID) }
	case in.All:
		picked = func(m SetupModule) bool { return !m.Optional || slices.Contains(in.Modules, m.ID) }
	default:
		return pl, nil
	}
	out := SetupPlan{ID: pl.ID, Modules: []SetupModule{}, Links: []SetupLink{}}
	left := map[string]string{}
	for _, m := range pl.Modules {
		if picked(m) {
			out.Modules = append(out.Modules, m)
		} else {
			left[m.ID] = m.Name
		}
	}
	if len(out.Modules) == zero {
		return SetupPlan{}, invalid("modules", "Pick at least one module.")
	}
	for _, m := range out.Modules {
		through := CatalogFor(m.ID).WorksThrough
		at := slices.IndexFunc(through, func(id string) bool { return left[id] != "" })
		if at >= zero && !slices.ContainsFunc(out.Modules, func(o SetupModule) bool { return slices.Contains(through, o.ID) }) && m.Action == SetupInstall {
			return SetupPlan{}, invalid("modules", m.Name+" works through "+left[through[at]]+", so pick both or neither.")
		}
	}
	for _, l := range pl.Links {
		if left[l.ConsumerID] == "" && left[l.ProviderID] == "" {
			out.Links = append(out.Links, l)
		}
	}
	return out, nil
}

// StartModule turns a module on, or tries its start again, in the background.
func (s *Service) StartModule(ctx context.Context, p domain.Principal, id string) error {
	if err := requireModuleAdmin(p, id); err != nil {
		return err
	}
	r, err := s.installedRow(ctx, id)
	if err != nil {
		return err
	}
	s.queueSetup(ctx, p, []*SetupJob{{ID: r.ID, Name: r.Name, Version: r.Version, Action: SetupStart}})
	return nil
}

func (s *Service) queueSetup(ctx context.Context, p domain.Principal, jobs []*SetupJob) {
	// The work outlives the request that asked for it, but keeps who asked and with which
	// token's scopes.
	ctx = audit.Detach(context.WithoutCancel(ctx))
	q := &s.setup
	q.mu.Lock()
	defer q.mu.Unlock()
	if !slices.ContainsFunc(q.jobs, func(j *SetupJob) bool { return j.active() }) {
		// A new setup starts a new count; failures of other modules stay to be read.
		q.jobs = slices.DeleteFunc(q.jobs, func(j *SetupJob) bool { return j.State == JobDone })
	}
	for _, j := range jobs {
		if slices.ContainsFunc(q.jobs, func(old *SetupJob) bool { return old.ID == j.ID && old.active() }) {
			continue
		}
		q.jobs = slices.DeleteFunc(q.jobs, func(old *SetupJob) bool { return old.ID == j.ID })
		j.State, j.ctx, j.by = JobWaiting, ctx, p
		q.jobs = append(q.jobs, j)
	}
	if !q.working {
		q.working = true
		go s.workSetup()
	}
}

// workSetup runs the waiting jobs in order until none is left.
func (s *Service) workSetup() {
	q := &s.setup
	for {
		q.mu.Lock()
		at := slices.IndexFunc(q.jobs, func(j *SetupJob) bool { return j.State == JobWaiting })
		if at < zero {
			q.working = false
			q.mu.Unlock()
			return
		}
		job := q.jobs[at]
		job.State = JobRunning
		run := *job
		q.mu.Unlock()

		err := s.runSetupJob(run)
		q.mu.Lock()
		job.State = JobDone
		if err != nil {
			job.State, job.Message = JobFailed, setupMessage(err)
			log.Printf("modules: set up %s: %v", run.ID, err)
		}
		q.mu.Unlock()
	}
}

func (s *Service) runSetupJob(j SetupJob) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	ctx, p := j.ctx, j.by
	var v View
	switch j.Action {
	case SetupStart:
		v, err = s.Enable(ctx, p, j.ID)
	case SetupUpdate:
		if j.module.verified != nil {
			var res UpdateResult
			if res, err = s.update(ctx, p, j.ID, *j.module.verified); err != nil || res.Outcome != "awaiting_approval" {
				v = res.Module
				break
			}
		}
		v, err = s.DecidePermissions(ctx, p, j.ID, j.decisions())
	default:
		if j.module.verified != nil {
			if _, err = s.install(ctx, p, *j.module.verified); err != nil {
				return err
			}
		}
		v, err = s.DecidePermissions(ctx, p, j.ID, j.decisions())
	}
	if err != nil {
		return err
	}
	if v.Startup == StartupFailed {
		return domain.Conflict(v.LastError)
	}
	s.linkPlanned(ctx, p, j)
	return nil
}

// decisions approves everything the plan showed, less what the admin declined now or, for
// an optional permission, earlier. Nothing outside the plan is approved:
// DecidePermissions refuses a permission left undecided.
func (j SetupJob) decisions() []Decision {
	var out []Decision
	for _, pv := range j.module.Permissions {
		d := "approve"
		if slices.Contains(j.decline, pv.Scope) || (pv.Decision == "declined" && !pv.Required) {
			d = "decline"
		}
		out = append(out, Decision{Scope: pv.Scope, Decision: d})
	}
	return out
}

// linkPlanned makes the planned links whose two modules both run by now.
func (s *Service) linkPlanned(ctx context.Context, p domain.Principal, j SetupJob) {
	for _, l := range j.links {
		if l.ConsumerID != j.ID && l.ProviderID != j.ID {
			continue
		}
		_, err := s.LinkContract(ctx, p, ContractLinkWrite{Contract: l.Contract, ConsumerID: l.ConsumerID, ProviderID: l.ProviderID})
		if err != nil && !isNotFound(err) {
			// The other one may have been declined its permission; both still run.
			log.Printf("modules: link %s to %s for %s: %v", l.ConsumerID, l.ProviderID, l.Contract, err)
		}
	}
}

func setupMessage(err error) string {
	var api *domain.APIError
	if errors.As(err, &api) && api.Message != "" {
		return api.Message
	}
	var me *marketplace.Error
	if errors.As(err, &me) && me.Message != "" {
		return me.Message
	}
	return "Togavsu couldn't finish this. Try again. If it keeps failing, use Report a problem at the bottom of the sidebar."
}

// setupPlan answers GET /api/v1/modules/setup-plan.
func (h *Handler) setupPlan(w http.ResponseWriter, r *http.Request, c Caller) {
	q := r.URL.Query()
	plan, err := h.Svc.PlanSetup(r.Context(), c.Principal, splitList(q.Get("modules"), ","), q.Get("all") == "true")
	writeResult(w, http.StatusOK, plan, err)
}

// startSetup answers POST /api/v1/modules/setup.
func (h *Handler) startSetup(w http.ResponseWriter, r *http.Request, c Caller) {
	var in SetupRequest
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	plan, err := h.Svc.StartSetup(r.Context(), c.Principal, in)
	writeResult(w, http.StatusAccepted, plan, err)
}

// setupProgress answers GET /api/v1/modules/setup.
func (h *Handler) setupProgress(w http.ResponseWriter, r *http.Request, c Caller) {
	jobs, err := h.Svc.SetupJobs(c.Principal)
	h.writePaged(w, r, jobs, func(j SetupJob) string { return j.ID }, err)
}
