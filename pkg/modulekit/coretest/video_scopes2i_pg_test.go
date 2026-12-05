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
				"attendee_user_ids": []string{c.Attorney.ID},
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
			c.Admin.Must(200, "POST", "/api/v1/users/"+c.Staff.ID+"/deactivate", nil)
			for _, bad := range []struct {
				field string
				value any
			}{
				{"requested", "yes"},
				{"provider", "bad_provider"},
				{"host_user_id", "not-a-user"},
				{"host_user_id", "019b6968-4600-7001-8000-000000000009"},
				{"host_user_id", c.Staff.ID},
				{"provider_meeting_id", strings.Repeat("a", 201)},
				{"provider_meeting_id", true},
			} {
				invalidVideo := map[string]any{"requested": true}
				invalidVideo[bad.field] = bad.value
				for _, op := range []string{"createCalendarEvent", "updateCalendarEvent"} {
					input, target := map[string]any{"video": invalidVideo}, id
					if op == "createCalendarEvent" {
						input, target = map[string]any{}, ""
						for key, value := range body {
							input[key] = value
						}
						input["video"] = invalidVideo
					}
					invalid := call(bot, op, target, input, 400)
					if invalid["code"] != "validation" || invalid["field"] != "video."+bad.field {
						t.Fatalf("%s invalid %s: %v", op, bad.field, invalid)
					}
				}
			}
			got = call(bot, "getCalendarEvent", id, nil, 200)
			if !reflect.DeepEqual(got["video"], video) || c.Count(`SELECT COUNT(*) FROM core.calendar_events`) != 1 {
				t.Fatalf("refused writes changed events: %v", got)
			}
			kept := call(bot, "updateCalendarEvent", id, map[string]any{"title": "Renamed video"}, 200)
			if !reflect.DeepEqual(kept["video"], video) {
				t.Fatalf("omitted video changed: %v", kept)
			}
			for _, view := range []string{"occupancy", "busy"} {
				query := map[string]any{"view": view, "from_time": "2026-11-24T00:00:00Z", "to_time": "2026-11-25T00:00:00Z"}
				path := "/api/v1/calendar-events?view=" + view + "&from_time=2026-11-24T00:00:00Z&to_time=2026-11-25T00:00:00Z"
				if view == "busy" {
					query["user_id"] = c.Attorney.ID
					path += "&user_id=" + c.Attorney.ID
				}
				var result map[string]any
				if transport == "MCP" {
					result = toolResult2d(t, bot, "listCalendarEvent", map[string]any{"query": query}, false)
				} else {
					result = bot.Must(200, "GET", path, nil).JSON
				}
				want := []any{map[string]any{"starts_at": created["starts_at"], "ends_at": created["ends_at"], "all_day": false}}
				if !reflect.DeepEqual(result["data"], want) {
					t.Fatalf("%s disclosed event metadata: %v", view, result)
				}
			}
			cleared := call(bot, "updateCalendarEvent", id, map[string]any{"video": nil}, 200)
			if cleared["video"] != nil || call(bot, "getCalendarEvent", id, nil, 200)["video"] != nil {
				t.Fatalf("null video did not clear: %v", cleared)
			}
		})
	}
}
