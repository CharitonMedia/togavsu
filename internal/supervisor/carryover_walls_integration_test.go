//go:build integration

package supervisor

import (
	"context"
	"testing"
)

// WallVersions reads every wall row of a matter, from practice_records documents and
// matter_walls rows, and a version changes only when a wall row on that matter does.
func TestCarryWallVersionsReadsLiveWalls(t *testing.T) {
	c, exec := carryTestDB(t)
	exec(`DROP SCHEMA IF EXISTS carry_test_walls CASCADE;
CREATE SCHEMA carry_test_walls;
CREATE TABLE carry_test_walls.practice_records (kind text NOT NULL, id text NOT NULL, seq bigint NOT NULL, body text NOT NULL, PRIMARY KEY (kind, id));
CREATE TABLE carry_test_walls.matter_walls (id text PRIMARY KEY, matter_id text NOT NULL, user_id text NOT NULL);
INSERT INTO carry_test_walls.practice_records VALUES
  ('wall', 'w1', 1, '{"ID":"w1","MatterID":"mw-1","UserID":"u1"}'),
  ('wall', 'w2', 2, '{"id":"w2","matter_id":"mw-2","user_id":"u1"}'),
  ('matter', 'mw-1', 3, '{"ID":"mw-1","Name":"Smith"}'),
  ('wall', 'w3', 4, E'not json\twith a tab'),
  ('wall', 'w4', 5, E'{"MatterID":"mw''\\\\x","UserID":"u2"}');
INSERT INTO carry_test_walls.matter_walls VALUES ('mwr1', 'mw-3', 'u1');`)
	t.Cleanup(func() { exec("DROP SCHEMA IF EXISTS carry_test_walls CASCADE;") })
	ctx := context.Background()
	matters := []string{"mw-1", "mw-2", "mw-3", "mw-none", `mw'\x`}
	read := func() map[string]string {
		t.Helper()
		v, err := c.WallVersions(ctx, matters)
		if err != nil {
			t.Fatal(err)
		}
		if len(v) != len(matters) {
			t.Fatalf("versions %v", v)
		}
		return v
	}
	none := carryWallVersion(nil)
	v1 := read()
	if v1["mw-none"] != none {
		t.Fatalf("a matter with no walls: %v", v1)
	}
	for _, m := range []string{"mw-1", "mw-2", "mw-3", `mw'\x`} {
		if v1[m] == none {
			t.Fatalf("%s reads as unwalled: %v", m, v1)
		}
	}
	if again := read(); again["mw-1"] != v1["mw-1"] || again["mw-3"] != v1["mw-3"] {
		t.Fatalf("versions changed with no write: %v %v", v1, again)
	}

	// A write to a row that isn't a wall leaves every version alone.
	exec(`UPDATE carry_test_walls.practice_records SET body = '{"ID":"mw-1","Name":"Jones"}' WHERE kind = 'matter';`)
	if v := read(); v["mw-1"] != v1["mw-1"] {
		t.Fatalf("a matter row changed its wall version: %v %v", v1, v)
	}
	// A wall row changed, added or deleted changes its matter's version alone.
	exec(`UPDATE carry_test_walls.practice_records SET body = '{"ID":"w1","MatterID":"mw-1","UserID":"u2"}' WHERE id = 'w1';`)
	v2 := read()
	if v2["mw-1"] == v1["mw-1"] || v2["mw-2"] != v1["mw-2"] || v2["mw-3"] != v1["mw-3"] {
		t.Fatalf("after a wall change: %v %v", v1, v2)
	}
	exec(`INSERT INTO carry_test_walls.matter_walls VALUES ('mwr2', 'mw-2', 'u2');
DELETE FROM carry_test_walls.matter_walls WHERE id = 'mwr1';`)
	v3 := read()
	if v3["mw-2"] == v2["mw-2"] || v3["mw-3"] != none || v3["mw-1"] != v2["mw-1"] {
		t.Fatalf("after matter_walls writes: %v %v", v2, v3)
	}
	// Moving a wall row to another matter changes both.
	exec(`UPDATE carry_test_walls.practice_records SET body = '{"id":"w2","matter_id":"mw-1","user_id":"u1"}' WHERE id = 'w2';`)
	v4 := read()
	if v4["mw-1"] == v3["mw-1"] || v4["mw-2"] == v3["mw-2"] {
		t.Fatalf("after a wall row moved: %v %v", v3, v4)
	}

	if v, err := c.WallVersions(ctx, nil); err != nil || len(v) != 0 {
		t.Fatalf("%v %v", v, err)
	}
}
