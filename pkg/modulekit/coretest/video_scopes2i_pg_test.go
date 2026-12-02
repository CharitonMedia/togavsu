package coretest_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func TestCoreUpdate2IVideoRESTAndMCPScopes(t *testing.T) {
	for _, transport := range []string{"REST", "MCP"} {
		t.Run(transport, func(t *testing.T) {
			c := coretest.New(t)
			const module = "video-scopes"
			install2d(t, c, module, []string{"calendar:read", "calendar:write"}, "")
			bot := c.ModuleClient(module)
			narrow := func(scope string) *coretest.Client {
				t.Helper()
				token := c.Admin.Must(201, "POST", "/api/v1/api-tokens", map[string]any{
					"name": "Video " + scope, "module_id": module, "scopes": []string{scope},
					"approved_scopes": []string{"calendar:read", "calendar:write"},
				})
				client := c.NewClient()
				client.Bearer = str(t, token.JSON, "secret")
				return client
			}
			reader, writer := narrow("calendar:read"), narrow("calendar:write")
			call := func(client *coretest.Client, operation, id string, body map[string]any, status int) map[string]any {
				t.Helper()
				if transport == "MCP" {
					args := map[string]any{}
					if id != "" {
						args["path"] = map[string]string{"calendar_event_id": id}
					}
					if body != nil {
						args["body"] = body
					}
					return toolResult2d(t, client, operation, args, status >= 400)
				}
				method, path := "GET", "/api/v1/calendar-events"
				if id != "" {
					path += "/" + id
				}
				switch operation {
				case "createCalendarEvent":
					method = "POST"
				case "updateCalendarEvent":
					method = "PATCH"
				}
				return client.Must(status, method, path, body).JSON
			}
			video := map[string]any{"requested": true, "provider": "phone-zoom", "host_user_id": c.Attorney.ID, "provider_meeting_id": "opaque"}
			body := map[string]any{
				"title": "Scoped video", "kind": "client_meeting", "matter_id": c.Open,
				"starts_at": "2026-11-24T10:00:00Z", "ends_at": "2026-11-24T11:00:00Z", "video": video,
			}
			created := call(bot, "createCalendarEvent", "", body, 201)
			id := str(t, created, "id")
			if !reflect.DeepEqual(created["video"], video) {
				t.Fatal(created)
			}
			updated := call(bot, "updateCalendarEvent", id, map[string]any{"video": map[string]any{"provider_meeting_id": "changed"}}, 200)
			video["provider_meeting_id"] = "changed"
			if !reflect.DeepEqual(updated["video"], video) {
				t.Fatal(updated)
			}
			got := call(reader, "getCalendarEvent", id, nil, 200)
			listed := call(reader, "listCalendarEvent", "", nil, 200)["data"].([]any)
			if !reflect.DeepEqual(got["video"], video) || len(listed) != 1 || !reflect.DeepEqual(listed[0].(map[string]any)["video"], video) {
				t.Fatalf("video reads: get=%v list=%v", got, listed)
			}
			for _, op := range []string{"createCalendarEvent", "updateCalendarEvent", "getCalendarEvent", "listCalendarEvent"} {
				client, scope, target, input := writer, "calendar:read", id, map[string]any(nil)
				switch op {
				case "createCalendarEvent":
					client, scope, target, input = reader, "calendar:write", "", body
				case "updateCalendarEvent":
					client, scope, input = reader, "calendar:write", map[string]any{"video": nil}
				case "listCalendarEvent":
					target = ""
				}
				denied := call(client, op, target, input, 403)
				if denied["code"] != "scope_denied" || !strings.Contains(str(t, denied, "message"), scope) {
					t.Fatalf("%s without %s: %v", op, scope, denied)
				}
			}
			invalid := call(bot, "updateCalendarEvent", id, map[string]any{"video": map[string]any{"provider": "bad_provider"}}, 400)
			if invalid["code"] != "validation" || invalid["field"] != "video.provider" {
				t.Fatalf("video validation: %v", invalid)
			}
			got = call(bot, "getCalendarEvent", id, nil, 200)
			if !reflect.DeepEqual(got["video"], video) || c.Count(`SELECT COUNT(*) FROM core.calendar_events`) != 1 {
				t.Fatalf("refused writes changed events: %v", got)
			}
		})
	}
}
