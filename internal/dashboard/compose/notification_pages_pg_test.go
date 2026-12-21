package compose

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestNotificationHistoryCursorKeepsOlderUnreadReachable(t *testing.T) {
	e := newEnv(t)
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/api.max_page_size", map[string]any{"value": 1})

	send := func(to *client, title, dest string) string {
		t.Helper()
		reply := e.admin.must(http.StatusCreated, "POST", "/api/v1/notifications", map[string]any{
			"user_id": to.id, "kind": "fixture.alert", "title": title, "link": dest,
		})
		ids, ok := reply.json["notification_ids"].([]any)
		if !ok || len(ids) != 1 {
			t.Fatalf("notification not created: %s", reply.body)
		}
		id, ok := ids[0].(string)
		if !ok || id == "" {
			t.Fatalf("no notification ID: %s", reply.body)
		}
		return id
	}
	const olderTitle, newerTitle, otherTitle = "Older unread handoff fixture", "Newer unread handoff fixture", "Different recipient fixture"
	send(e.atty, otherTitle, "/me/settings")
	// Production UUIDv7s have millisecond time keys. Make the fixture's
	// cross-recipient cursor ordering deterministic even on a fast runner.
	time.Sleep(2 * time.Millisecond)
	older := send(e.staff, olderTitle, "/me/profile")
	time.Sleep(2 * time.Millisecond)
	newer := send(e.staff, newerTitle, "/me/settings")
	assertOnly := func(html, title, id string, absent ...string) {
		t.Helper()
		if !strings.Contains(html, title) || !strings.Contains(html, "/notifications/"+id+"/open") {
			t.Fatalf("missing notification %q (%s): %s", title, id, html)
		}
		for _, text := range absent {
			if strings.Contains(html, text) {
				t.Fatalf("notification page contains unexpected %q", text)
			}
		}
	}
	panel := e.staff.must(http.StatusOK, "GET", "/ui/notifications", nil).body
	assertOnly(panel, newerTitle, newer, olderTitle, otherTitle)
	if !strings.Contains(panel, `href="/notifications">All notifications</a>`) {
		t.Fatalf("bell did not link to full history: %s", panel)
	}

	olderLink := regexp.MustCompile(`href="([^"]+)">Older notifications</a>`)
	linkOf := func(path string, unread bool) string {
		t.Helper()
		body := e.staff.must(http.StatusOK, "GET", path, nil).body
		assertOnly(body, newerTitle, newer, olderTitle, otherTitle)
		match := olderLink.FindStringSubmatch(body)
		if len(match) != 2 {
			t.Fatalf("no link to older notifications: %s", body)
		}
		link := html.UnescapeString(match[1])
		parsed, err := url.Parse(link)
		if err != nil || parsed.Path != "/notifications" || parsed.Query().Get("cursor") != newer || (parsed.Query().Get("unread") == "1") != unread {
			t.Fatalf("bad older link: %q (%v)", link, err)
		}
		return link
	}
	allOlder := linkOf("/notifications", false)
	unreadOlder := linkOf("/notifications?unread=1", true)
	assertOnly(e.staff.must(http.StatusOK, "GET", allOlder, nil).body, olderTitle, older, newerTitle, otherTitle)

	// Opening the newest marks it read. The unread preview immediately shows the
	// other note, and the previous unread cursor still locates that same older row.
	if reply := e.staff.form("/notifications/"+newer+"/open", nil); reply.loc != "/me/settings" {
		t.Fatalf("newest row did not open its target: %s", reply.loc)
	}
	assertOnly(e.staff.must(http.StatusOK, "GET", "/ui/notifications", nil).body, olderTitle, older, newerTitle, otherTitle)
	page := e.staff.must(http.StatusOK, "GET", unreadOlder, nil).body
	assertOnly(page, olderTitle, older, newerTitle, otherTitle)
	if olderLink.MatchString(page) || !strings.Contains(page, `href="/notifications?unread=1">Newest notifications</a>`) {
		t.Fatal("last unread page did not offer a return to newest")
	}

	// A cursor is only a position. Using it as another recipient cannot expose
	// either of the staffer's notes or confer permission to open one.
	otherPage := e.atty.must(http.StatusOK, "GET", unreadOlder, nil).body
	if strings.Contains(otherPage, newerTitle) || strings.Contains(otherPage, olderTitle) || !strings.Contains(otherPage, otherTitle) {
		t.Fatal("cursor was not scoped to the requesting recipient")
	}
	if denied := e.atty.form("/notifications/"+older+"/open", nil); !strings.Contains(denied.loc, "error=") {
		t.Fatalf("another recipient opened the older notification: %s", denied.loc)
	}
	if reply := e.staff.form("/notifications/"+older+"/open", nil); reply.loc != "/me/profile" {
		t.Fatalf("older row did not open its target: %s", reply.loc)
	}
	if panel := e.staff.must(http.StatusOK, "GET", "/ui/notifications", nil).body; !strings.Contains(panel, "No unread notifications.") {
		t.Fatal("opening the older notification left an unread preview")
	}
}
