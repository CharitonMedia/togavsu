package modules

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
)

// Nav is the shell sidebar's module entries (internal/dashboard.Service). An enabled
// module's home tabs and its manifest sidebar links show there while it runs; disabling
// or removing it takes them away, with no restart (PRD 8.9, 9.4).
type Nav interface {
	AddModuleNav(module string, es []dashboard.ModuleNavEntry, count func(ctx context.Context, p domain.Principal, entryID string) (int, bool, error)) error
	RemoveModuleNav(module string)
}

// NavEntries is the sidebar for m (CORE-08): sidebar[] entries use section, subgroup,
// icon, order and badge; home tabs without a sidebar entry still appear under Activity
// with the puzzle icon. A sidebar path must match a home tab (Validate).
//
// F01: each entry carries the roles the tab is really open to — the roles the tab's
// widgets declare, limited to the roles the firm's policy lets work the module's
// required scopes (homeTabRoles) — so the sidebar shows an entry only to a role that
// can open it, and the tab page refuses the same role (http.go).
func NavEntries(m Manifest) []dashboard.ModuleNavEntry {
	var out []dashboard.ModuleNavEntry
	seen := map[string]bool{}
	homeByPath := map[string]Tab{}
	rolesByTab := map[string][]domain.Role{}
	for _, t := range m.Tabs {
		if t.Placement == "home" {
			homeByPath[t.Path] = t
			rolesByTab[t.ID] = homeTabRoles(m, t.ID)
		}
	}
	add := func(id, title, tab, section, subgroup, icon string, order int, tone string) {
		if seen[tab] {
			return
		}
		seen[tab] = true
		if section == "" {
			section = dashboard.SectionActivity
		}
		if icon == "" {
			icon = "puzzle"
		}
		out = append(out, dashboard.ModuleNavEntry{
			ID: id, Section: section, Subgroup: subgroup, Label: title, Icon: icon,
			Path: "/modules/" + m.ID + "/tabs/" + tab, Order: order, Tone: tone,
			Roles: rolesByTab[tab],
		})
	}
	for _, l := range m.Sidebar {
		t, ok := homeByPath[l.Path]
		if !ok {
			continue
		}
		order := domain.SidebarDefaultOrder
		if l.Order != nil {
			order = *l.Order
		}
		tone := ""
		if l.Badge != nil {
			tone = l.Badge.Tone
		}
		add(l.ID, l.Title, t.ID, l.Section, l.Subgroup, l.Icon, order, tone)
	}
	for _, t := range m.Tabs {
		if t.Placement == "home" {
			add(t.ID, t.Title, t.ID, dashboard.SectionActivity, "", "puzzle", domain.SidebarDefaultOrder+len(out), "")
		}
	}
	return out
}

// F01: which staff roles a module's home tab is open to. The manifest's required
// scopes ask the firm's policy (domain.Decide) which roles can work the module; the
// widgets on the tab may name roles too. The sidebar entry carries the answer and
// the tab page refuses the same roles the sidebar hides (http.go).

// staffRoles are the four firm roles. A client never sees a module tab (A07).
var staffRoles = []domain.Role{domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff, domain.RoleAccountant}

// scopeProbeUser is the sentinel caller the derivation asks the policy about: one
// role and a signed-in user id, so Decide answers the role question alone.
var scopeProbeUser = domain.ID("00000000-0000-0000-0000-000000000001")

// scopeResource maps the noun of a module scope to the policy resource it reaches.
// Anything else — events, notifications, mail, contracts, published views, module
// secrets, self-service reaches — says nothing about roles and never narrows a tab.
var scopeResource = map[string]domain.Resource{
	"matters": domain.ResMatter, "contacts": domain.ResContact, "notes": domain.ResNote,
	"calendar": domain.ResCalendar, "time": domain.ResTime, "expenses": domain.ResExpense,
	"invoices": domain.ResInvoice, "payments": domain.ResPayment, "trust": domain.ResTrust,
	"files": domain.ResFile, "settings": domain.ResSettings, "users": domain.ResUser,
	"conflicts": domain.ResConflictReason, "reports": domain.ResBillingReport,
	"billing_reports": domain.ResBillingReport,
}

// fixedScopeRoles are the scopes whose reach is a fixed set of roles rather than a
// policy resource: the books reader is the accountant's ledger, the marketplace and
// the AI and webhook administration are the admin's, and document tender and client
// access are the firm people's work.
var fixedScopeRoles = map[string][]domain.Role{
	"books:read":          {domain.RoleAdmin, domain.RoleAccountant},
	"modules:read":        {domain.RoleAdmin},
	"modules:write":       {domain.RoleAdmin},
	"ai:admin":            {domain.RoleAdmin},
	"webhooks:read":       {domain.RoleAdmin},
	"doc_tender:read":     {domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff},
	"doc_tender:write":    {domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff},
	"client_access:read":  {domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff},
	"client_access:write": {domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff},
	"editor:run":          {domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff},
}

// scopeBearsRoles reports whether a scope says anything about which staff roles it
// opens. The silent ones are the infrastructure and self-service reaches.
func scopeBearsRoles(scope string) bool {
	if _, ok := fixedScopeRoles[scope]; ok {
		return true
	}
	noun, _, found := strings.Cut(scope, ":")
	_, mapped := scopeResource[noun]
	return found && mapped
}

// scopeAction is the policy action a scope's verb asks for; every other verb leans
// to the write side, which the accountant's read-only role never passes.
func scopeAction(verb string) domain.Action {
	switch verb {
	case "read":
		return domain.ActionRead
	case "decide":
		return domain.ActionConflictDecide
	case "approve":
		return domain.ActionApproveInvoice
	case "withdraw":
		return domain.ActionTrustWithdraw
	case "deposit":
		return domain.ActionTrustDeposit
	default:
		return domain.ActionWrite
	}
}

// rolePassesScope reports whether p passes one module scope under the firm's policy.
func rolePassesScope(scope string, p domain.Principal) bool {
	if fixed, ok := fixedScopeRoles[scope]; ok {
		for _, r := range fixed {
			if p.HasRole(r) {
				return true
			}
		}
		return false
	}
	noun, verb, _ := strings.Cut(scope, ":")
	res, ok := scopeResource[noun]
	if !ok {
		return false
	}
	return domain.Decide(p, domain.AccessInput{Resource: res, Action: scopeAction(verb), FileClass: domain.FileGeneral}).Allow
}

// capabilityRoles is the staff roles the firm's policy lets work a module: a role is
// allowed when at least one of the manifest's required role-bearing scopes passes
// Decide for it. A manifest with no role-bearing required scope opens to every
// staff role.
func capabilityRoles(m Manifest) []domain.Role {
	bearing := false
	for _, perm := range m.Permissions {
		if perm.IsRequired() && scopeBearsRoles(perm.Scope) {
			bearing = true
			break
		}
	}
	if !bearing {
		return nil
	}
	out := make([]domain.Role, 0, len(staffRoles))
	for _, role := range staffRoles {
		p := domain.Principal{UserID: scopeProbeUser, Roles: []domain.Role{role}}
		for _, perm := range m.Permissions {
			if perm.IsRequired() && scopeBearsRoles(perm.Scope) && rolePassesScope(perm.Scope, p) {
				out = append(out, role)
				break
			}
		}
	}
	if len(out) == len(staffRoles) {
		return nil // Every staff role works the module: the entry stays role-less.
	}
	return out
}

func isStaffRole(r domain.Role) bool {
	for _, sr := range staffRoles {
		if r == sr {
			return true
		}
	}
	return false
}

// homeTabRoles is the set of roles a home tab of m is open to: the union of the
// staff roles the tab's widgets declare, limited to the roles the policy lets work
// the module. Non-staff roles (such as client) are ignored because clients never
// enter the staff shell (A07). An empty intersection keeps the declared staff roles
// — the manifest speaks for the tab. nil means every staff role sees the entry.
func homeTabRoles(m Manifest, tabID string) []domain.Role {
	declared := []domain.Role{}
	targets, allNamed := false, true
	for _, w := range m.Widgets {
		if w.Target == nil || w.Target.Tab != tabID {
			continue
		}
		targets = true
		if len(w.Roles) == 0 {
			allNamed = false
			break
		}
		for _, r := range w.Roles {
			if !isStaffRole(r) {
				continue
			}
			found := false
			for _, d := range declared {
				if d == r {
					found = true
					break
				}
			}
			if !found {
				declared = append(declared, r)
			}
		}
	}
	if !targets || !allNamed || len(declared) == 0 {
		// No widget narrows the tab to staff roles: the capability answer stands
		// (nil is every staff role).
		return capabilityRoles(m)
	}
	caps := capabilityRoles(m)
	if caps == nil {
		if len(declared) == len(staffRoles) {
			return nil
		}
		return declared
	}
	out := make([]domain.Role, 0, len(declared))
	for _, r := range declared {
		for _, c := range caps {
			if r == c {
				out = append(out, r)
				break
			}
		}
	}
	if len(out) == 0 {
		return declared
	}
	if len(out) == len(staffRoles) {
		return nil
	}
	return out
}

// widgetEffectiveRoles is the staff roles allowed to see and open w: when w clicks
// through to a home tab of m, its roles are bounded by that tab's effective roles
// (homeTabRoles), so a dashboard widget never offers a link that tabPage refuses.
func widgetEffectiveRoles(m Manifest, w Widget) []domain.Role {
	if w.Target == nil || w.Target.Tab == "" {
		return w.Roles
	}
	tab, ok := m.Tab(w.Target.Tab)
	if !ok || tab.Placement != "home" {
		return w.Roles
	}
	tabRoles := homeTabRoles(m, tab.ID)
	if tabRoles == nil {
		return w.Roles
	}
	if len(w.Roles) == 0 {
		return tabRoles
	}
	out := make([]domain.Role, 0, len(w.Roles))
	for _, r := range w.Roles {
		for _, tr := range tabRoles {
			if r == tr {
				out = append(out, r)
				break
			}
		}
	}
	if len(out) == 0 {
		return tabRoles
	}
	return out
}

// badgeCacheKey is one viewer and sidebar entry for the 30-second badge cache (CORE-08).
type badgeCacheKey struct {
	module, entry, user string
}

type badgeCacheEntry struct {
	count int
	ok    bool
	until time.Time
}

var (
	badgeMu    sync.Mutex
	badgeCache = map[badgeCacheKey]badgeCacheEntry{}
)

// pruneBadgeCache drops expired badge entries under badgeMu (CORE-08).
func pruneBadgeCache(now time.Time) {
	for k, e := range badgeCache {
		if !now.Before(e.until) {
			delete(badgeCache, k)
		}
	}
}

// ClearBadgeCacheForTest empties the package badge cache (tests only).
func ClearBadgeCacheForTest() {
	badgeMu.Lock()
	badgeCache = map[badgeCacheKey]badgeCacheEntry{}
	badgeMu.Unlock()
}

// BadgeCountForTest runs the CORE-08 badge counter for module entryID as p (tests only).
func (s *Service) BadgeCountForTest(ctx context.Context, p domain.Principal, module, entryID string, m Manifest) (int, bool, error) {
	fn := s.badgeCounter(module, m)
	if fn == nil {
		return 0, false, nil
	}
	return fn(ctx, p, entryID)
}

// badgeCounter returns the AddModuleNav count hook for module: each entry with a badge
// path is fetched as the viewer with a 500 ms limit and cached 30 seconds (CORE-08).
func (s *Service) badgeCounter(module string, m Manifest) func(ctx context.Context, p domain.Principal, entryID string) (int, bool, error) {
	paths := map[string]string{}
	for _, l := range m.Sidebar {
		if l.Badge != nil && l.Badge.Path != "" {
			paths[l.ID] = l.Badge.Path
		}
	}
	if len(paths) == 0 {
		return nil
	}
	return func(ctx context.Context, p domain.Principal, entryID string) (int, bool, error) {
		path := paths[entryID]
		if path == "" {
			return 0, false, nil
		}
		key := badgeCacheKey{module: module, entry: entryID, user: string(p.UserID)}
		now := s.now()
		badgeMu.Lock()
		pruneBadgeCache(now)
		if e, ok := badgeCache[key]; ok && now.Before(e.until) {
			badgeMu.Unlock()
			return e.count, e.ok, nil
		}
		badgeMu.Unlock()
		n, ok := s.fetchBadge(ctx, p, module, path)
		badgeMu.Lock()
		pruneBadgeCache(now)
		badgeCache[key] = badgeCacheEntry{count: n, ok: ok, until: now.Add(30 * time.Second)}
		badgeMu.Unlock()
		return n, ok, nil
	}
}

// fetchBadge GETs the module badge path with a context token for p. Anything but
// {count: non-negative int} within 500 ms leaves the badge off.
func (s *Service) fetchBadge(ctx context.Context, p domain.Principal, module, path string) (int, bool) {
	ct, err := s.IssueContext(ctx, p, module, "")
	if err != nil {
		return 0, false
	}
	callCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	base, err := s.moduleBase(callCtx, module)
	if err != nil || base == "" {
		return 0, false
	}
	req, err := http.NewRequestWithContext(callCtx, http.MethodGet, stringsTrimRightSlash(base)+path, nil)
	if err != nil {
		return 0, false
	}
	req.Header.Set(ContextHeader, ct.Token)
	client := s.d.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req)
	if err != nil {
		return 0, false
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return 0, false
	}
	var body struct {
		Count *int `json:"count"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil || body.Count == nil || *body.Count < 0 {
		return 0, false
	}
	return *body.Count, true
}

func stringsTrimRightSlash(s string) string {
	for len(s) > 0 && s[len(s)-1] == '/' {
		s = s[:len(s)-1]
	}
	return s
}

// moduleBase is the in-process or runtime URL for an installed module.
func (s *Service) moduleBase(_ context.Context, module string) (string, error) {
	if s.d.Runtime == nil {
		return "", nil
	}
	return s.d.Runtime.BaseURL(module), nil
}

// InstalledModules lists every module the firm has installed, enabled or not, for the
// marketplace's flag and pull check (PRD 10.5: a disabled module is still the firm's).
func (s *Service) InstalledModules(ctx context.Context) ([]marketplace.InstalledModule, error) {
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT m.id, m.version, m.source, COALESCE(p.key_id, '')
FROM core.modules m LEFT JOIN core.module_packages p ON p.id = m.package_id WHERE m.status IN ($1, $2, $3) ORDER BY m.id`,
		StatusInstalled, StatusDisabled, StatusAwaiting)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []marketplace.InstalledModule
	for rows.Next() {
		var m marketplace.InstalledModule
		if err := rows.Scan(&m.ID, &m.Version, &m.Source, &m.KeyID); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
