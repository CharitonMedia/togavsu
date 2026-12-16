//go:build integration

package supervisor

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A disabled module's login is off, so Togavsu can't sign in as it to read its table.
// Rows still reads the core's records and names only the module's items as unread.
func TestCarryRowsModuleLoginOffLeavesOthersRead(t *testing.T) {
	admin, db, mod := carryStagedDB(t, "carry_test_unread")
	ctx := context.Background()
	sql := `SET ROLE ` + db.App + `;
INSERT INTO core.notes VALUES ('n1', 'note n1');
SET ROLE ` + mod + `;
INSERT INTO mod_w.items VALUES ('x', 'one', 'm1');
RESET ROLE;
ALTER ROLE ` + mod + ` NOLOGIN;`
	if err := ApplyCommand(admin.bin(), admin.URL)(ctx, strings.NewReader(sql)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = psqlExec(context.Background(), admin.bin(), admin.URL, "ALTER ROLE "+mod+" LOGIN") })
	note := carryStagedNote("n1")
	item := carryStagedItem("x", "one", "m1")
	rows, err := db.Rows(ctx, []CarryItem{note, item})
	var unread *CarryUnreadError
	if !errors.As(err, &unread) {
		t.Fatalf("err = %v", err)
	}
	if len(unread.Items) != 1 || unread.Items[item.Key] != carryModuleOffReason {
		t.Fatalf("unread %v", unread.Items)
	}
	if got := strings.Join(rows[note.Key], ","); got != "n1,note n1" {
		t.Fatalf("note row %q", got)
	}
	if _, ok := rows[item.Key]; ok {
		t.Fatal("the module's row reads as found")
	}
	// With the login on again, everything reads.
	if err := psqlExec(ctx, admin.bin(), admin.URL, "ALTER ROLE "+mod+" LOGIN"); err != nil {
		t.Fatal(err)
	}
	rows, err = db.Rows(ctx, []CarryItem{note, item})
	if err != nil || len(rows) != 2 {
		t.Fatalf("%v %v", rows, err)
	}
}
