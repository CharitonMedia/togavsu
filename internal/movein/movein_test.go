package movein_test

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/movein"
	"github.com/CharitonMedia/togavsu/internal/movein/madefirm"
)

func load(t *testing.T, files map[string][]byte) movein.Export {
	t.Helper()
	e := movein.Export{Staff: []string{"Dana Whitfield", "Sam Lane"}, Areas: []string{"Estate planning", "Divorce"}, Today: madefirm.Today}
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		if !movein.IsList(n) {
			e.Docs = append(e.Docs, movein.Doc{Path: n, Size: int64(len(files[n]))})
			continue
		}
		ts, err := movein.ReadList(n, files[n], nil)
		if err != nil {
			t.Fatal(n, err)
		}
		e.Tables = append(e.Tables, ts...)
	}
	return e
}

func describe(t *testing.T, f *movein.Found) {
	for _, m := range f.Matches {
		t.Logf("%s: %s sure=%v head=%v unsure=%v", m.Name(), m.List, m.ListSure, m.Head != nil, m.HeadUnsure)
		for _, c := range m.Columns {
			t.Logf("    %d %q %s -> %q sure=%v", c.Index, c.Head, c.Kind, c.Field, c.Sure)
		}
	}
	for _, q := range f.Questions {
		t.Logf("ASK %s: %s pick=%q %v", q.ID, q.Text, q.Pick, q.Options[:q.Likely])
	}
	for _, p := range f.Problems {
		t.Logf("PROBLEM money=%v %s %v", p.Money, p.Text, p.Items[:min(3, len(p.Items))])
	}
}

func answer(t *testing.T, firm madefirm.Firm, style string, q movein.Question) string {
	t.Helper()
	if v := firm.Answer(style, q); v != "" {
		return v
	}
	t.Errorf("%s: nobody at the firm was ready for %q (%s), options %v", style, q.Text, q.ID, q.Options)
	return q.Options[0].Value
}

func TestReadsAnyExport(t *testing.T) {
	firm := madefirm.Make()
	most := map[string]int{"plain": 0, "odd": 12, "bare": 14}
	for _, style := range madefirm.Styles {
		t.Run(style, func(t *testing.T) {
			e := load(t, firm.Export(style))
			said, asked := movein.Answers{}, 0
			var f *movein.Found
			for range 8 {
				if f = movein.Read(e, said, nil); len(f.Questions) == 0 {
					break
				}
				for _, q := range f.Questions {
					asked++
					said = movein.Say(said, q.ID, answer(t, firm, style, q))
				}
			}
			if testing.Verbose() || t.Failed() {
				describe(t, movein.Read(e, nil, nil))
				describe(t, f)
			}
			if got, want := f.Plan.Totals(), firm.Want(); got != want {
				t.Errorf("totals\n got %+v\nwant %+v", got, want)
			}
			if got, want := f.Plan.Old, firm.Want(); got != want {
				t.Errorf("the lists' own totals\n got %+v\nwant %+v", got, want)
			}
			if s := f.Stopped(); len(s) > 0 {
				t.Errorf("the money stopped: %+v", s)
			}
			if asked > most[style] {
				t.Errorf("%d questions, which is more than anyone wants", asked)
			}
			for i, c := range f.Plan.Cases {
				w := firm.Cases[i]
				if c.Number != w.Number || c.Name != w.Name || !strings.EqualFold(c.Area, w.Area) || c.Opened != w.Opened || c.Closed != w.Closed || c.Other != w.Other || len(c.Clients) != 1 {
					t.Errorf("case %d: %+v, want %+v", i, c, w)
				}
			}
			for i, p := range firm.People {
				g := f.Plan.People[i]
				if g.First != p.First || g.Last != p.Last || g.Birthday != p.Born || len(g.Emails) != 1 || len(g.Phones) != 1 || g.Street != p.Street || g.City != p.City || g.ZIP != p.ZIP {
					t.Errorf("person %d: %+v, want %+v", i, g, p)
				}
			}
		})
	}
}

// One client's balance differs between the report and the entries behind it, so no money
// goes in and the client is named.
func TestTrustThatDoesNotMatchStops(t *testing.T) {
	firm := madefirm.Make()
	files := firm.Export("plain")
	first := firm.People[firm.Cases[0].Person]
	was := movein.Dollars(firm.Trust[0] + 12345)
	files["trust_activity.csv"] = bytes.Replace(files["trust_activity.csv"], []byte(was), []byte(movein.Dollars(firm.Trust[0]+12345-25000)), 1)
	f := movein.Read(load(t, files), nil, nil)
	stopped := f.Stopped()
	if len(stopped) != 1 || stopped[0].ID != "trustapart" || len(stopped[0].Items) != 1 || !strings.Contains(stopped[0].Items[0], first.First+" "+first.Last) {
		t.Fatalf("stopped: %+v", stopped)
	}
	// The total at the foot of the report is held against its rows too.
	files = firm.Export("plain")
	var held int64
	for _, v := range firm.Trust {
		held += v
	}
	files["trust_account_summary.csv"] = bytes.Replace(files["trust_account_summary.csv"], []byte(movein.Dollars(held)), []byte(movein.Dollars(held+1)), 1)
	if s := movein.Read(load(t, files), nil, nil).Stopped(); len(s) != 1 || !strings.Contains(s[0].Text, "bottom") {
		t.Fatalf("stopped: %+v", s)
	}
}

// What the AI is told of a list holds none of what is in it.
func TestShapeHoldsNoValues(t *testing.T) {
	firm := madefirm.Make()
	for _, style := range madefirm.Styles {
		e := load(t, firm.Export(style))
		f := movein.Read(e, nil, nil)
		var told strings.Builder
		for _, m := range f.Matches {
			told.WriteString(m.Shape())
		}
		for _, q := range f.Questions {
			told.WriteString(q.About)
		}
		for _, m := range f.Matches {
			for _, row := range m.Rows {
				for _, v := range row {
					if len(v) > 3 && !headed(m, v) && strings.Contains(told.String(), v) {
						t.Fatalf("%s: the AI would be told %q: %s", style, v, told.String())
					}
				}
			}
		}
	}
}

func headed(m *movein.Match, v string) bool {
	return slices.ContainsFunc(m.Columns, func(c *movein.Column) bool { return strings.Contains(c.Head, v) })
}

func TestHeadingsOrNot(t *testing.T) {
	for _, c := range []struct {
		name       string
		csv        string
		head, sure bool
	}{
		{"headings", "Name,Email\nAlice Mercer,a@example.test\nJoan Ellery,j@example.test\n", true, true},
		{"a record", "Alice Mercer,a@example.test\nJoan Ellery,j@example.test\n", false, true},
		{"words alone", "Blue,Round\nRed,Square\nGreen,Flat\n", false, false},
		{"odd headings over typed columns", "Zug,Blip\nAlice Mercer,a@example.test\nJoan Ellery,j@example.test\n", true, false},
	} {
		ts, err := movein.ReadList("x.csv", []byte(c.csv), nil)
		if err != nil || len(ts) != 1 {
			t.Fatal(c.name, err)
		}
		if (ts[0].Head != nil) != c.head || ts[0].HeadUnsure == c.sure {
			t.Errorf("%s: head %v unsure %v", c.name, ts[0].Head, ts[0].HeadUnsure)
		}
	}
}

func TestAmounts(t *testing.T) {
	for in, want := range map[string]int64{"$1,234.50": 123450, "(75.10)": -7510, "-$5": -500, "12.5": 1250, "0.07": 7, "3.1000": 310, "1,000-": -100000} {
		if got, ok := movein.Cents(in); !ok || got != want {
			t.Errorf("%s: %d %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "12.345", "abc", "1.2.3"} {
		if got, ok := movein.Cents(in); ok {
			t.Errorf("%q read as %d", in, got)
		}
	}
}
