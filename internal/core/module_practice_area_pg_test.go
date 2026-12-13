package core

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// AC-029-P5, F6, F7 and F8 use the running core and signed, installed modules.
func TestModulePracticeAreaDirectory(t *testing.T) {
	x := newExt(t)
	x.trustKey("Synthetic directory key", x.priv.Public().(ed25519.PublicKey))
	active := x.admin.must(201, "POST", "/api/v1/practice-areas", map[string]any{"name": "Synthetic intake", "matter_types": []string{"Private type"}, "stages": []string{"Private stage"}}).json
	inactive := x.admin.must(201, "POST", "/api/v1/practice-areas", map[string]any{"name": "Retired intake"}).json
	inactiveID := str(t, inactive, "id")
	x.admin.must(200, "PATCH", "/api/v1/practice-areas/"+inactiveID, map[string]any{"active": false})
	activeID := str(t, active, "id")
	reads := []string{"listPracticeArea", "getPracticeArea"}
	writes := []string{"createPracticeArea", "updatePracticeArea"}
	// These operations were refused before the directory change. Others, such as
	// getCounty and party-role reads, already allow service callers and stay so.
	otherReads := []string{"listCounty", "listReferralSource", "getReferralSource", "listFeeItem", "getFeeItem", "listActivityType", "getActivityType", "listExpenseType", "getExpenseType"}
	allOps := append(append(append([]string{}, reads...), writes...), otherReads...)
	allOps = append(allOps, "listSettings", "getSetting")
	type install struct {
		id          string
		ops         []string
		declineRead bool
	}
	for _, module := range []install{
		{"directory-all", allOps, false},
		{"directory-no-scope", allOps, true},
		{"directory-no-reads", writes, false},
		{"directory-list-only", []string{"listPracticeArea"}, false},
		{"directory-get-only", []string{"getPracticeArea"}, false},
	} {
		t.Run(module.id, func(t *testing.T) {
			steps := make(chan string, 1)
			x.rt.Serve(module.id, func(m testkit.Module) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if module.id == "directory-all" {
						if _, err := m.DB.ExecContext(r.Context(), `INSERT INTO directory_details (practice_area_id, private_label) VALUES ($1, 'Private extension') ON CONFLICT DO NOTHING`, activeID); err != nil {
							http.Error(w, err.Error(), 500)
							return
						}
					}
					steps <- r.Header.Get(modules.PublicStepHeader)
					_, _ = w.Write([]byte("Synthetic intake"))
				})
			})
			manifest := strings.ReplaceAll(finalPortalManifest, "final-portal", module.id)
			manifest = strings.Replace(manifest, "permissions:\n", "permissions:\n  - scope: public_pages:serve\n  - scope: settings:read\n    required: false\n  - scope: settings:write\n", 1)
			manifest += "public_pages:\n  - path: /start\npublic_operations: [" + strings.Join(module.ops, ", ") + "]\n"
			if module.id == "directory-all" {
				manifest += `data:
  extends:
    - name: details
      record: practice_area
      table: directory_details
      key: practice_area_id
      columns:
        - name: private_label
`
			}
			pkg := x.build(func(f map[string][]byte) {
				onlyManifest(manifest)(f)
				if module.id == "directory-all" {
					f["migrations/0001_directory.sql"] = []byte(`CREATE TABLE directory_details (practice_area_id text PRIMARY KEY REFERENCES core.practice_areas(id) ON DELETE RESTRICT, private_label text NOT NULL);`)
				}
			})
			if _, problem := x.tabForm(x.admin, "install", nil, pkg); problem != "" {
				t.Fatal(problem)
			}
			if module.declineRead {
				view, err := x.app.Modules.Get(context.Background(), x.adminP(), module.id)
				if err != nil {
					t.Fatal(err)
				}
				form := url.Values{"module_id": {module.id}}
				for _, p := range view.Permissions {
					if p.Decision == "pending" {
						decision := "approve"
						if p.Scope == "settings:read" {
							decision = "decline"
						}
						form.Set("scope:"+p.Scope, decision)
					}
				}
				if _, problem := x.tabForm(x.admin, "permissions", form, nil); problem != "" {
					t.Fatal(problem)
				}
			} else {
				x.approveOnTab(module.id)
			}
			newClient(t, x.srv.URL).must(200, "GET", "/p/"+module.id+"/start", nil)
			step := <-steps
			if step == "" {
				t.Fatal("public page did not receive a signed step")
			}
			service := x.rt.Last(module.id).Secrets["togavsu_api_token"]
			viewer, err := x.app.Modules.IssueContext(context.Background(), x.principal(x.staff), module.id, "")
			if err != nil {
				t.Fatal(err)
			}
			for _, transport := range []string{"API", "MCP"} {
				for _, credential := range []struct{ name, token string }{{"service", service}, {"public step", step}} {
					t.Run(transport+"/"+credential.name, func(t *testing.T) {
						bot := newClient(t, x.srv.URL)
						bot.bearer = credential.token
						call := func(op string, query map[string]any, body any, contextToken string) (map[string]any, bool) {
							t.Helper()
							var route tool
							found := false
							for _, candidate := range x.app.tools {
								if candidate.Name == op {
									route = candidate
									found = true
									break
								}
							}
							if !found {
								t.Fatalf("missing tool %s", op)
							}
							pathArgs := map[string]string{}
							path := route.Path
							for _, seg := range strings.Split(path, "/") {
								if strings.HasPrefix(seg, "{") {
									key := strings.Trim(seg, "{}")
									value := activeID
									if key == "setting_key" {
										value = "firm.name"
									}
									pathArgs[key] = value
									path = strings.ReplaceAll(path, seg, value)
								}
							}
							if transport == "MCP" {
								args := map[string]any{"path": pathArgs, "query": query, "body": body, "context_token": contextToken}
								if route.Method != "GET" {
									args["idempotency_key"] = "directory-" + module.id + "-" + op
								}
								r := mcpCall(bot, op, args)
								if r.code != 200 {
									t.Fatalf("%s: %d %s", op, r.code, r.body)
								}
								result, ok := r.json["result"].(map[string]any)
								if !ok {
									t.Fatalf("%s: %s", op, r.body)
								}
								doc, ok := result["structuredContent"].(map[string]any)
								if !ok {
									t.Fatalf("%s: %s", op, r.body)
								}
								return doc, result["isError"] == true
							}
							q := url.Values{}
							for key, v := range query {
								q.Set(key, v.(string))
							}
							if len(q) > 0 {
								path += "?" + q.Encode()
							}
							r := bot.do(route.Method, path, body, modules.ContextHeader, contextToken, "Idempotency-Key", "directory-"+module.id+"-"+op)
							if r.code != 200 && r.code != 403 {
								t.Fatalf("%s: %d %s", op, r.code, r.body)
							}
							return r.json, r.code == 403
						}
						denied := func(op string, doc map[string]any, failed bool, reason string) {
							t.Helper()
							if !failed || doc["code"] != "scope_denied" || !strings.Contains(doc["message"].(string), reason) {
								t.Fatalf("%s should be scope_denied (%s): %v", op, reason, doc)
							}
						}
						for _, op := range reads {
							listed := false
							for _, name := range module.ops {
								if name == op {
									listed = true
								}
							}
							for _, query := range []map[string]any{{}, {"active": "true"}, {"active": "false"}, {"include": "directory-all.details"}} {
								doc, failed := call(op, query, nil, "")
								if credential.name == "public step" && !listed {
									denied(op, doc, failed, "public_operations")
									continue
								}
								if module.declineRead {
									denied(op, doc, failed, "")
									continue
								}
								if failed {
									t.Fatalf("%s: %v", op, doc)
								}
								var rows []map[string]any
								if op == "getPracticeArea" {
									rows = []map[string]any{doc}
								} else {
									data, ok := doc["data"].([]any)
									if !ok {
										t.Fatalf("list data: %v", doc)
									}
									for _, v := range data {
										rows = append(rows, v.(map[string]any))
									}
									expected := x.staff.must(200, "GET", "/api/v1/practice-areas", nil).json["data"].([]any)
									want := 0
									for _, v := range expected {
										row := v.(map[string]any)
										if query["active"] == "true" && row["active"] != true || query["active"] == "false" && row["active"] != false {
											continue
										}
										want++
									}
									if len(rows) != want {
										t.Fatalf("active filter %v: got %v, want %d rows", query, rows, want)
									}
								}
								for _, row := range rows {
									if len(row) != 3 || row["id"] == nil || row["name"] == nil || row["active"] == nil {
										t.Fatalf("directory field allowlist: %v", row)
									}
									expected := x.staff.must(200, "GET", "/api/v1/practice-areas/"+row["id"].(string), nil).json
									for _, key := range []string{"id", "name", "active"} {
										if row[key] != expected[key] {
											t.Fatalf("directory %s: %v vs %v", key, row, expected)
										}
									}
									if op == "listPracticeArea" && (query["active"] == "true" && row["active"] != true || query["active"] == "false" && row["active"] != false) {
										t.Fatalf("active filter: %v", row)
									}
								}
							}
							if credential.name == "public step" && listed && !module.declineRead {
								doc, failed := call(op, nil, nil, viewer.Token)
								if failed {
									t.Fatalf("public step with viewer context: %v", doc)
								}
								rows := []any{doc}
								if op == "listPracticeArea" {
									rows = doc["data"].([]any)
								}
								for _, row := range rows {
									if len(row.(map[string]any)) != 3 {
										t.Fatalf("public step with viewer context disclosed extra fields: %v", row)
									}
								}
							}
							// Signed viewer contexts retain all existing fields, without relying on
							// the module-only directory response schema as a stand-in for runtime behavior.
							if credential.name == "service" && !module.declineRead {
								got, failed := call(op, nil, nil, viewer.Token)
								path := "/api/v1/practice-areas"
								if op == "getPracticeArea" {
									path += "/" + activeID
								}
								expected := x.staff.must(200, "GET", path, nil).json
								if op == "listPracticeArea" {
									for _, doc := range []map[string]any{got, expected} {
										rows := doc["data"].([]any)
										sort.Slice(rows, func(i, j int) bool {
											return rows[i].(map[string]any)["id"].(string) < rows[j].(map[string]any)["id"].(string)
										})
									}
								}
								if failed || !reflect.DeepEqual(got, expected) {
									t.Fatalf("viewer response changed: got %v want %v", got, expected)
								}
								if op == "getPracticeArea" && (got["created_by"] == nil || got["matter_types"] == nil || got["stages"] == nil) {
									t.Fatalf("viewer fields missing: %v", got)
								}
							}
						}
						if module.id == "directory-all" {
							snapshot := func() string {
								t.Helper()
								var out string
								err := x.app.Pool.QueryRow(`SELECT jsonb_build_object('areas', (SELECT jsonb_agg(to_jsonb(a) ORDER BY id) FROM core.practice_areas a), 'records', (SELECT jsonb_agg(to_jsonb(p) ORDER BY kind,id) FROM core.practice_records p), 'events', (SELECT count(*) FROM core.events), 'audit', (SELECT count(*) FROM core.audit_log WHERE entity <> 'service_call'))::text`).Scan(&out)
								if err != nil {
									t.Fatal(err)
								}
								return out
							}
							before := snapshot()
							for _, op := range writes {
								doc, failed := call(op, nil, map[string]any{"name": "Refused directory write", "active": false, "stages": []string{"Refused"}}, "")
								denied(op, doc, failed, "operation does not allow a module service call")
							}
							if after := snapshot(); after != before {
								t.Fatalf("refused writes changed stored records: %s -> %s", before, after)
							}
							for _, op := range otherReads {
								doc, failed := call(op, nil, nil, "")
								denied(op, doc, failed, "operation does not allow a module service call")
							}
							// settings:read alone never grants the general settings API.
							for _, op := range []string{"listSettings", "getSetting"} {
								doc, failed := call(op, nil, nil, "")
								if !failed || doc["code"] != "forbidden" {
									t.Fatalf("%s should retain its existing refusal: %v", op, doc)
								}
							}
						}
					})
				}
			}
			if module.id == "directory-all" {
				// This collection's existing viewer response ignores include=.
				// Keep that response, even with a real extension row in the module schema.
				got := x.staff.must(200, "GET", "/api/v1/practice-areas/"+activeID+"?include=directory-all.details", nil)
				expected := x.staff.must(200, "GET", "/api/v1/practice-areas/"+activeID, nil)
				if !reflect.DeepEqual(got.json, expected.json) {
					t.Fatalf("viewer include response changed: %s", got.body)
				}
			}
		})
	}
}
