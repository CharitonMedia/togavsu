package db

import "fmt"

// MigrationRange is a block of schema_migrations versions reserved for one task.
// Core rows use owner "core". The task name is who may add a version, not the owner column.
type MigrationRange struct {
	Task string
	Min  int
	Max  int
}

// MigrationRanges is the shared allocation. Versions outside these blocks are rejected.
func MigrationRanges() []MigrationRange {
	return []MigrationRange{
		{Task: "contracts", Min: 1, Max: 99},
		{Task: "identity", Min: 100, Max: 199},
		{Task: "practice", Min: 200, Max: 299},
		{Task: "billing", Min: 300, Max: 399},
		{Task: "trust", Min: 400, Max: 499},
		{Task: "calendar", Min: 500, Max: 599},
		{Task: "files", Min: 600, Max: 699},
		{Task: "editor", Min: 700, Max: 799},
		{Task: "doc-tender", Min: 800, Max: 899},
		{Task: "ui", Min: 900, Max: 999},
		{Task: "modules", Min: 1000, Max: 1099},
		{Task: "marketplace", Min: 1100, Max: 1199},
		{Task: "release", Min: 1200, Max: 1299},
		{Task: "module-core", Min: 1300, Max: 1399},
		{Task: "core-update-2a", Min: 1400, Max: 1449},
		{Task: "core-update-2b", Min: 1450, Max: 1499},
		{Task: "core-update-2c", Min: 1500, Max: 1549},
		{Task: "core-update-2d", Min: 1550, Max: 1599},
		{Task: "core-update-2g", Min: 1600, Max: 1649},
		{Task: "core-update-2h", Min: 1650, Max: 1699},
		{Task: "core-update-2i", Min: 1700, Max: 1749},
		{Task: "alpha-setupcode", Min: 1750, Max: 1799},
		{Task: "alpha-lawpay", Min: 1800, Max: 1849},
		{Task: "alpha-release", Min: 1850, Max: 1899},
		{Task: "marketplace-safety-core", Min: 1900, Max: 1949},
		{Task: "alpha-field-key", Min: 1990, Max: 1999},
		{Task: "alpha-doc-tender", Min: 2000, Max: 2049},
		{Task: "page-layouts", Min: 2050, Max: 2099},
		{Task: "admin-settings", Min: 2100, Max: 2149},
		{Task: "intake-portal-invite", Min: 2150, Max: 2199},
		{Task: "b3-cu3", Min: 2200, Max: 2219},
		{Task: "b3-pln-plans", Min: 2220, Max: 2239},
		{Task: "b3-cal-core", Min: 2260, Max: 2279},
		{Task: "b3-trc-ledger", Min: 2280, Max: 2289},
		{Task: "b3-trc-match", Min: 2290, Max: 2299},
		{Task: "b3-trc-signoff", Min: 2300, Max: 2309},
		{Task: "b3-integration", Min: 2310, Max: 2319},
		{Task: "b3-file-records", Min: 2320, Max: 2329},
		{Task: "smtp-security-upgrade", Min: 2350, Max: 2359},
		{Task: "b3-pln-autopay", Min: 2360, Max: 2379},
		{Task: "module-data-backups", Min: 2380, Max: 2389},
		{Task: "carry-over", Min: 2390, Max: 2399},
		{Task: "module-isolation", Min: 2400, Max: 2409},
		{Task: "court-calendaring", Min: 2410, Max: 2419},
		// 2420 continues page-layouts. 2051 is below installs that have already applied
		// 2412, and goose refuses a lower version that arrives later. 2413-2419 stay
		// with court-calendaring.
		{Task: "page-layouts", Min: 2420, Max: 2429},
		{Task: "d2-core-hooks", Min: 2430, Max: 2439},
		{Task: "open-matter-access", Min: 2440, Max: 2449},
		{Task: "optional-decision-model", Min: 2460, Max: 2469},
		{Task: "pasu-task-core", Min: 2470, Max: 2479},
		{Task: "pasu-assistant", Min: 2480, Max: 2489},
		{Task: "import-record-provenance", Min: 2500, Max: 2509},
		{Task: "import-financial-history", Min: 2510, Max: 2519},
		{Task: "matter-fields", Min: 2520, Max: 2529},
		{Task: "core-document-types", Min: 2530, Max: 2539},
		{Task: "invoice-history-dates", Min: 2540, Max: 2549},
		{Task: "people-matters", Min: 2550, Max: 2559},
		{Task: "billing-time-rows", Min: 2560, Max: 2569},
		{Task: "audit-log-paging", Min: 2570, Max: 2579},
		{Task: "firm-only-files-not-shared", Min: 2580, Max: 2589},
		{Task: "d08-ai-call-pricing", Min: 2590, Max: 2599},
		// 2600 continues Doc Tender. 2004 is below installs that have already applied
		// 2590, and goose refuses a lower version that arrives later.
		{Task: "f09-doc-tender-skipped", Min: 2600, Max: 2609},
		// 2620 continues trust. 400-499 is below installs that have already applied
		// 2600, and goose refuses a lower version that arrives later.
		{Task: "a05-future-trust-reversals", Min: 2620, Max: 2629},
		// The startup columns must follow both trust migrations on existing installations.
		{Task: "b03-module-startup", Min: 2630, Max: 2639},
		// 2640 continues Pasu tasks. 2471 is below installs that have already applied
		// 2630, and goose refuses a lower version that arrives later.
		{Task: "pasu-task-progress", Min: 2640, Max: 2649},
		// 2650 continues the calendar. 500-599 and 1260-1279 are below installs that have
		// already applied 2641, and goose refuses a lower version that arrives later.
		{Task: "calendar-event-delete", Min: 2650, Max: 2659},
	}
}

// ValidateMigrationVersions checks that ranges do not overlap and each migration sits in one range.
func ValidateMigrationVersions(ms []Migration) error {
	ranges := MigrationRanges()
	for i, a := range ranges {
		if a.Min < 1 || a.Min > a.Max || a.Task == "" {
			return fmt.Errorf("%w: bad range %s", ErrVersion, a.Task)
		}
		for _, b := range ranges[i+1:] {
			if a.Max >= b.Min && b.Max >= a.Min {
				return fmt.Errorf("%w: %s overlaps %s", ErrVersion, a.Task, b.Task)
			}
		}
	}
	for _, m := range ms {
		hits := 0
		for _, r := range ranges {
			if m.Version >= r.Min && m.Version <= r.Max {
				hits++
			}
		}
		if hits != 1 {
			return fmt.Errorf("%w: version %d is outside the allocated ranges", ErrVersion, m.Version)
		}
	}
	return nil
}

// TaskForVersion returns the task that owns a version number.
func TaskForVersion(version int) (string, bool) {
	for _, r := range MigrationRanges() {
		if version >= r.Min && version <= r.Max {
			return r.Task, true
		}
	}
	return "", false
}
