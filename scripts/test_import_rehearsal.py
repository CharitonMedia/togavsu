"""Unit and dry-run/idempotency tests for scripts/import_rehearsal.py (IMPORT-07, IMPORT-08)."""

from __future__ import annotations

import ast
import copy
import hashlib
import http.server
import json
import pathlib
import socketserver
import tempfile
import threading
import unittest
import urllib.parse

import sys

SCRIPTS_DIR = pathlib.Path(__file__).resolve().parent
if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

import import_rehearsal as ir  # noqa: E402

FIXTURE_BUNDLE = SCRIPTS_DIR / "fixtures" / "import_rehearsal" / "bundle.json"


class FakeTogavsuState:
    """In-memory mock of the subset of native Togavsu HTTP endpoints used by import_rehearsal."""

    def __init__(self, page_size: int = 0) -> None:
        self.seq = 0
        self.page_size = page_size
        self.writes: list[tuple[str, str]] = []
        self.collections: dict[str, list[dict]] = {
            "practice_areas": [],
            "activity_types": [],
            "expense_types": [],
            "trust_accounts": [],
            "custom_field_definitions": [],
            "contacts": [],
            "matters": [],
            "matter_parties": [],
            "conflict_records": [],
            "time_entries": [],
            "expenses": [],
            "invoices": [],
            "payments": [],
            "trust_ledger": [],
            "notes": [],
            "files": [],
        }
        self.uploads: dict[str, dict] = {}
        self.file_versions: dict[str, list[dict]] = {}
        self.file_bytes: dict[str, bytes] = {}

    def next_id(self, prefix: str) -> str:
        self.seq += 1
        return f"018f1a00-7b3c-7d4e-8a11-{self.seq:012d}"

    def find_by_id(self, col: str, item_id: str) -> dict | None:
        for row in self.collections[col]:
            if row["id"] == item_id:
                return row
        return None


def start_fake_server(state: FakeTogavsuState) -> tuple[socketserver.TCPServer, str]:
    class Handler(http.server.BaseHTTPRequestHandler):
        def log_message(self, format: str, *args) -> None:  # noqa: A002
            return

        def _send(self, code: int, payload: object) -> None:
            raw = json.dumps(payload).encode("utf-8")
            self.send_response(code)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

        def _read_json(self) -> dict:
            length = int(self.headers.get("Content-Length", "0"))
            raw = self.rfile.read(length) if length else b"{}"
            return json.loads(raw.decode("utf-8"))

        def do_GET(self) -> None:
            parsed = urllib.parse.urlparse(self.path)
            path = parsed.path
            qs = urllib.parse.parse_qs(parsed.query)

            list_map = {
                "/api/v1/practice-areas": "practice_areas",
                "/api/v1/activity-types": "activity_types",
                "/api/v1/expense-types": "expense_types",
                "/api/v1/trust-accounts": "trust_accounts",
                "/api/v1/custom-field-definitions": "custom_field_definitions",
                "/api/v1/contacts": "contacts",
                "/api/v1/matters": "matters",
                "/api/v1/matter-parties": "matter_parties",
                "/api/v1/conflict-records": "conflict_records",
                "/api/v1/time-entries": "time_entries",
                "/api/v1/expenses": "expenses",
                "/api/v1/invoices": "invoices",
                "/api/v1/payments": "payments",
                "/api/v1/trust-ledger": "trust_ledger",
                "/api/v1/notes": "notes",
                "/api/v1/files": "files",
            }
            if path in list_map:
                rows = list(state.collections[list_map[path]])
                if "matter_id" in qs:
                    rows = [r for r in rows if r.get("matter_id") == qs["matter_id"][0]]
                page_size = state.page_size
                if page_size > 0:
                    start = int(qs.get("cursor", ["0"])[0])
                    chunk = rows[start : start + page_size]
                    nxt = str(start + page_size) if start + page_size < len(rows) else ""
                    self._send(200, {"data": chunk, "page": {"limit": page_size, "next_cursor": nxt}})
                else:
                    self._send(200, {"data": rows, "page": {"limit": len(rows), "next_cursor": ""}})
                return

            if path == "/api/v1/trust/balances":
                ta_id = qs.get("trust_account_id", [""])[0]
                by_matter: dict[str, int] = {}
                acct_sum = 0
                for e in state.collections["trust_ledger"]:
                    if ta_id and e.get("trust_account_id") != ta_id:
                        continue
                    amt = int(e["amount_cents"])
                    acct_sum += amt
                    by_matter[e["matter_id"]] = by_matter.get(e["matter_id"], 0) + amt
                data = [{"scope": "account", "trust_account_id": ta_id, "balance_cents": acct_sum}]
                for mid, cents in by_matter.items():
                    data.append({"scope": "matter", "trust_account_id": ta_id, "matter_id": mid, "balance_cents": cents})
                self._send(200, {"data": data})
                return

            parts = path.strip("/").split("/")
            if len(parts) == 4 and parts[:2] == ["api", "v1"]:
                col_map = {
                    "contacts": "contacts",
                    "matters": "matters",
                    "time-entries": "time_entries",
                    "expenses": "expenses",
                    "invoices": "invoices",
                    "payments": "payments",
                    "trust-ledger": "trust_ledger",
                    "notes": "notes",
                    "files": "files",
                }
                if parts[2] in col_map:
                    row = state.find_by_id(col_map[parts[2]], parts[3])
                    if row is None:
                        self._send(404, {"code": "not_found"})
                    else:
                        self._send(200, row)
                    return

            if len(parts) == 5 and parts[:3] == ["api", "v1", "files"] and parts[4] == "versions":
                self._send(200, {"data": state.file_versions.get(parts[3], [])})
                return

            if len(parts) == 7 and parts[:3] == ["api", "v1", "files"] and parts[4] == "versions" and parts[6] == "download":
                raw = state.file_bytes.get(parts[5], b"")
                self.send_response(200)
                self.send_header("Content-Type", "application/octet-stream")
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)
                return

            if path == "/redirect-off-loopback":
                self.send_response(302)
                self.send_header("Location", "https://remote.example.com/exfiltrate")
                self.end_headers()
                return

            self._send(404, {"code": "not_found", "path": path})

        def _norm_cf(self, items: list[dict[str, Any]]) -> list[dict[str, Any]]:
            norm_cf = []
            for item in items:
                val = next(
                    (item[k] for k in ("value", "text", "long_text", "number", "money_cents", "date", "boolean", "pick", "contact_id") if k in item),
                    None,
                )
                norm_cf.append({"definition_id": item.get("definition_id"), "key": item.get("key"), "value": val})
            return norm_cf

        def do_PUT(self) -> None:
            path = urllib.parse.urlparse(self.path).path
            state.writes.append(("PUT", path))
            parts = path.strip("/").split("/")
            if len(parts) == 5 and parts[:2] == ["api", "v1"] and parts[4] == "custom-fields":
                col = "contacts" if parts[2] == "contacts" else "matters"
                row = state.find_by_id(col, parts[3])
                body = self._read_json()
                row["custom_fields"] = self._norm_cf(body.get("values", []))
                self._send(200, row)
                return
            if len(parts) == 4 and parts[:3] == ["api", "v1", "file-uploads"]:
                up = state.uploads[parts[3]]
                length = int(self.headers.get("Content-Length", "0"))
                up["bytes"] += self.rfile.read(length)
                self._send(200, {"id": parts[3]})
                return
            self._send(404, {"code": "not_found"})

        def do_POST(self) -> None:
            path = urllib.parse.urlparse(self.path).path
            state.writes.append(("POST", path))
            body = self._read_json()

            simple_create = {
                "/api/v1/practice-areas": "practice_areas",
                "/api/v1/activity-types": "activity_types",
                "/api/v1/expense-types": "expense_types",
                "/api/v1/trust-accounts": "trust_accounts",
                "/api/v1/custom-field-definitions": "custom_field_definitions",
                "/api/v1/contacts": "contacts",
                "/api/v1/matters": "matters",
                "/api/v1/matter-parties": "matter_parties",
                "/api/v1/conflict-records": "conflict_records",
                "/api/v1/time-entries": "time_entries",
                "/api/v1/expenses": "expenses",
            }
            if path in simple_create:
                col = simple_create[path]
                rec = dict(body)
                rec["id"] = state.next_id(col)
                if col == "matters":
                    rec.setdefault("status", "open")
                if col in ("contacts", "matters") and isinstance(rec.get("custom_fields"), list):
                    rec["custom_fields"] = self._norm_cf(rec["custom_fields"])
                state.collections[col].append(rec)
                self._send(201, rec)
                return

            if path == "/api/v1/invoices:bulk":
                out = []
                for item in body.get("items", []):
                    rec = dict(item)
                    rec["id"] = state.next_id("inv")
                    if rec.get("paid_at") and len(rec["paid_at"]) == 10:
                        rec["paid_at"] = rec["paid_at"] + "T00:00:00Z"
                    for ln in rec.get("lines", []):
                        if ln.get("kind") == "time" and ln.get("source_id"):
                            te = state.find_by_id("time_entries", ln["source_id"])
                            if te:
                                te["invoice_id"] = rec["id"]
                        if ln.get("kind") == "expense" and ln.get("source_id"):
                            ex = state.find_by_id("expenses", ln["source_id"])
                            if ex:
                                ex["invoice_id"] = rec["id"]
                    for lp in rec.get("payments", []):
                        pay = dict(lp)
                        pay["id"] = state.next_id("pay")
                        pay["matter_id"] = rec["matter_id"]
                        pay["invoice_id"] = rec["id"]
                        pay["destination"] = "operating"
                        pay["status"] = "completed"
                        state.collections["payments"].append(pay)
                    state.collections["invoices"].append(rec)
                    out.append(rec)
                self._send(201, {"data": out})
                return

            if path == "/api/v1/payments":
                rec = dict(body)
                rec["id"] = state.next_id("pay")
                rec["status"] = "completed"
                if rec.get("destination") == "trust":
                    te = {
                        "id": state.next_id("tl"),
                        "trust_account_id": rec["trust_account_id"],
                        "client_id": rec["contact_id"],
                        "matter_id": rec["matter_id"],
                        "entry_type": "deposit",
                        "amount_cents": int(rec["amount_cents"]),
                        "effective_on": rec["received_on"],
                    }
                    state.collections["trust_ledger"].append(te)
                    rec["trust_entry_id"] = te["id"]
                state.collections["payments"].append(rec)
                self._send(201, rec)
                return

            parts = path.strip("/").split("/")
            if len(parts) == 5 and parts[:3] == ["api", "v1", "invoices"] and parts[4] == "apply-trust":
                inv = state.find_by_id("invoices", parts[3])
                amt = int(body["amount_cents"])
                te = {
                    "id": state.next_id("tl"),
                    "trust_account_id": body["trust_account_id"],
                    "client_id": body["client_id"],
                    "matter_id": inv["matter_id"],
                    "entry_type": "transfer_to_operating",
                    "amount_cents": -amt,
                    "effective_on": body["effective_on"],
                    "invoice_id": inv["id"],
                }
                state.collections["trust_ledger"].append(te)
                pay = {
                    "id": state.next_id("pay"),
                    "contact_id": body["client_id"],
                    "matter_id": inv["matter_id"],
                    "invoice_id": inv["id"],
                    "trust_account_id": body["trust_account_id"],
                    "amount_cents": amt,
                    "destination": "operating",
                    "method": "internal_transfer",
                    "status": "completed",
                    "received_on": body["effective_on"],
                    "trust_entry_id": te["id"],
                }
                state.collections["payments"].append(pay)
                inv["amount_paid_cents"] += amt
                inv["balance_due_cents"] -= amt
                if inv["balance_due_cents"] == 0:
                    inv["status"] = "paid"
                    pat = body.get("paid_at") or body["effective_on"]
                    inv["paid_at"] = pat + "T00:00:00Z" if len(pat) == 10 else pat
                self._send(200, pay)
                return

            if path == "/api/v1/trust-ledger":
                amt = int(body["amount_cents"])
                signed = amt if body["entry_type"] == "deposit" else -amt
                te = dict(body)
                te["id"] = state.next_id("tl")
                te["amount_cents"] = signed
                state.collections["trust_ledger"].append(te)
                self._send(201, {"entry": te, "flags": []})
                return

            if len(parts) == 5 and parts[:3] == ["api", "v1", "trust-ledger"] and parts[4] == "reversals":
                orig = state.find_by_id("trust_ledger", parts[3])
                rev = {
                    "id": state.next_id("tl"),
                    "trust_account_id": orig["trust_account_id"],
                    "client_id": orig["client_id"],
                    "matter_id": orig["matter_id"],
                    "entry_type": "reversal",
                    "amount_cents": -int(orig["amount_cents"]),
                    "effective_on": body["effective_on"],
                    "reverses_entry_id": orig["id"],
                    "check_number": orig.get("check_number", ""),
                }
                if orig.get("invoice_id"):
                    rev["invoice_id"] = orig["invoice_id"]
                state.collections["trust_ledger"].append(rev)
                self._send(201, {"entry": rev, "flags": []})
                return

            if path == "/api/v1/notes":
                rec = dict(body)
                rec["id"] = state.next_id("note")
                rec["created_by"] = "018f1a00-7b3c-7d4e-8a11-000000000999"
                missing = []
                if not rec.get("original_date"):
                    missing.append("original_date")
                if not rec.get("original_author_id") and not rec.get("source_author"):
                    missing.append("original_author")
                rec["missing_original_fields"] = missing
                state.collections["notes"].append(rec)
                self._send(201, rec)
                return

            if path == "/api/v1/file-uploads":
                up_id = state.next_id("up")
                state.uploads[up_id] = {"meta": body, "bytes": b""}
                self._send(201, {"id": up_id, "chunk_size_bytes": 64})
                return

            if len(parts) == 5 and parts[:3] == ["api", "v1", "file-uploads"] and parts[4] == "complete":
                self._send(200, {"id": parts[3]})
                return

            if path == "/api/v1/files":
                up = state.uploads[body["upload_id"]]
                fid = state.next_id("file")
                vid = state.next_id("ver")
                sha = hashlib.sha256(up["bytes"]).hexdigest()
                state.file_bytes[vid] = up["bytes"]
                state.file_versions[fid] = [{
                    "id": vid,
                    "number": 1,
                    "sha256": sha,
                    "size_bytes": len(up["bytes"]),
                    "media_type": up["meta"].get("media_type", "application/octet-stream"),
                }]
                src_status = body.get("source_status", "available")
                meta = {
                    "source_date": body.get("source_date"),
                    "category_id": body.get("category_id"),
                    "document_type": body.get("document_type"),
                    "summary": body.get("summary"),
                    "source_status": src_status,
                    "source_unavailable_reason": body.get("source_unavailable_reason"),
                    "missing_fields": [k for k in ("source_date", "category_id", "document_type", "summary") if not body.get(k)],
                }
                rec = {
                    "id": fid,
                    "name": up["meta"]["file_name"],
                    "matter_id": body.get("matter_id"),
                    "current_version_id": vid,
                    "import_metadata": meta,
                }
                state.collections["files"].append(rec)
                self._send(201, rec)
                return

            if path == "/redirect-off-loopback":
                self.send_response(302)
                self.send_header("Location", "https://remote.example.com/exfiltrate")
                self.end_headers()
                return

            self._send(404, {"code": "not_found", "path": path})

    srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    t = threading.Thread(target=srv.serve_forever, daemon=True)
    t.start()
    return srv, f"http://127.0.0.1:{srv.server_address[1]}"


class ImportRehearsalUtilityTest(unittest.TestCase):
    def test_no_database_driver_imports(self):
        tree = ast.parse((SCRIPTS_DIR / "import_rehearsal.py").read_text(encoding="utf-8"))
        forbidden = {"sqlite3", "psycopg", "psycopg2", "pymysql", "sqlalchemy", "pyodbc", "asyncpg"}
        imported = set()
        for node in ast.walk(tree):
            if isinstance(node, ast.Import):
                for alias in node.names:
                    imported.add(alias.name.split(".")[0])
            elif isinstance(node, ast.ImportFrom) and node.module:
                imported.add(node.module.split(".")[0])
        self.assertEqual(imported & forbidden, set())

    def test_local_only_url_guard(self):
        ir.check_local_url("http://127.0.0.1:8080")
        ir.check_local_url("http://localhost:8080")
        with self.assertRaises(ValueError):
            ir.check_local_url("https://firm.example.com")
        # Redirects leaving loopback must also be refused during transport.
        fake = FakeTogavsuState()
        srv, base_url = start_fake_server(fake)
        self.addCleanup(srv.server_close)
        self.addCleanup(srv.shutdown)
        client = ir.ApiClient(base_url, "synthetic-token", read_only=True)
        with self.assertRaises(ValueError):
            client.request_raw("GET", "/redirect-off-loopback")

    def test_list_all_follows_native_page_next_cursor(self):
        fake = FakeTogavsuState(page_size=1)
        fake.collections["contacts"] = [
            {"id": "c1", "kind": "person", "given_name": "One"},
            {"id": "c2", "kind": "person", "given_name": "Two"},
            {"id": "c3", "kind": "person", "given_name": "Three"},
        ]
        srv, base_url = start_fake_server(fake)
        self.addCleanup(srv.server_close)
        self.addCleanup(srv.shutdown)
        client = ir.ApiClient(base_url, "synthetic-token", read_only=True)
        rows = client.list_all("/api/v1/contacts")
        self.assertEqual([r["id"] for r in rows], ["c1", "c2", "c3"])

    def test_synthetic_fixture_dry_run_apply_rerun_and_reconcile(self):
        fake = FakeTogavsuState(page_size=1)
        srv, base_url = start_fake_server(fake)
        self.addCleanup(srv.server_close)
        self.addCleanup(srv.shutdown)

        with tempfile.TemporaryDirectory() as tmp:
            tmp_dir = pathlib.Path(tmp)
            state_path = tmp_dir / "state.json"
            dry_report = tmp_dir / "dry.json"
            apply_report = tmp_dir / "apply.json"
            rerun_report = tmp_dir / "rerun.json"

            # apply without --state must be refused with zero writes to guarantee rerun idempotency.
            rc_no_state = ir.main([
                "apply", "--bundle", str(FIXTURE_BUNDLE), "--base-url", base_url,
                "--token", "synthetic-token",
            ])
            self.assertEqual(rc_no_state, 2)
            self.assertEqual(fake.writes, [])

            # 1. Dry run makes zero writes and reports explicit exceptions.
            rc = ir.main([
                "dry-run", "--bundle", str(FIXTURE_BUNDLE), "--base-url", base_url,
                "--token", "synthetic-token", "--state", str(state_path), "--report", str(dry_report),
            ])
            self.assertEqual(rc, 0)
            self.assertEqual(fake.writes, [])
            dry = json.loads(dry_report.read_text(encoding="utf-8"))
            self.assertTrue(dry["validation"]["ok"])
            self.assertEqual(dry["api_writes"], 0)
            self.assertEqual(dry["validation"]["exceptions"]["unresolved_count"], 1)
            self.assertEqual(dry["validation"]["exceptions"]["unsupported_count"], 2)

            # 2. Apply + readback reconciliation succeeds with exact integer-cent totals & SHA-256.
            rc = ir.main([
                "apply", "--bundle", str(FIXTURE_BUNDLE), "--base-url", base_url,
                "--token", "synthetic-token", "--state", str(state_path), "--report", str(apply_report),
            ])
            self.assertEqual(rc, 0)
            applied = json.loads(apply_report.read_text(encoding="utf-8"))
            recon = applied["reconciliation"]
            self.assertTrue(recon["ok"], recon["mismatches"])
            self.assertEqual(recon["trust_balances_by_matter_cents"]["actual"], {"m-open-1": 20000, "m-open-2": 12550})
            self.assertEqual(recon["trust_balances_by_account_cents"]["actual"], {"ta-iolta": 32550})
            self.assertEqual(recon["invoice_totals_by_matter_cents"]["actual"]["m-open-1"], {
                "total_cents": 55000, "amount_paid_cents": 55000, "balance_due_cents": 0,
            })
            self.assertEqual(len(recon["file_hashes"]), 2)
            for h in recon["file_hashes"].values():
                self.assertEqual(h["expected_sha256"], h["downloaded_sha256"])

            snapshot_counts = {k: len(v) for k, v in fake.collections.items()}
            writes_after_first = len(fake.writes)

            # 3. Rerun with saved state file makes ZERO writes and ZERO duplicate records.
            rc = ir.main([
                "apply", "--bundle", str(FIXTURE_BUNDLE), "--base-url", base_url,
                "--token", "synthetic-token", "--state", str(state_path), "--report", str(rerun_report),
            ])
            self.assertEqual(rc, 0)
            self.assertEqual(len(fake.writes), writes_after_first)
            self.assertEqual({k: len(v) for k, v in fake.collections.items()}, snapshot_counts)
            rerun = json.loads(rerun_report.read_text(encoding="utf-8"))
            for sec, c in rerun["apply"]["counts"].items():
                self.assertEqual(c["created"], 0, sec)

    def test_dry_run_reports_unknown_missing_duplicate_and_ambiguous_with_zero_writes(self):
        fake = FakeTogavsuState()
        # Seed two practice areas with the same name and a conflicting trust account identity!
        fake.collections["practice_areas"].append({"id": "pa-1", "name": "Duplicate Area"})
        fake.collections["practice_areas"].append({"id": "pa-2", "name": "Duplicate Area"})
        fake.collections["trust_accounts"].append({
            "id": "ta-existing", "name": "Synthetic Rehearsal IOLTA", "bank": "Different Bank", "last_four": "9999",
        })
        fake.collections["trust_accounts"].append({
            "id": "ta-other", "name": "Other Trust Account", "bank": "Other Bank", "last_four": "1111",
        })
        fake.collections["invoices"].append({
            "id": "inv-existing", "number": "OTHER-99", "external_ref": "colliding-ext-ref",
        })
        fake.collections["custom_field_definitions"].append({
            "id": "cf-req-1", "record_type": "contact", "key": "required_bar_id", "label": "Bar ID", "field_type": "text", "required": True,
        })
        fake.collections["custom_field_definitions"].append({
            "id": "cf-conflict-type", "record_type": "matter", "key": "legacy_case_ref", "label": "Legacy Case Ref", "field_type": "money",
        })
        srv, base_url = start_fake_server(fake)
        self.addCleanup(srv.server_close)
        self.addCleanup(srv.shutdown)

        bad_bundle = copy.deepcopy(json.loads(FIXTURE_BUNDLE.read_text(encoding="utf-8")))
        bad_bundle["unexpected_top_key"] = "should_be_reported"
        bad_bundle["contacts"][0]["bogus_contact_field"] = 123
        bad_bundle["matters"][0]["practice_area_source_id"] = ""
        bad_bundle["matters"][0]["practice_area_name"] = "Duplicate Area"
        bad_bundle["matters"].append({
            "source_id": "m-dup",
            "number": "SYN-2023-001",  # duplicate matter number
            "name": "Missing Close Date Closed Matter",
            "practice_area_source_id": "pa-civil",
            "billing_type": "hourly",
            "status": "closed",  # missing closed_on
            "opened_on": "2023-01-20",
        })
        bad_bundle["matters"].append({
            "source_id": "m-whitespace-num",
            "number": "   ",
            "name": "Whitespace Number Matter",
            "practice_area_source_id": "pa-civil",
            "billing_type": "hourly",
            "status": "open",
            "opened_on": "2023-01-20",
        })
        bad_bundle["matters"].append({
            "source_id": "m-both-num",
            "number": "SYN-BOTH-1",
            "default_number": True,
            "name": "Conflicting Number Matter",
            "practice_area_source_id": "pa-civil",
            "billing_type": "hourly",
            "status": "open",
            "opened_on": "2023-01-20",
        })
        bad_bundle["trust_ledger_entries"].append({
            "source_id": "tl-cross-matter-inv",
            "trust_account_source_id": "ta-iolta",
            "contact_source_id": "c-jordan",
            "matter_source_id": "m-open-2",
            "invoice_source_id": "inv-2",  # inv-2 belongs to m-open-1, not m-open-2
            "entry_type": "transfer_to_operating",
            "amount_cents": 1000,
            "method": "other",
            "effective_on": "2023-04-25",
            "description": "Cross-matter trust transfer",
        })
        bad_bundle["conflict_records"].append({
            "source_id": 123,  # non-string source_id must be rejected
            "name": "Numeric ID Conflict",
            "relationship": "other",
            "scope": "client",
        })
        bad_bundle["invoices"][0]["status"] = "overdue"  # unmapped status
        bad_bundle["invoices"][0]["external_ref"] = "colliding-ext-ref"  # collides on target & lacks opening source
        bad_bundle["invoices"][0]["lines"][0]["quantity"] = 2  # unsupported line field
        bad_bundle["invoices"][0]["lines"][0]["source_id"] = "te-native-conflict"  # conflicts with time_entry_source_id
        del bad_bundle["invoices"][0]["lines"][0]["description"]  # missing required line description
        bad_bundle["invoices"][0]["payments"][1]["source_id"] = "inv-1-pay-1"  # duplicate linked payment source_id
        # Multi-client matter with competing primary flag & omitted payer on linked payment.
        bad_bundle["matter_parties"].append({
            "source_id": "mp-extra-client", "matter_source_id": "m-open-1", "contact_source_id": "c-jordan", "role": "client", "primary": True,
        })
        # Opening invoice with positive amount_paid_cents and no itemized payments must be rejected.
        bad_bundle["invoices"].append({
            "source_id": "inv-opening-no-pays",
            "matter_source_id": "m-open-1",
            "number": "SYN-OPEN-999",
            "issued_on": "2023-05-01",
            "status": "sent",
            "source": "api",
            "lines": [{"kind": "flat_fee", "description": "Opening balance", "amount_cents": 10000}],
            "subtotal_cents": 10000,
            "total_cents": 10000,
            "amount_paid_cents": 4000,
            "balance_due_cents": 6000,
        })
        del bad_bundle["invoices"][0]["payments"][0]["contact_source_id"]
        # Duplicate operating payment across invoice-linked and standalone payments.
        bad_bundle["payments"] = [{
            "source_id": "inv-1-pay-1", "contact_source_id": "c-avery", "matter_source_id": "m-open-1",
            "amount_cents": 15000, "method": "check", "reference_number": "SYN-CHK-101", "received_on": "2023-03-10",
        }]
        bad_bundle["setup"]["custom_field_definitions"].append({
            "source_id": "cf-required-new",
            "record_type": "matter",
            "key": "required_before_create",
            "label": "Required Before Create",
            "field_type": "text",
            "required": True,
            "create_if_missing": True,
        })
        bad_bundle["setup"]["custom_field_definitions"].append({
            "source_id": "cf-empty-pick",
            "record_type": "matter",
            "key": "empty_pick",
            "label": "Empty Pick List",
            "field_type": "pick_list",
            "create_if_missing": True,
        })
        bad_bundle["setup"]["custom_field_definitions"].append({
            "source_id": "cf-wrong-tid",
            "record_type": "matter",
            "key": "wrong_target_cf",
            "label": "Wrong Target CF",
            "field_type": "text",
            "target_id": "cf-req-1",  # actually belongs to record_type='contact', key='required_bar_id'
        })
        # Duplicate payment across invoice_payments and trust_payments (same source_id).
        bad_bundle["trust_payments"].append({
            "source_id": "inv-1-pay-1",
            "contact_source_id": "c-avery",
            "matter_source_id": "m-open-1",
            "trust_account_source_id": "ta-iolta",
            "amount_cents": 15000,
            "method": "check",
            "reference_number": "SYN-CHK-101",
            "received_on": "2023-03-10",
        })
        # Conflicting trust_account_name and trust_account_id selectors must be flagged as ambiguous.
        bad_bundle["trust_payments"][0].pop("trust_account_source_id", None)
        bad_bundle["trust_payments"][0]["trust_account_name"] = "Synthetic Rehearsal IOLTA"
        bad_bundle["trust_payments"][0]["trust_account_id"] = "ta-other"
        # Non-client contact on trust application and non-party contact on invoice payment.
        bad_bundle["contacts"].append({
            "source_id": "c-outsider",
            "kind": "person",
            "given_name": "Outside",
            "family_name": "Contact",
        })
        bad_bundle["invoices"][0]["payments"][1]["contact_source_id"] = "c-outsider"  # not a party on m-open-1
        bad_bundle["trust_applications"][0]["contact_source_id"] = "c-northstar"  # opposing party, not client on m-open-1
        # Duplicate reversal of the same trust entry with distinct reversal source_ids.
        bad_bundle["trust_reversals"].extend([
            {
                "source_id": "tr-rev-2",
                "reverses_source_id": "tp-2",
                "reason": "First reversal of tp-2",
                "effective_on": "2023-04-21",
            },
            {
                "source_id": "tr-rev-3",
                "reverses_source_id": "tp-2",
                "reason": "Duplicate reversal of tp-2",
                "effective_on": "2023-04-22",
            },
        ])
        # Duplicate billing of the same time entry across invoice lines.
        bad_bundle["invoices"][1]["lines"].append({
            "kind": "time",
            "time_entry_source_id": "te-1",
            "description": "Duplicate billed time entry",
            "amount_cents": 10000,
        })
        bad_bundle["invoices"][1]["status"] = "void"  # missing void_reason
        bad_bundle["invoices"][1]["write_off_cents"] = 500  # missing write_off_reason
        bad_bundle["trust_ledger_entries"][0]["source_id"] = "tp-1"  # collides with trust_payments
        del bad_bundle["trust_ledger_entries"][0]["check_number"]  # check withdrawal missing check_number
        bad_bundle["trust_reversals"][0]["reverses_source_id"] = "tp-1"  # ambiguous across trust sections

        with tempfile.TemporaryDirectory() as tmp:
            tmp_dir = pathlib.Path(tmp)
            # Copy fixture files so file checks don't mask other findings.
            files_dir = tmp_dir / "files"
            files_dir.mkdir()
            for src in (FIXTURE_BUNDLE.parent / "files").iterdir():
                (files_dir / src.name).write_bytes(src.read_bytes())
            bpath = tmp_dir / "bad.json"
            rpath = tmp_dir / "report.json"
            bpath.write_text(json.dumps(bad_bundle), encoding="utf-8")

            rc = ir.main([
                "dry-run", "--bundle", str(bpath), "--base-url", base_url,
                "--token", "synthetic-token", "--report", str(rpath),
            ])
            self.assertEqual(rc, 2)
            self.assertEqual(fake.writes, [])
            rep = json.loads(rpath.read_text(encoding="utf-8"))
            findings = rep["validation"]["findings"]
            self.assertFalse(rep["validation"]["ok"])
            self.assertGreaterEqual(len(findings["unknown_fields"]), 3)
            self.assertTrue(any(f["section"] == "invoice_lines" and f["field"] == "quantity" for f in findings["unknown_fields"]))
            self.assertTrue(any(f["field"] == "closed_on" for f in findings["missing_required"]))
            self.assertTrue(any(f["section"] == "contacts" and f["field"] == "custom_fields.required_bar_id" for f in findings["missing_required"]))
            self.assertTrue(any(f["section"] == "matters" and f.get("source_id") == "m-whitespace-num" and f["field"] == "number" for f in findings["missing_required"]))
            self.assertTrue(any(f["section"] == "setup.custom_field_definitions" and f["field"] == "options" for f in findings["missing_required"]))
            self.assertTrue(any(f["section"] == "invoice_lines" and f["field"] == "description" for f in findings["missing_required"]))
            self.assertTrue(any(f["section"] == "invoices" and f["field"] == "void_reason" for f in findings["missing_required"]))
            self.assertTrue(any(f["section"] == "invoices" and f["field"] == "payments" and f.get("source_id") == "inv-opening-no-pays" for f in findings["missing_required"]))
            self.assertTrue(any(f["section"] == "invoices" and f["field"] == "write_off_reason" for f in findings["missing_required"]))
            self.assertTrue(any(f["section"] == "trust_ledger_entries" and f["field"] == "check_number" for f in findings["missing_required"]))
            self.assertTrue(any(f["field"] == "number" and f["value"] == "SYN-2023-001" for f in findings["duplicates"]))
            self.assertTrue(any(f["section"] == "invoices" and f["field"] == "external_ref" for f in findings["duplicates"]))
            self.assertTrue(any(f["section"] == "invoice_lines" and f["field"] == "time_entry_source_id" and f["value"] == "te-1" for f in findings["duplicates"]))
            self.assertTrue(any(f["section"] == "invoice_payments" and f["value"] == "inv-1-pay-1" for f in findings["duplicates"]))
            self.assertTrue(any(f["section"] == "trust_payments" and f["value"] == "inv-1-pay-1" for f in findings["duplicates"]))
            self.assertTrue(any(f["section"] == "payments" and f["value"] == "inv-1-pay-1" for f in findings["duplicates"]))
            self.assertTrue(any(f["section"] == "trust_reversals" and f["field"] == "reverses_source_id" and f["value"] == "tp-2" for f in findings["duplicates"]))
            self.assertTrue(any(f["field"] == "practice_area_name" for f in findings["ambiguous_mappings"]))
            self.assertTrue(any(f["section"] == "matters" and f.get("source_id") == "m-both-num" and f["field"] == "number,default_number" for f in findings["ambiguous_mappings"]))
            self.assertTrue(any(f["section"] == "trust_ledger_entries" and f.get("source_id") == "tl-cross-matter-inv" and f["field"] == "invoice_source_id" for f in findings["ambiguous_mappings"]))
            self.assertTrue(any(f["section"] == "matter_parties" and f["field"] == "primary" for f in findings["ambiguous_mappings"]))
            self.assertTrue(any(f["section"] == "setup.custom_field_definitions" and f["field"] == "target_id" for f in findings["ambiguous_mappings"]))
            self.assertTrue(any(f["section"] == "setup.custom_field_definitions" and f["field"] == "field_type" for f in findings["ambiguous_mappings"]))
            self.assertTrue(any(f["section"] == "invoice_lines" and "source_id" in f["field"] and "time_entry_source_id" in f["field"] for f in findings["ambiguous_mappings"]))
            self.assertTrue(any(f["section"] == "invoice_payments" and f["field"] == "contact_source_id" and f.get("value") == "c-outsider" for f in findings["ambiguous_mappings"]))
            self.assertTrue(any(f["section"] == "trust_applications" and f["field"] == "contact_source_id" and f.get("value") == "c-northstar" for f in findings["ambiguous_mappings"]))
            self.assertTrue(any(f["section"] == "trust_payments" and "trust_account_id" in f["field"] for f in findings["ambiguous_mappings"]))
            self.assertTrue(any(f["section"] == "setup.trust_accounts" for f in findings["ambiguous_mappings"]))
            self.assertTrue(any(f["section"] == "trust_reversals" and f["field"] == "reverses_source_id" for f in findings["ambiguous_mappings"]))
            self.assertTrue(any(f["field"] == "status" and f["value"] == "overdue" for f in findings["invalid_values"]))
            self.assertTrue(any(f["field"] == "external_ref" for f in findings["invalid_values"]))
            self.assertTrue(any(f["section"] == "setup.custom_field_definitions" and f["field"] == "required" for f in findings["invalid_values"]))
            self.assertTrue(any(f["section"] == "contacts" and f["field"] == "custom_fields.required_bar_id" for f in findings["invalid_values"]))
            self.assertTrue(any(f["section"] == "conflict_records" and f["field"] == "source_id" and f["value"] == 123 for f in findings["invalid_values"]))

            # Applying the same invalid bundle aborts with zero writes.
            rc_apply = ir.main([
                "apply", "--bundle", str(bpath), "--base-url", base_url,
                "--token", "synthetic-token", "--state", str(tmp_dir / "bad-state.json"), "--report", str(rpath),
            ])
            self.assertEqual(rc_apply, 2)
            self.assertTrue(json.loads(rpath.read_text(encoding="utf-8")).get("aborted"))
            self.assertEqual(fake.writes, [])

    def test_reconcile_detects_extra_records_and_mismatched_state_bundle_id(self):
        fake = FakeTogavsuState(page_size=2)
        srv, base_url = start_fake_server(fake)
        self.addCleanup(srv.server_close)
        self.addCleanup(srv.shutdown)

        with tempfile.TemporaryDirectory() as tmp:
            tmp_dir = pathlib.Path(tmp)
            state_path = tmp_dir / "state.json"
            apply_report = tmp_dir / "apply.json"
            recon_report = tmp_dir / "recon.json"

            rc = ir.main([
                "apply", "--bundle", str(FIXTURE_BUNDLE), "--base-url", base_url,
                "--token", "synthetic-token", "--state", str(state_path), "--report", str(apply_report),
            ])
            self.assertEqual(rc, 0)

            # Inject an unexpected extra payment, misdirect an invoice's matter_id, swap a linked payment's payer,
            # and tamper with note title, file name, and file version media_type.
            fake.collections["payments"].append({
                "id": fake.next_id("pay"), "matter_id": fake.collections["matters"][0]["id"],
                "destination": "operating", "status": "completed", "amount_cents": 100,
            })
            fake.collections["payments"][0]["contact_id"] = fake.collections["contacts"][1]["id"]
            fake.collections["invoices"][0]["matter_id"] = fake.collections["matters"][1]["id"]
            fake.collections["notes"][0]["title"] = "Tampered Note Title"
            fake.collections["files"][0]["name"] = "tampered-name.txt"
            fake.file_versions[fake.collections["files"][0]["id"]][0]["media_type"] = "application/pdf"

            rc_recon = ir.main([
                "reconcile", "--bundle", str(FIXTURE_BUNDLE), "--base-url", base_url,
                "--token", "synthetic-token", "--state", str(state_path), "--report", str(recon_report),
            ])
            self.assertEqual(rc_recon, 1)
            rep = json.loads(recon_report.read_text(encoding="utf-8"))["reconciliation"]
            self.assertFalse(rep["ok"])
            self.assertTrue(any(m["kind"] == "record_counts" and m["source_id"] == "payments" for m in rep["mismatches"]))
            self.assertTrue(any(m["kind"] == "invoice_payment" and m["field"] == "readback" for m in rep["mismatches"]))
            self.assertTrue(any(m["kind"] == "invoice" and m["field"] == "matter_id" for m in rep["mismatches"]))
            self.assertTrue(any(m["kind"] == "invoice_totals" for m in rep["mismatches"]))
            self.assertTrue(any(m["kind"] == "note" and m["field"] == "title" for m in rep["mismatches"]))
            self.assertTrue(any(m["kind"] == "file" and m["field"] == "name" for m in rep["mismatches"]))
            self.assertTrue(any(m["kind"] == "file" and m["field"] == "version.media_type" for m in rep["mismatches"]))

            # State file belonging to another bundle_id is refused.
            other_bundle = copy.deepcopy(json.loads(FIXTURE_BUNDLE.read_text(encoding="utf-8")))
            other_bundle["bundle_id"] = "other-rehearsal-bundle"
            other_path = tmp_dir / "other.json"
            other_path.write_text(json.dumps(other_bundle), encoding="utf-8")
            rc_other = ir.main([
                "dry-run", "--bundle", str(other_path), "--base-url", base_url,
                "--token", "synthetic-token", "--state", str(state_path),
            ])
            self.assertEqual(rc_other, 2)


if __name__ == "__main__":
    unittest.main()
