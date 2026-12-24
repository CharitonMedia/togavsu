package core

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// A client's timeline shows that a file was shared, firm-only mark or not, and the
// client's own downloads. It shows nothing about versions, renames, statuses or staff
// downloads, and nothing about a file that isn't shared.
func TestClientTimelineShowsSharingNotHistoryPG(t *testing.T) {
	x := newExt(t)
	ctx := context.Background()
	matter, contact := x.matter("Client timeline", "timeline@client.example", nil)
	_, user := testkit.EnrollUser(t, x.app.Identity, x.srv.URL, x.admin.kit(), "Tia Client", "timeline.user@client.example", domain.ID(contact), domain.RoleClient)
	client := domain.Principal{UserID: user, Roles: []domain.Role{domain.RoleClient}, Source: domain.SourceUI}
	sees := func(p domain.Principal) string {
		t.Helper()
		rows, err := x.app.Practice.Timeline(ctx, p, domain.ID(matter))
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rows {
			if r.RecordType == "file" {
				out = append(out, r.Summary)
			}
		}
		return strings.Join(out, "\n")
	}
	f := x.upload(x.atty, matter, "terms-draft.txt", "text/plain", []byte("first"), map[string]any{"attorney_only": true})
	id := str(t, f, "id")
	path := "/api/v1/files/" + id
	if got := sees(client); got != "" {
		t.Fatalf("an unshared file shows the client:\n%s", got)
	}
	x.atty.must(http.StatusOK, "PATCH", path, map[string]any{"shared_with_client": true})
	if got := sees(client); got != "Shared terms-draft.txt with the client" {
		t.Fatalf("after sharing a firm-only file the client sees:\n%s", got)
	}

	// What staff do to it afterwards stays the firm's.
	x.atty.must(http.StatusOK, "POST", path+"/status", map[string]any{"status": "final"})
	x.atty.must(http.StatusOK, "PATCH", path, map[string]any{"attorney_only": false})
	v, err := x.app.Files.SaveVersion(ctx, x.principal(x.atty), domain.ID(id), strings.NewReader("second"), 6, files.SaveOptions{How: "upload", Note: "partner edits"})
	if err != nil {
		t.Fatal(err)
	}
	x.download(x.atty, id, string(v.ID))
	x.atty.must(http.StatusOK, "POST", path+"/rename", map[string]any{"name": "terms-final.txt"})
	if got := sees(client); got != "Shared terms-draft.txt with the client" {
		t.Fatalf("the client sees the firm's changes:\n%s", got)
	}
	if got := sees(x.principal(x.staff)); !strings.Contains(got, "Saved version 2") || !strings.Contains(got, "Changed name") {
		t.Fatalf("staff lost events:\n%s", got)
	}
	// Rows written before this rule carry the client-visible mark; they stay hidden too.
	if _, err := x.superuser().Exec(`UPDATE core.events SET client_visible = 1 WHERE record_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if got := sees(client); strings.Contains(got, "version") || strings.Contains(got, "Changed") || strings.Contains(got, "Downloaded") {
		t.Fatalf("the client sees older rows about versions and changes:\n%s", got)
	}
	// The client's own download shows.
	d, err := x.app.Files.OpenVersion(ctx, client, domain.ID(id), v.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	if got := sees(client); !strings.Contains(got, "Client downloaded terms-final.txt") {
		t.Fatalf("the client's own download is missing:\n%s", got)
	}
	// No longer shared, so no longer on the client's timeline.
	x.atty.must(http.StatusOK, "PATCH", path, map[string]any{"shared_with_client": false})
	if got := sees(client); strings.Contains(got, "Shared") || strings.Contains(got, "Changed") {
		t.Fatalf("an unshared file shows the client:\n%s", got)
	}
}
