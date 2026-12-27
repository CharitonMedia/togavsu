"""Contract checks for two-way calendar sync (batch 3 PRD 6.7)."""

import json
import unittest

from contract.build import MCP_PATH, OPENAPI_PATH

# operationId -> (method, path, success status, roles, scope). The write ids are the
# names the Go handler passes to the idempotency layer, so they must not drift.
OPERATIONS = {
    "listCalendarAccounts": ("get", "/api/v1/calendar/accounts", "200", ["admin"], "calendar:read"),
    "saveCalendarAccount": ("post", "/api/v1/calendar/accounts", "200", ["admin"], "calendar:write"),
    "deleteCalendarAccount": ("delete", "/api/v1/calendar/accounts/{account_id}", "204", ["admin"], "calendar:write"),
    "listCalendarLinks": ("get", "/api/v1/calendar/links", "200", ["admin", "attorney", "staff"], "calendar:read"),
    "saveCalendarLink": ("post", "/api/v1/calendar/links", "201", ["admin", "attorney", "staff"], "calendar:write"),
    "deleteCalendarLink": ("delete", "/api/v1/calendar/links/{link_id}", "204", ["admin", "attorney", "staff"], "calendar:write"),
    "syncCalendarLink": ("post", "/api/v1/calendar/links/{link_id}/sync", "200", ["admin", "attorney", "staff"], "calendar:write"),
    "testCalendarLink": ("post", "/api/v1/calendar/links/{link_id}/test", "200", ["admin", "attorney", "staff"], "calendar:write"),
    "linkExternalEvent": ("post", "/api/v1/calendar/events/{calendar_event_id}/link-matter", "200", ["admin", "attorney", "staff"], "calendar:write"),
    "listDeletedCalendarEvents": ("get", "/api/v1/calendar/deleted-events", "200", ["admin", "attorney", "staff"], "calendar:read"),
    "restoreCalendarEvent": ("post", "/api/v1/calendar/deleted-events/{calendar_event_id}/restore", "200", ["admin", "attorney", "staff"], "calendar:write"),
}


class CalendarSyncContractTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.spec = json.loads(OPENAPI_PATH.read_text(encoding="utf-8"))
        cls.tools = {tool["name"]: tool for tool in json.loads(MCP_PATH.read_text(encoding="utf-8"))["tools"]}
        cls.schemas = cls.spec["components"]["schemas"]

    def parameter_names(self, operation):
        names = []
        for parameter in operation["parameters"]:
            if "$ref" in parameter:
                parameter = self.spec["components"]["parameters"][parameter["$ref"].rsplit("/", 1)[1]]
            names.append(parameter["name"])
        return names

    def test_operations_routes_and_tools(self):
        for operation_id, (method, path, success, roles, scope) in OPERATIONS.items():
            with self.subTest(operation_id=operation_id):
                operation = self.spec["paths"][path][method]
                self.assertEqual(operation["operationId"], operation_id)
                self.assertIn(success, operation["responses"])
                self.assertEqual(operation["x-togavsu-access"]["roles"], roles)
                self.assertEqual(operation["x-togavsu-access"]["scopes"], [scope])
                self.assertIn("calendar-sync", operation["x-togavsu-features"])
                tool = self.tools[operation_id]
                self.assertEqual((tool["method"], tool["path"]), (method.upper(), path))
                self.assertEqual(tool["description"], operation["description"])
                names = self.parameter_names(operation)
                if method != "get":
                    self.assertIn("Idempotency-Key", names)
                    self.assertIn("X-CSRF-Token", names)
                    self.assertTrue(operation["x-togavsu-writes"])

    def test_prd_tool_names_appear_in_descriptions(self):
        for operation_id, prd_name in (
            ("listCalendarLinks", "list_calendar_links"),
            ("syncCalendarLink", "sync_calendar_link"),
            ("linkExternalEvent", "link_external_event"),
        ):
            self.assertIn(prd_name, self.tools[operation_id]["description"])

    def test_account_never_returns_the_secret(self):
        account = self.schemas["CalendarAccount"]
        self.assertNotIn("secret", account["properties"])
        self.assertEqual(account["properties"]["secret_set"]["type"], "boolean")
        self.assertTrue(self.schemas["CalendarAccountWrite"]["properties"]["secret"]["writeOnly"])
        self.assertEqual(self.schemas["CalendarAccountWrite"]["required"], ["provider"])

    def test_response_shapes(self):
        self.assertEqual(
            set(self.schemas["CalendarSyncResult"]["required"]),
            {"added", "changed", "removed", "put_back", "outside_window", "sent", "unchanged"},
        )
        self.assertEqual(self.schemas["CalendarLinkTestResult"]["required"], ["ok", "message"])
        self.assertEqual(self.schemas["CalendarEventLinkMatter"]["required"], ["matter_id", "kind"])
        for list_name in ("CalendarAccountList", "CalendarLinkList", "DeletedCalendarEventList"):
            self.assertEqual(self.schemas[list_name]["required"], ["data", "page"], list_name)
            self.assertEqual(self.schemas[list_name]["properties"]["page"], {"$ref": "#/components/schemas/Page"})
        for operation_id in ("linkExternalEvent", "restoreCalendarEvent"):
            method, path = OPERATIONS[operation_id][:2]
            schema = self.spec["paths"][path][method]["responses"]["200"]["content"]["application/json"]["schema"]
            self.assertEqual(schema, {"$ref": "#/components/schemas/CalendarEvent"})

    def test_calendar_event_origin(self):
        event = self.schemas["CalendarEvent"]["properties"]
        self.assertEqual(event["origin"]["enum"], ["togavsu", "external"])
        self.assertIn("external_owner_user_id", event)
        self.assertEqual(event["external_busy_only"]["type"], "boolean")
        self.assertNotIn("origin", self.schemas["CalendarEventWrite"]["properties"])
        listing = self.spec["paths"]["/api/v1/calendar-events"]["get"]
        origin = next(p for p in listing["parameters"] if p.get("name") == "origin")
        self.assertEqual(origin["schema"]["enum"], ["togavsu", "external"])
        self.assertIn("origin=external", self.tools["listCalendarEvent"]["description"])

    def test_push_notices_stay_out_of_the_contract(self):
        self.assertFalse(any(path.startswith("/calendar-sync/") for path in self.spec["paths"]))


if __name__ == "__main__":
    unittest.main()
