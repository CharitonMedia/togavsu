package core

import (
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// carryDeleteBlocked is whether the delete guard refuses d for p.
func carryDeleteBlocked(t *testing.T, p domain.Principal, d supCarryDetail) bool {
	t.Helper()
	b := &backups{app: &App{}}
	return carryWalledOpen(d, b.carryWalled(t.Context(), p, d))
}

// A list of history rows alone on a walled matter shows an outsider nothing, yet the
// outsider can't delete it while the rows wait; an admin the wall lets in can.
func TestCarryDeleteHistoryOnlyWalled(t *testing.T) {
	outsider := domain.Principal{UserID: "admin-1"}
	if !carryDeleteBlocked(t, outsider, carryHistoryOnlyDetail()) {
		t.Fatal("an outsider could delete a list of walled history rows")
	}
	member := domain.Principal{UserID: "someone-else"}
	if carryDeleteBlocked(t, member, carryHistoryOnlyDetail()) {
		t.Fatal("an admin on the wall couldn't delete the list")
	}
}

// A mirror row on a walled matter blocks an outsider's delete the same way.
func TestCarryDeleteMirrorRowWalled(t *testing.T) {
	d := supCarryDetail{
		supCarry:   supCarry{ID: "carry-x"},
		Items:      []supCarryItem{},
		SavedWalls: map[string]supSavedWall{"m-walled": {Users: []string{"someone-else"}}},
		HistoryRows: []supCarryHistory{
			{Key: strings.Repeat("b", 32), Table: "core.matters", Mirror: true, Matters: []string{"m-walled"}, Status: "pending"},
		},
	}
	if !carryDeleteBlocked(t, domain.Principal{UserID: "admin-1"}, d) {
		t.Fatal("an outsider could delete a list holding a walled mirror row")
	}
	if carryDeleteBlocked(t, domain.Principal{UserID: "someone-else"}, d) {
		t.Fatal("an admin on the wall couldn't delete the list")
	}
}

// Walled history and mirror rows already brought back or left out don't block, and
// neither do waiting rows on matters open to the caller.
func TestCarryDeleteDoneHistoryRowsAllowed(t *testing.T) {
	d := carryHistoryDetail()
	if carryDeleteBlocked(t, domain.Principal{UserID: "admin-1"}, d) {
		t.Fatal("applied walled history rows blocked the delete")
	}
	d.HistoryRows[0].Status, d.HistoryRows[0].Mark = "left_out", &supCarryMark{State: "left_out"}
	if carryDeleteBlocked(t, domain.Principal{UserID: "admin-1"}, d) {
		t.Fatal("a left out walled history row blocked the delete")
	}
	d.HistoryRows[1].Status, d.HistoryRows[1].Mark = "pending", nil
	if !carryDeleteBlocked(t, domain.Principal{UserID: "admin-1"}, d) {
		t.Fatal("a waiting walled mirror row beside applied rows didn't block the delete")
	}
}
