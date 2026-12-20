package core

import (
	"context"
	"slices"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// rolePageLayoutMigration is the additive role-page layout migration. It sits above
// the migration head on the reviewed base (2412). 2413-2419 belong to court-calendaring.
const rolePageLayoutMigration = 2420

// The previous core reads and writes home with these statements. They must keep working
// after the migration, including while that core is still serving.
const (
	oldRoleRead  = `SELECT widgets, updated_at, updated_by FROM role_layouts WHERE role = $1`
	oldRoleWrite = `INSERT INTO role_layouts (role, updated_at, updated_by, widgets) VALUES ($1, $2, $3, $4)
		ON CONFLICT (role) DO UPDATE SET updated_at = excluded.updated_at, updated_by = excluded.updated_by, widgets = excluded.widgets`
)

// TestRolePageLayoutUpgradeKeepsHomeContract starts from the migrations an install at
// the reviewed base already has, with a home role default already saved, then runs the
// production migrator. The old home statements still read and write that row, and the
// new code stores other pages beside it.
func TestRolePageLayoutUpgradeKeepsHomeContract(t *testing.T) {
	ctx := context.Background()
	adminDSN := testDSN(t)
	dsn := testkit.AppRole(t, adminDSN)
	plain, err := db.OpenPostgres(adminDSN, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = plain.Close() })
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	var before []db.Migration
	var want []int
	for _, m := range ms {
		if m.Version < rolePageLayoutMigration {
			before = append(before, m)
		} else {
			want = append(want, m.Version)
		}
	}
	if !slices.ContainsFunc(before, func(m db.Migration) bool { return m.Version == 2412 }) {
		t.Fatal("baseline must include the reviewed base through migration 2412")
	}
	slices.Sort(want)
	if !slices.Equal(want, []int{rolePageLayoutMigration, 2440, 2450, 2451, 2460}) {
	if !slices.Equal(want, []int{rolePageLayoutMigration, 2440, 2441, 2450, 2451}) {
		t.Fatalf("upgrade should apply role page layouts at %d and portable provenance migrations, got %v", rolePageLayoutMigration, want)
	}
	pool, err := db.OpenPostgres(dsn, "core")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	var app string
	if err := pool.QueryRowContext(ctx, "SELECT current_user").Scan(&app); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ApplySealed(ctx, plain, app, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: before}); err != nil {
		t.Fatal(err)
	}
	const homeWidgets = `[{"widget_id":"upcoming-deadlines","x":0,"y":0,"w":6,"h":4}]`
	if _, err := pool.ExecContext(ctx, oldRoleWrite, "staff", int64(10), "admin-user", homeWidgets); err != nil {
		t.Fatalf("preexisting home default: %v", err)
	}

	applied, err := MigrateSealedVersions(ctx, dsn, testkit.AdminURL(t))
	if err != nil || !slices.Equal(applied, want) {
		t.Fatalf("upgrade applied %v, expected %v: %v", applied, want, err)
	}
	again, err := MigrateSealedVersions(ctx, dsn, testkit.AdminURL(t))
	if err != nil || len(again) != 0 {
		t.Fatalf("second upgrade applied %v: %v", again, err)
	}

	var widgets, by string
	var at int64
	if err := pool.QueryRowContext(ctx, oldRoleRead, "staff").Scan(&widgets, &at, &by); err != nil || widgets != homeWidgets || by != "admin-user" {
		t.Fatalf("old home read after upgrade: %q %q %v", widgets, by, err)
	}
	const updated = `[{"widget_id":"my-time","x":0,"y":0,"w":4,"h":3}]`
	if _, err := pool.ExecContext(ctx, oldRoleWrite, "staff", int64(11), "admin-user", updated); err != nil {
		t.Fatalf("old home write after upgrade: %v", err)
	}
	store := dashboard.PG{DB: pool}
	got, ok, err := store.RoleLayout(ctx, domain.RoleStaff, dashboard.HomePage)
	if err != nil || !ok || len(got.Widgets) != 1 || got.Widgets[0].WidgetID != "my-time" {
		t.Fatalf("new home read of the old write: %+v %v %v", got, ok, err)
	}
	if err := store.PutRoleLayout(ctx, dashboard.RoleLayout{
		Role: domain.RoleStaff, Page: "matter-files", UpdatedBy: "admin-user",
		Widgets: []dashboard.LayoutWidget{{WidgetID: "files", X: 0, Y: 0, W: 8, H: 1}},
	}); err != nil {
		t.Fatalf("new page write: %v", err)
	}
	var rows int
	if err := pool.QueryRowContext(ctx, `SELECT count(*) FROM role_layouts WHERE role = 'staff'`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("old table rows for staff: %d %v", rows, err)
	}
	if err := pool.QueryRowContext(ctx, oldRoleRead, "staff").Scan(&widgets, &at, &by); err != nil || widgets != updated {
		t.Fatalf("old home read saw another page: %q %v", widgets, err)
	}
	page, ok, err := store.RoleLayout(ctx, domain.RoleStaff, "matter-files")
	if err != nil || !ok || page.Page != "matter-files" || len(page.Widgets) != 1 || page.Widgets[0].WidgetID != "files" {
		t.Fatalf("new page read: %+v %v %v", page, ok, err)
	}
	home, ok, err := store.RoleLayout(ctx, domain.RoleStaff, "")
	if err != nil || !ok || home.Widgets[0].WidgetID != "my-time" {
		t.Fatalf("home changed by the page write: %+v %v %v", home, ok, err)
	}
	var key string
	if err := pool.QueryRowContext(ctx, `SELECT a.attname FROM pg_index i
		JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY (i.indkey)
		WHERE i.indrelid = 'role_layouts'::regclass AND i.indisprimary`).Scan(&key); err != nil || key != "role" {
		t.Fatalf("role_layouts primary key is %q %v", key, err)
	}
}
