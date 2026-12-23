package core

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu"
)

func TestPGPasuSettingsMatrix(t *testing.T) {
	f := newFin(t, func(c *Config) { c.NoBackground = true })
	ctx := context.Background()
	surfaces := []pasu.Surface{pasu.KanbanInbox, pasu.Bots, pasu.Chat}
	checkDefaults := func(missingRows bool) {
		t.Helper()
		for _, surface := range surfaces {
			got := f.admin.must(http.StatusOK, "GET", "/api/v1/settings/"+string(surface), nil)
			if got.json["value"] != "true" || got.json["default"] != "true" || missingRows && got.json["configured"] != false {
				t.Fatalf("%s default (missing rows=%v): %s", surface, missingRows, got.body)
			}
		}
	}
	checkDefaults(false)
	// An existing firm has settings and other records, but none of the new keys.
	for _, surface := range surfaces {
		if _, err := f.app.Pool.ExecContext(ctx, `DELETE FROM core.settings WHERE key = $1`, string(surface)); err != nil {
			t.Fatal(err)
		}
	}
	f.restart()
	checkDefaults(true)
	if got := f.count(`SELECT count(*) FROM core.practice_areas WHERE id = $1`, f.area); got != 1 {
		t.Fatalf("reopening the existing firm retained %d practice records; want 1", got)
	}
	set := func(surface pasu.Surface, on bool) {
		t.Helper()
		f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+string(surface), map[string]any{"value": on})
	}
	check := func(mask int) {
		t.Helper()
		for bit, surface := range surfaces {
			want := mask&(1<<bit) != 0
			on, err := pasu.Enabled(ctx, f.app.Settings, surface)
			if err != nil || on != want {
				t.Fatalf("%03b %s = %v, %v; want %v", mask, surface, on, err, want)
			}
			err = pasu.Require(ctx, f.app.Settings, surface)
			var apiErr *domain.APIError
			if want && err != nil || !want && (!errors.As(err, &apiErr) || apiErr.Code != domain.CodeForbidden) {
				t.Fatalf("%03b %s admission error = %v; enabled=%v", mask, surface, err, want)
			}
		}
	}
	// Change one switch at a time; all eight states must preserve the other two.
	prior := 7
	for _, mask := range []int{7, 6, 4, 5, 1, 0, 2, 3} {
		for bit, surface := range surfaces {
			bitMask := 1 << bit
			if (mask^prior)&bitMask != 0 {
				set(surface, mask&bitMask != 0)
			}
		}
		check(mask)
		prior = mask
	}
	f.restart()
	check(prior)
	for bit, surface := range surfaces {
		got := f.admin.must(http.StatusOK, "GET", "/api/v1/settings/"+string(surface), nil)
		if got.json["value"] != strconv.FormatBool(prior&(1<<bit) != 0) {
			t.Fatalf("restart lost %s setting: %s", surface, got.body)
		}
		f.admin.must(http.StatusOK, "POST", "/api/v1/settings/"+string(surface)+"/reset", nil)
	}
	check(7)
}

func TestPGPasuSettingsAdminRESTAndMCP(t *testing.T) {
	f := newFin(t, func(c *Config) { c.NoBackground = true })
	key := string(pasu.Bots)
	path := "/api/v1/settings/" + key
	off := map[string]any{"value": false}
	f.staff.must(http.StatusForbidden, "PATCH", path, off)
	f.staff.must(http.StatusForbidden, "POST", path+"/reset", nil)
	args := map[string]any{"path": map[string]any{"setting_key": key}, "body": off}
	update := toolName(t, "PATCH", "/api/v1/settings/{setting_key}")
	denied := mcpCall(f.staff, update, args)
	if denied.code != http.StatusOK || !strings.Contains(denied.body, `"isError":true`) {
		t.Fatalf("staff MCP change was not denied: %d %s", denied.code, denied.body)
	}
	const audit = `SELECT count(*) FROM core.audit_log WHERE entity='setting' AND entity_id=$1 AND field='value'`
	if got := f.count(audit, key); got != 0 {
		t.Fatalf("denied writes recorded %d changes", got)
	}
	f.admin.must(http.StatusBadRequest, "PATCH", path, map[string]any{"value": "not a boolean"})
	ok := mcpCall(f.admin, update, args)
	if ok.code != http.StatusOK || strings.Contains(ok.body, `"isError":true`) {
		t.Fatalf("admin MCP change failed: %d %s", ok.code, ok.body)
	}
	if got := f.admin.must(http.StatusOK, "GET", path, nil); got.json["value"] != "false" || got.json["configured"] != true {
		t.Fatalf("MCP change not visible via REST: %s", got.body)
	}
	page := f.admin.must(http.StatusOK, "GET", "/admin?tab=ai", nil).body
	for _, surface := range []pasu.Surface{pasu.KanbanInbox, pasu.Bots, pasu.Chat} {
		_, rest, found := strings.Cut(page, `<article id="s-`+string(surface)+`"`)
		row, _, closed := strings.Cut(rest, "</article>")
		want := "true"
		if surface == pasu.Bots {
			want = "false"
		}
		if !found || !closed || !strings.Contains(row, `name="`+string(surface)+`:value"`) ||
			!strings.Contains(row, `<option value="`+want+`" selected>`) {
			t.Fatalf("admin page does not show the current %s switch", surface)
		}
	}
	f.admin.must(http.StatusOK, "POST", path+"/reset", nil)
	got := f.admin.must(http.StatusOK, "GET", path, nil)
	if got.json["value"] != "true" || got.json["configured"] != false {
		t.Fatalf("reset did not remove the explicit override: %s", got.body)
	}
	if got := f.count(audit, key); got != 2 {
		t.Fatalf("change and reset recorded %d audit rows; want 2", got)
	}
	for _, change := range [][2]string{{"true", "false"}, {"false", "true"}} {
		if got := f.count(audit+" AND actor_id=$2 AND old_value=$3 AND new_value=$4", key, f.adminID, change[0], change[1]); got != 1 {
			t.Fatalf("admin audit rows for %s -> %s = %d; want 1", change[0], change[1], got)
		}
	}
}
