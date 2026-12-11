package supervisor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Wall versions: who can see a matter, as one short value.
//
// The core walls carry-over work by the matter walls it reads when the admin opens the
// list, and the supervisor writes the chosen work later, once the cores have stopped.
// Staff can change a wall in between. The version of a matter's wall is a hash of every
// live row that walls it: practice_records rows of kind "wall" whose document names the
// matter (the rows the core loads its walls from), and core.matter_walls rows on it. The
// detail lists the version of every matter its items name; the core sends back the
// versions it checked walls against, and a bring-back compares them when it chooses its
// items and again once the cores have stopped.

// carryWallVersion is the version of one matter's wall rows: the first 16 hex digits
// of SHA-256 over the rows, sorted. A matter with no wall rows has the version of none.
func carryWallVersion(rows []string) string {
	rows = append([]string(nil), rows...)
	sort.Strings(rows)
	h := sha256.New()
	for _, r := range rows {
		h.Write([]byte(r))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// carryItemMatters are the matters whose walls decide who may bring the item back: the
// matter it names, the matter it had before (or the other side of a link), every other
// matter its saved and restored rows name or reach (Matters; a set saved before Matters
// was kept has MatterID and MatterFrom alone), and every matter it belongs to now
// (carryMattersNow).
func carryItemMatters(it CarryItem, nows []string) []string {
	var out []string
	for _, m := range slices.Concat([]string{it.MatterID, it.MatterFrom}, it.Matters, nows) {
		if m != "" && !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	return out
}

// carryUniq sorts the names and drops repeats and empty ones.
func carryUniq(names []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range names {
		if n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// carryWallTable is a live table that holds wall rows, as WallVersions reads it.
type carryWallTable struct {
	rel carryRel
	// practice is set for practice_records: rows of kind "wall", their matter read from
	// the document. Otherwise the table is matter_walls, its matter in matter_id.
	practice bool
}

// carryWallTables are the live tables that hold wall rows and have the columns read.
func carryWallTables(rels map[string]carryRel) []carryWallTable {
	var names []string
	for name := range rels {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []carryWallTable
	for _, name := range names {
		r := rels[name]
		has := func(cols ...string) bool {
			for _, c := range cols {
				if _, ok := r.column(c); !ok {
					return false
				}
			}
			return true
		}
		switch {
		case r.Name == "practice_records" && has("kind", "id", "body"):
			out = append(out, carryWallTable{rel: r, practice: true})
		case r.Name == "matter_walls" && has("matter_id"):
			out = append(out, carryWallTable{rel: r})
		}
	}
	return out
}

// buildCarryWalls is the read of every wall row, in one read-only snapshot. Each line
// is the matter column (practice_records: the id and the document, whose matter the
// caller reads) and the whole row as text. It names no value from outside the database.
func buildCarryWalls(tables []carryWallTable) (script, marker string, err error) {
	if marker, err = carryMarker(); err != nil {
		return "", "", err
	}
	var s strings.Builder
	s.WriteString(carrySession)
	s.WriteString("BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;\n")
	for i, t := range tables {
		fmt.Fprintf(&s, "\\echo %s %d\n", marker, i)
		if t.practice {
			fmt.Fprintf(&s, "COPY (SELECT carry_t.id::text, carry_t.body::text, carry_t::text FROM %s AS carry_t WHERE carry_t.kind::text = 'wall') TO STDOUT;\n", t.rel.only())
		} else {
			fmt.Fprintf(&s, "COPY (SELECT carry_t.matter_id::text, carry_t::text FROM %s AS carry_t) TO STDOUT;\n", t.rel.only())
		}
	}
	fmt.Fprintf(&s, "\\echo %s end\n", marker)
	s.WriteString("COMMIT;\n")
	return s.String(), marker, nil
}

// carryWallRows sorts the lines buildCarryWalls read by matter: each a table name and
// the row text, so a row of one table never reads as a row of another.
func carryWallRows(tables []carryWallTable, blocks [][]string) (map[string][]string, error) {
	out := map[string][]string{}
	for i, t := range tables {
		for _, line := range blocks[i] {
			if t.practice {
				f, err := carryFields(line, 3)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", t.rel.full(), err)
				}
				body := ""
				if f[1] != CarryNull {
					body = carryUnescape(f[1])
				}
				m := carryBodyField(func(c string) string {
					if c == "body" {
						return body
					}
					return ""
				}, "matter_id", "MatterID")
				if m != "" {
					out[m] = append(out[m], t.rel.full()+"\x00"+f[0]+"\x00"+f[2])
				}
				continue
			}
			f, err := carryFields(line, 2)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", t.rel.full(), err)
			}
			if f[0] == CarryNull {
				continue
			}
			m := carryUnescape(f[0])
			out[m] = append(out[m], t.rel.full()+"\x00"+f[1])
		}
	}
	return out, nil
}

// WallVersions returns the wall version of each matter: the schema is read as the admin,
// then the rows of the core's wall tables in one snapshot as the core's role, and those
// of a module's in a session signed in as the module. Every wall row is read and sorted
// by matter here, so no matter id goes into the SQL.
func (p PsqlCarry) WallVersions(ctx context.Context, matters []string) (map[string]string, error) {
	out := make(map[string]string, len(matters))
	if len(matters) == 0 {
		return out, nil
	}
	rels, me, err := p.schema(ctx)
	if err != nil {
		return nil, err
	}
	rows := map[string][]string{}
	if tables := carryWallTables(rels); len(tables) > 0 {
		var all []carryRel
		for _, t := range tables {
			all = append(all, t.rel)
		}
		o, err := p.owners(ctx, me, all)
		if err != nil {
			return nil, err
		}
		// The read casts live values to text, and a module can define a cast for a type
		// it owns, so a module's wall table is read in a session signed in as the module,
		// and every other in one logged in as the core's role (runAs), never as the admin.
		byOwner := map[string][]carryWallTable{}
		var owners []string
		for _, t := range tables {
			who := o.reader(t.rel)
			if _, ok := byOwner[who]; !ok {
				owners = append(owners, who)
			}
			byOwner[who] = append(byOwner[who], t)
		}
		sort.Strings(owners)
		for _, who := range owners {
			part := byOwner[who]
			script, marker, err := buildCarryWalls(part)
			if err != nil {
				return nil, err
			}
			stdout, stderr, err := p.runAs(ctx, o, who, script)
			if err != nil {
				return nil, fmt.Errorf("carry-over walls: psql: %w: %s", err, carryPsqlError(stderr))
			}
			blocks, err := carrySplit(stdout, marker, len(part))
			if err != nil {
				return nil, err
			}
			got, err := carryWallRows(part, blocks)
			if err != nil {
				return nil, err
			}
			for m, r := range got {
				rows[m] = append(rows[m], r...)
			}
		}
	}
	for _, m := range matters {
		out[m] = carryWallVersion(rows[m])
	}
	return out, nil
}
