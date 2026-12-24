"""LawLab-only OpenAI-compatible gateway. No provider keys enter a build container.
Reserve a conservative maximum per paid call; never refund a same-day reservation.
An ambiguous call remains reserved across midnight until an operator reconciles it.
"""
import datetime as dt
import hmac
import hashlib
import secrets
import json
import os
import re
import sqlite3
import subprocess
import urllib.error
import urllib.parse
import urllib.request
from decimal import Decimal
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from zoneinfo import ZoneInfo

FREE = {"beam-contributor", "nemotron-3.5-lightning-free", "glyph-cluster", "flint-v1.1"}
PAID = "deepseek-v4.1-flash-1214"
LOCAL = {"qwen4-xenithium-b70-1": 19091, "qwen4-xenithium-b70-2": 19092}
MODELS = {"local": set(LOCAL), "zen": {"deepseek-v4.1-flash-free"}, "openrouter": {"openrouter/free"},
          "cheaper-free": FREE, "cheaper-paid": {PAID}}
CAP_CENTS = 3900
# Max catalog context AND max output, each rounded up to 1.05M tokens;
# 80% minimum discount on list input <= $0.30/M and output <= $1.20/M.
# 1.05 * (0.30 + 1.20) * .20 = $0.315, rounded UP to $0.32.
RESERVE_CENTS = 32
ZONE = ZoneInfo("America/Chicago")
PRIVATE = re.compile(r"ci_live_[A-Za-z0-9_-]{12,}|sk-or-v1-[A-Za-z0-9_-]{12,}|gh[pousr]_[A-Za-z0-9_]{15,}|github_pat_[A-Za-z0-9_]{15,}|-----BEGIN [A-Z ]*PRIVATE KEY-----|sk-[A-Za-z0-9_-]{20,}", re.I)


def today():
    return dt.datetime.now(ZONE).date().isoformat()


class Budget:
    def __init__(self, path):
        self.path = path
        with sqlite3.connect(path) as db:
            db.execute("CREATE TABLE IF NOT EXISTS calls (id INTEGER PRIMARY KEY, day TEXT NOT NULL, finished TEXT, cents INTEGER NOT NULL)")

    def reserve(self, day):
        with sqlite3.connect(self.path, timeout=30) as db:
            db.execute("BEGIN IMMEDIATE")
            used, = db.execute("SELECT COALESCE(SUM(cents),0) FROM calls WHERE day=? OR finished=? OR finished IS NULL", (day, day)).fetchone()
            if used + RESERVE_CENTS > CAP_CENTS:
                raise Rejected(429, "Daily $39 spend limit reached")
            return db.execute("INSERT INTO calls(day,cents) VALUES(?,?)", (day, RESERVE_CENTS)).lastrowid

    def finish(self, ident, day):
        with sqlite3.connect(self.path, timeout=30) as db:
            db.execute("UPDATE calls SET finished=? WHERE id=?", (day, ident))


class Rejected(Exception):
    def __init__(self, status, message):
        self.status, self.message = status, message


def request(url, key="", body=None):
    headers = {"Accept": "application/json"}
    if key:
        headers["Authorization"] = "Bearer " + key
    if body is not None:
        headers["Content-Type"] = "application/json"
        body = json.dumps(body).encode()
    # Do not follow redirects with provider credentials.
    class NoRedirect(urllib.request.HTTPRedirectHandler):
        def redirect_request(self, *args, **kwargs):
            return None
    with urllib.request.build_opener(NoRedirect()).open(urllib.request.Request(url, data=body, headers=headers), timeout=300) as response:
        return response.read(32 * 1024 * 1024 + 1), response.headers.get("Content-Type", "application/json")


def prepare(worker, body, policy):
    model = body.get("model")
    if model not in MODELS.get(worker, set()):
        raise Rejected(403, "Model not on approved allowlist")
    if worker != "local":
        if PRIVATE.search(json.dumps(body)):
            raise Rejected(403, "Credential-shaped content refused")
        if worker != "cheaper-paid" and not policy.get("allow_non_zdr_public_build", False):
            raise Rejected(429, "Non-ZDR public build permission not enabled")
    allowed = {"model", "messages", "tools", "tool_choice", "temperature", "top_p", "stop", "stream",
               "stream_options", "response_format", "max_tokens", "max_completion_tokens", "reasoning_effort"}
    if set(body) - allowed or not isinstance(body.get("messages"), list):
        raise Rejected(400, "Unsupported request parameters")
    # Text/code only; no image/audio/file inputs or remote URLs.
    for msg in body["messages"]:
        if not isinstance(msg, dict) or not isinstance(msg.get("content"), (str, type(None), list)):
            raise Rejected(400, "Invalid message")
        if isinstance(msg.get("content"), list) and any(not isinstance(p, dict) or p.get("type") != "text" or not isinstance(p.get("text"), str) for p in msg["content"]):
            raise Rejected(403, "Only text messages are allowed")
    body = dict(body)
    cap = body.pop("max_completion_tokens", body.get("max_tokens", 16384))
    if type(cap) is not int or cap < 1:
        raise Rejected(400, "Invalid token cap")
    body["max_tokens"] = min(cap, 16384)
    if worker == "cheaper-paid":
        body.update(zdr=True, min_discount_percent=80)
    if worker == "cheaper-free":
        body.update(min_discount_percent=0)
    return body


def check_catalog(model, row, paid):
    try:
        p = row["pricing"]
        rates = [Decimal(str(p[k])) for k in ("list_input_per_million", "list_output_per_million")]
        if any(not x.is_finite() or x < 0 for x in rates):
            raise ValueError()
        if paid:
            if rates[0] > Decimal(".30") or rates[1] > Decimal("1.20") or not 0 < row["context_length"] <= 1050000 or not 0 < row["max_output_tokens"] <= 1050000:
                raise ValueError()
            if p.get("zero_data_retention_route") in (None, "none"):
                raise ValueError()
        else:
            if any(rates) or any(Decimal(str(p[k])) != 0 for k in ("input_per_million", "output_per_million", "cache_read_input_per_million", "cache_write_input_per_million")):
                raise ValueError()
    except (KeyError, TypeError, ValueError, ArithmeticError):
        raise Rejected(429, "Cannot establish provider price ceiling") from None


class Gateway:
    def __init__(self, root, state):
        self.root, self.state = root, state
        self.budget = Budget(root / "build-budget.sqlite3")
        self.token = (root / "build-gateway.token").read_text().strip()
        self.lease_db = root / "build-budget.sqlite3"
        with sqlite3.connect(self.lease_db) as db:
            db.execute("CREATE TABLE IF NOT EXISTS scoped_leases (run TEXT PRIMARY KEY, job TEXT UNIQUE NOT NULL, token_hash TEXT NOT NULL)")

    def scoped_record(self, run_id, worker, model):
        # A scoped URL is valid only while the controller's exact durable run is admitted;
        # it does not release the legacy gateway or either global STOP.
        for scope, allowed in (("t3", {318, 313, 408, 409, 410, 411, 415}), ("pasu", set(range(362, 367)))):
            state = self.state / (".build-state-scoped-" + scope)
            if (state / "STOP").exists():
                continue
            try:
                released = json.loads((state / "requests.json").read_text())
                records = json.loads((state / "lane-agents.json").read_text())
            except (OSError, ValueError):
                continue
            for agent_id, agent in records.items():
                runs = agent.get("runs", [])
                if not runs or agent.get("retired") or agent.get("pr") not in allowed or released.get(str(agent["pr"])) != agent.get("contract_digest") or not agent.get("contract_digest"):
                    continue
                run = runs[-1]
                number = agent["pr"]
                if any(aid != agent_id and other.get("pr") == number and not other.get("retired")
                       for aid, other in records.items()):
                    continue
                owner = scope
                transfer = agent.get("owner_transfer", {})
                if number == 364 and transfer:
                    if transfer.get("to") != "t3" or transfer.get("contract") != agent["contract_digest"]:
                        continue
                    owner = "t3"
                workers = {"openrouter", "cheaper-free", "cheaper-paid"} if owner == "t3" else {"local"}
                if worker not in workers:
                    continue
                if (agent["task"] != "pr-" + str(agent["pr"]) or run["id"] != run_id or
                        run["worker"] != worker or model not in agent.get("model", "").split(",") or
                        any(run.get(k) for k in ("published", "rejected", "refused", "lost", "stopped"))):
                    continue
                try:
                    elapsed = dt.datetime.now(dt.timezone.utc) - dt.datetime.fromisoformat(run["dispatched_at"])
                    if dt.timedelta(0) <= elapsed <= dt.timedelta(hours=5):
                        return agent_id, agent, run
                except (ValueError, TypeError):
                    pass
        return None

    def scoped_run(self, run_id, worker, model, token=""):
        if not token or not self.scoped_record(run_id, worker, model):
            return False
        with sqlite3.connect(self.lease_db) as db:
            lease = db.execute("SELECT token_hash FROM scoped_leases WHERE run=?", (run_id,)).fetchone()
        return bool(lease and hmac.compare_digest(lease[0], hashlib.sha256(token.encode()).hexdigest()))

    def verify_job(self, credential, run_id, body):
        # Dedicated admission key is present only in the trusted pre-checkout
        # step. Workers receive a random, single-run lease, never this key.
        job, sep, signature = credential.partition(":")
        if not sep or not re.fullmatch(r"[0-9]+", job):
            raise Rejected(403, "Invalid admission identity")
        key = (self.root / "scoped-admission.key").read_text().strip()
        raw = json.dumps(body, sort_keys=True, separators=(",", ":")).encode()
        expected = hmac.new(key.encode(), job.encode() + b"\n" + raw, hashlib.sha256).hexdigest()
        if not key or not hmac.compare_digest(expected, signature):
            raise Rejected(403, "Invalid admission signature")
        result = subprocess.run(["/usr/bin/gh", "api",
            "repos/CharitonMedia/togavsu/actions/runs/" + job], capture_output=True, check=True, timeout=20)
        metadata = json.loads(result.stdout)
        if (str(metadata.get("id")) != job or metadata.get("display_title") != "Lane " + run_id or
                metadata.get("path") != ".github/workflows/lane-agent.yml" or metadata.get("head_branch") != "main" or
                metadata.get("event") != "workflow_dispatch" or metadata.get("run_attempt") != 1
                or (metadata.get("actor") or {}).get("login") != "pattalkslaw-del"):
            raise Rejected(403, "Workflow run is not the durable assignment")
        return job

    def admit(self, body, credential):
        run_id, worker, models = body["run"], body["worker"], body["model"]
        found = self.scoped_record(run_id, worker, models.split(",")[0])
        if not found:
            raise Rejected(403, "No durable scoped dispatch")
        agent_id, agent, run = found
        expected = {"run": run["id"], "worker": run["worker"], "model": agent["model"],
                    "task": agent["task"], "branch": agent["branch"], "base": run["base"],
                    "agent": agent_id,
                    "prompt_z": run["prompt_z"]}
        if body != expected:
            raise Rejected(403, "Dispatch inputs differ from durable assignment")
        job = self.verify_job(credential, run_id, body)
        token = secrets.token_urlsafe(32)
        try:
            with sqlite3.connect(self.lease_db, timeout=30) as db:
                db.execute("INSERT INTO scoped_leases(run, job, token_hash) VALUES(?,?,?)",
                           (run_id, job, hashlib.sha256(token.encode()).hexdigest()))
        except sqlite3.IntegrityError:
            raise Rejected(403, "Duplicate scoped job admission") from None
        return token

    def call(self, worker, body, run_id=None, token=""):
        if run_id:
            if not self.scoped_run(run_id, worker, body.get("model"), token):
                raise Rejected(429, "Scoped run is not admitted")
        elif all((self.state / d / "STOP").exists() for d in (".build-state", ".build-state-batch2")):
            raise Rejected(429, "Controllers are on hold")
        policy = json.loads((self.root / "build-model-policy.json").read_text())
        if worker != "local" and (self.token in json.dumps(body) or (token and token in json.dumps(body))):
            raise Rejected(403, "Gateway credential refused")
        body = prepare(worker, body, policy)
        model = body["model"]
        key = ""
        reservation = None
        if worker == "local":
            url = f"http://127.0.0.1:{LOCAL[model]}/v1/chat/completions"
        elif worker == "zen":
            url = "https://opencode.ai/zen/v1/chat/completions"
        elif worker == "openrouter":
            url = "https://openrouter.ai/api/v1/chat/completions"
            key = (self.root / "openrouter.key").read_text().strip()
        else:
            base = "https://api.cheaperinference.com/v1"
            key = (self.root / "cheaperinference.key").read_text().strip()
            catalog, _ = request(base + "/models", key)
            row = next((r for r in json.loads(catalog)["data"] if r["id"] == model), {})
            check_catalog(model, row, worker == "cheaper-paid")
            if worker == "cheaper-paid":
                if not policy.get("paid_enabled", False):
                    raise Rejected(429, "Paid dispatch is disabled")
                # Reserve before the upstream request. A timeout, crash or ambiguous response never refunds it.
                reservation = self.budget.reserve(today())
            url = base + "/chat/completions"
        try:
            data, content = request(url, key, body)
        except urllib.error.HTTPError as e:
            # Avoid sending upstream error bodies (which can echo credentials or prompt content).
            if reservation is not None and 400 <= e.code < 500:
                self.budget.finish(reservation, today())
            raise Rejected(429 if e.code in (402, 404, 429, 503) else 502, "Provider refused request") from None
        if reservation is not None:
            self.budget.finish(reservation, today())
        if (key and key.encode() in data) or self.token.encode() in data or (token and token.encode() in data):
            raise Rejected(502, "Credential-shaped provider response withheld")
        if len(data) > 32 * 1024 * 1024:
            raise Rejected(502, "Provider response too large")
        return data, content


def serve():
    root = Path(os.environ.get("BUILD_GATEWAY_ROOT", Path.home() / ".config/togavsu-controller"))
    state = Path(os.environ.get("BUILD_GATEWAY_STATE", Path.home() / "togavsu-control"))
    if not (root / "build-budget.sqlite3").is_file():
        raise SystemExit("Missing budget ledger; refusing to start")
    gateway = Gateway(root, state)

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass  # Never log content, headers or provider credentials.

        def reply(self, status, data, content="application/json"):
            self.send_response(status)
            self.send_header("Content-Type", content)
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        def do_POST(self):
            try:
                auth = self.headers.get("Authorization", "")
                if not auth.startswith("Bearer "):
                    raise Rejected(403, "Unauthorized gateway call")
                token = auth[7:]
                if self.path == "/scoped/admit":
                    length = int(self.headers.get("Content-Length", "0"))
                    if not 0 < length <= 4 * 1024 * 1024:
                        raise Rejected(400, "Invalid request size")
                    body = json.loads(self.rfile.read(length))
                    self.reply(200, json.dumps({"token": gateway.admit(body, token)}).encode())
                    return
                match = re.fullmatch(r"(?:/scoped/(run-[0-9a-f-]{36}))?/([a-z-]+)/v1/chat/completions", self.path)
                if not match or match[2] not in MODELS:
                    raise Rejected(404, "Unsupported endpoint")
                if not match[1] and not hmac.compare_digest(token, gateway.token):
                    raise Rejected(403, "Unauthorized gateway call")
                length = int(self.headers.get("Content-Length", "0"))
                if not 0 < length <= 4 * 1024 * 1024:
                    raise Rejected(400, "Invalid request size")
                body = json.loads(self.rfile.read(length))
                data, content = gateway.call(match[2], body, match[1], token if match[1] else "")
                self.reply(200, data, content)
            except Rejected as e:
                self.reply(e.status, json.dumps({"error": {"message": e.message}}).encode())
            except Exception:
                self.reply(429, b'{"error":{"message":"Gateway unavailable; request held"}}')

    ThreadingHTTPServer((os.environ["BUILD_GATEWAY_BIND"], 18739), Handler).serve_forever()


if __name__ == "__main__":
    serve()
