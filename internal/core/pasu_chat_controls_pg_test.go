package core

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/harness"
)

func TestPGPasuChatControls(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	peer, peerID := enrollUser(t, d.app, d.srv.URL, d.admin, "Synthetic controls peer", "chat-controls@firm.example", domain.RoleStaff)
	const base, defaults = "/api/v1/pasu/chat/conversations", "/api/v1/pasu/chat/defaults"

	first := d.staff.must(http.StatusOK, "GET", defaults, nil).json
	if first["firm_system_prompt"] != "" || first["system_prompt"] != "" || first["built_in_system_prompt"] == "" || first["can_edit_firm"] != false {
		t.Fatalf("nothing was set, yet: %v", first)
	}
	d.acct.must(http.StatusForbidden, "GET", defaults, nil)
	d.staff.must(http.StatusForbidden, "PUT", defaults+"/firm", map[string]any{"system_prompt": "Staff rules"})
	d.admin.must(http.StatusOK, "PUT", defaults+"/firm", map[string]any{"system_prompt": " Cite Missouri law. "})
	d.staff.must(http.StatusOK, "PUT", defaults, map[string]any{"system_prompt": "Answer briefly.", "settings": map[string]any{"temperature": 0.7, "seed": 7}})
	for _, bad := range []map[string]any{
		{"settings": map[string]any{"temperature": 9}}, {"settings": map[string]any{"color": "red"}}, {"system_prompt": strings.Repeat("a", domain.PasuChatSystemPromptMaxChars+1)},
	} {
		if code := d.staff.do("PUT", defaults, bad).code; code < 400 || code >= 500 {
			t.Fatalf("%.60v answered %d", bad, code)
		}
	}
	mine := d.staff.must(http.StatusOK, "GET", defaults, nil).json
	if mine["firm_system_prompt"] != "Cite Missouri law." || mine["system_prompt"] != "Answer briefly." || mine["settings"].(map[string]any)["temperature"] != 0.7 {
		t.Fatalf("saved %v", mine)
	}
	if theirs := peer.must(http.StatusOK, "GET", defaults, nil); strings.Contains(theirs.body, "Answer briefly.") || !strings.Contains(theirs.body, "Cite Missouri law.") {
		t.Fatalf("a colleague reads %s", theirs.body)
	}

	ask := func(id string) (string, harness.Settings) {
		t.Helper()
		rows, err := d.app.pasuChatRows()
		if err != nil {
			t.Fatal(err)
		}
		rec, found, err := rows.getConv(context.Background(), domain.ID(id))
		if err != nil || !found {
			t.Fatal(found, err)
		}
		system, set, err := d.app.pasuChatTuning(context.Background(), rec)
		if err != nil {
			t.Fatal(err)
		}
		return system, set
	}
	plain := str(t, d.staff.must(http.StatusCreated, "POST", base, map[string]any{}).json, "id")
	if system, set := ask(plain); system != "Cite Missouri law.\n\nAnswer briefly." || *set.Temperature != 0.7 {
		t.Fatalf("asked with %q %+v", system, set)
	}
	own := d.staff.must(http.StatusCreated, "POST", base, map[string]any{"system_prompt": "You are a proofreader.", "settings": map[string]any{"temperature": 0}}).json
	id := str(t, own, "id")
	if system, set := ask(id); system != "Cite Missouri law.\n\nYou are a proofreader." || *set.Temperature != 0 || *set.Seed != 7 {
		t.Fatalf("asked with %q %+v", system, set)
	}
	// Changing one leaves the other, keeps the chat's place, and a stale page can't undo it.
	changed := d.staff.must(http.StatusOK, "PATCH", base+"/"+id, map[string]any{"version": own["version"], "settings": map[string]any{"top_p": 0.5}}).json
	if changed["system_prompt"] != "You are a proofreader." || changed["updated_at"] != own["updated_at"] || changed["settings"].(map[string]any)["temperature"] != nil {
		t.Fatalf("changed to %v", changed)
	}
	d.staff.must(http.StatusConflict, "PATCH", base+"/"+id, map[string]any{"version": own["version"], "system_prompt": ""})
	d.staff.must(http.StatusOK, "PATCH", base+"/"+id, map[string]any{"version": changed["version"], "system_prompt": "", "visibility": "shared"})
	if system, _ := ask(id); system != "Cite Missouri law.\n\nAnswer briefly." {
		t.Fatalf("clearing it asks with %q", system)
	}
	// How a chat is asked is its owner's, even when the chat is shared.
	d.staff.must(http.StatusCreated, "POST", base+"/"+id+"/shares", map[string]any{"user_id": string(peerID)})
	if seen := peer.must(http.StatusOK, "GET", base+"/"+id, nil); seen.json["settings"] != nil || seen.json["system_prompt"] != nil {
		t.Fatalf("a colleague reads %s", seen.body)
	}
}
