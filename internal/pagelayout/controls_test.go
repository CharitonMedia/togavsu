package pagelayout

import "testing"

func TestControlsUseVisibleNeighbors(t *testing.T) {
	a := Arrangement{Base: "/pages/day", Back: "/day", Panels: []Placed{
		{Panel: Panel{ID: "a"}}, {Panel: Panel{ID: "hidden", Hidden: true}},
		{Panel: Panel{ID: "b", Title: "B"}}, {Panel: Panel{ID: "c"}},
	}}
	col := a.In("", false, false)
	c := a.Controls(col[1], 1, col, "token")
	if c.Top || c.End || c.Up().Past != "a" || c.Down().Past != "c" {
		t.Fatalf("wrong neighbors: %+v", c)
	}
	if got := c.Hide(); got != (PanelOp{Base: a.Base, Back: a.Back, CSRF: "token", ID: "b", Title: "B", Op: "hide", Label: "Hide"}) {
		t.Fatalf("hide form: %+v", got)
	}
	if c.Move().Op != "side" || c.Show().Op != "show" {
		t.Fatal("wrong main column actions")
	}
	side := []Placed{{Panel: Panel{ID: "d", Side: true}}}
	only := a.Controls(side[0], 0, side, "token")
	if !only.Top || !only.End || only.Move().Op != "main" {
		t.Fatalf("single side panel: %+v", only)
	}
}
