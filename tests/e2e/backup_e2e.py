"""Backup and restore over the running Compose stack (AC-018, AC-040, AC-050).

usage: python3 -m tests.e2e.backup_e2e STEP BASE_URL STATE_FILE [ARGS...]

Steps, run in order by scripts/ci/test-backup-e2e.sh. Each step reads and updates
STATE_FILE and prints "PASS: ..." only after its assertions ran.

  setup               first-run setup, a staff user, tokens, synthetic records and files
  denied              the staff session and token get 403 on every backup route
  hashes OUT          SHA-256 of every file version and rendition, downloaded via the API
  destinations        add network path and S3 destinations and test them
  backup NET S3 OUT   back up, download to OUT over REST and again in parts over /mcp,
                      compare with the destination copies
  mcp                 the backup tools are offered on /mcp to an admin token
  resetup             first-run on the wiped install with the same backup passphrase,
                      and an admin token for the restore bot
  restore ARCHIVE     upload whole over REST and in parts over MCP; delete the held
                      copy, call off a countdown, schedule the actual import via MCP,
                      check the countdown, imported bytes and restored audit rows
  signin              the original admin signs in again (password and TOTP) and
                      reads that the restore finished

Synthetic data only. The local Caddy CA is not trusted, so TLS is not verified.
"""
import base64
import calendar
import hashlib
import json
import os
import re
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

from tests.e2e.first_run import Client, totp, read_setup_code

PASSPHRASE = "backup-e2e-synthetic-passphrase"
ADMIN = {"email": "avery@firm.example", "password": "backup-e2e-admin-password", "name": "Avery Admin"}
SECOND = {"email": "second@firm.example", "password": "backup-e2e-second-password", "name": "Sam Second"}
STAFF = {"email": "staff@firm.example", "password": "backup-e2e-staff-password", "name": "Riley Staff"}


def fail(msg):
    raise SystemExit("FAIL: " + msg)


def load(path):
    with open(path) as f:
        return json.load(f)


def save(path, state):
    with open(path, "w") as f:
        json.dump(state, f, indent=1)


def raw(c, method, path, data=None, headers=None, bearer=None, timeout=120):
    """A request with a raw body; returns (status, bytes)."""
    req = urllib.request.Request(c.base + path, data=data, method=method)
    for k, v in (headers or {}).items():
        req.add_header(k, v)
    if bearer:
        req.add_header("Authorization", "Bearer " + bearer)
    else:
        if c.csrf and method not in ("GET", "HEAD"):
            req.add_header("X-CSRF-Token", c.csrf)
        if c.cookies:
            req.add_header("Cookie", "; ".join("%s=%s" % kv for kv in c.cookies.items()))
    try:
        with c.opener.open(req, timeout=timeout) as res:
            return res.status, res.read()
    except urllib.error.HTTPError as err:
        return err.code, err.read()


def jcall(c, method, path, body=None, bearer=None):
    data = None if body is None else json.dumps(body).encode()
    hdr = {"Content-Type": "application/json"} if data is not None else {}
    status, out = raw(c, method, path, data, hdr, bearer)
    try:
        doc = json.loads(out or b"null")
    except ValueError:
        doc = None
    return status, doc, out


def must(c, want, method, path, body=None, bearer=None):
    status, doc, out = jcall(c, method, path, body, bearer)
    if status != want:
        fail("%s %s: want %d, got %d: %s" % (method, path, want, status, out[:400]))
    return doc


def mcp_call(c, bearer, name, arguments):
    """One tools/call on /mcp; returns (is_error, structuredContent)."""
    status, doc, out = jcall(c, "POST", "/mcp", {"jsonrpc": "2.0", "id": 1, "method": "tools/call",
                                                "params": {"name": name, "arguments": arguments}}, bearer)
    if status != 200 or not doc or "result" not in doc:
        fail("mcp %s: %d %s" % (name, status, out[:300]))
    result = doc["result"]
    return result.get("isError") is True, result.get("structuredContent") or {}


# Over /mcp an answer carries at most 16 MiB and a request at most 4 MiB, so a
# backup moves in parts: 8 MiB down and 2 MiB up, as docs/api/mcp.md says. Each
# part is also at most a third of the archive, so even a small archive moves in
# several parts.
MCP_DOWNLOAD_PART = 8 << 20
MCP_UPLOAD_PART = 2 << 20


def part_size(total, most):
    return max(1, min(most, (total + 2) // 3))


def mcp_download_backup(c, bearer, backup_id):
    """Download a backup archive in ranges through downloadBackup; returns its bytes."""
    is_err, meta = mcp_call(c, bearer, "getBackup", {"path": {"backup_id": backup_id}})
    if is_err or not meta.get("checksum") or not meta.get("bytes"):
        fail("mcp getBackup %s: %s" % (backup_id, meta))
    total = int(meta["bytes"])
    size = part_size(total, MCP_DOWNLOAD_PART)
    parts = []
    off = 0
    while off < total:
        last = min(off + size, total) - 1
        is_err, out = mcp_call(c, bearer, "downloadBackup",
                               {"path": {"backup_id": backup_id}, "headers": {"Range": "bytes=%d-%d" % (off, last)}})
        if is_err or out.get("content_range") != "bytes %d-%d/%d" % (off, last, total) or out.get("total_bytes") != total:
            fail("mcp downloadBackup bytes %d-%d of %d: %s" % (off, last, total, {k: v for k, v in out.items() if k != "body_base64"}))
        chunk = base64.b64decode(out.get("body_base64") or "")
        if len(chunk) != last - off + 1 or out.get("bytes") != len(chunk):
            fail("mcp downloadBackup bytes %d-%d sent %d bytes" % (off, last, len(chunk)))
        parts.append(chunk)
        off = last + 1
    if len(parts) < 2:
        fail("mcp download of %d bytes took %d part" % (total, len(parts)))
    is_err, out = mcp_call(c, bearer, "downloadBackup", {"path": {"backup_id": backup_id}, "headers": {"Range": "bytes=%d-" % total}})
    if not is_err or out.get("status") != 416 or out.get("code") != "range_not_satisfiable":
        fail("mcp downloadBackup past the end: %s" % out)
    body = b"".join(parts)
    if hashlib.sha256(body).hexdigest() != meta["checksum"]:
        fail("archive downloaded over /mcp does not match getBackup's checksum")
    return body, len(parts)


def mcp_upload_backup(c, bearer, backup_id, body):
    """Upload an archive in parts through createBackupUpload; returns the last answer."""
    total = len(body)
    size = part_size(total, MCP_UPLOAD_PART)
    token, off, n, answer = None, 0, 0, None
    while off < total:
        last = min(off + size, total) - 1
        args = {"query": {"upload_token": token} if token else {"backup_id": backup_id},
                "idempotency_key": "e2e-restore-part-%d" % n,
                "headers": {"Content-Range": "bytes %d-%d/%d" % (off, last, total)},
                "body_base64": base64.b64encode(body[off:last + 1]).decode()}
        is_err, answer = mcp_call(c, bearer, "createBackupUpload", args)
        done = last + 1 == total
        if is_err or answer.get("next_offset") != last + 1 or answer.get("complete") is not done:
            fail("mcp createBackupUpload bytes %d-%d of %d: %s" % (off, last, total, answer))
        if token is None:
            token = answer.get("upload_token")
            if not token:
                fail("mcp createBackupUpload gave no upload_token: %s" % answer)
            # A retry with the same key, range and bytes replays the first answer.
            is_err, again = mcp_call(c, bearer, "createBackupUpload", args)
            if is_err or again != answer:
                fail("mcp createBackupUpload retry of the first part: %s, want %s" % (again, answer))
        elif answer.get("upload_token") != token:
            fail("mcp createBackupUpload part %d moved to upload %s" % (n, answer.get("upload_token")))
        off, n = last + 1, n + 1
    if n < 2:
        fail("mcp upload of %d bytes took %d part" % (total, n))
    if answer.get("checksum") != hashlib.sha256(body).hexdigest() or answer.get("bytes") != total:
        fail("mcp upload receipt does not match the archive: %s" % answer)
    return answer, n


def held_with_checksum(c, bearer, checksum):
    """The backups the supervisor holds whose SHA-256 is checksum, read over /mcp and REST."""
    is_err, out = mcp_call(c, bearer, "listBackup", {})
    if is_err or not isinstance(out.get("data"), list):
        fail("mcp listBackup: %s" % out)
    over_mcp = sorted(b["id"] for b in out["data"] if b.get("checksum") == checksum)
    over_rest = sorted(b["id"] for b in must(c, 200, "GET", "/api/v1/backups", bearer=bearer)["data"]
                       if b.get("checksum") == checksum)
    if over_mcp != over_rest:
        fail("listBackup over /mcp gives %s and over REST %s for sha256 %s" % (over_mcp, over_rest, checksum))
    return over_mcp


def drop_held_archive(c, bearer, checksum):
    """Delete every held backup with this SHA-256, so a restore of an upload with the
    same bytes cannot fall back to the supervisor's copy; returns how many it deleted."""
    held = held_with_checksum(c, bearer, checksum)
    for backup_id in held:
        is_err, out = mcp_call(c, bearer, "deleteBackup", {"path": {"backup_id": backup_id},
                                                           "idempotency_key": "e2e-drop-held-" + backup_id})
        if is_err:
            fail("mcp deleteBackup %s: %s" % (backup_id, out))
    left = held_with_checksum(c, bearer, checksum)
    if left:
        fail("the supervisor still holds %s with the upload's sha256 %s; createRestore would restore that copy "
             "by id and never import the bytes sent over /mcp" % (left, checksum))
    return len(held)


def client(base, state, who="admin"):
    s = state[who]
    c = Client(base, dict(s["cookies"]))
    c.csrf = s["csrf"]
    return c


def sign_in(base, user, secret=None):
    """Password then TOTP; a user without two-factor enrolls. Returns (client, secret)."""
    c = Client(base)
    res = c.must(200, "POST", "/api/v1/auth/login", {"email": user["email"], "password": user["password"]})
    if res.get("enrollment_token"):
        e = c.must(200, "POST", "/api/v1/auth/totp/enroll", {"enrollment_token": res["enrollment_token"]})
        secret = e["secret"]
        res = c.must(200, "POST", "/api/v1/auth/totp/confirm", {"enrollment_token": e["enrollment_token"], "code": totp(secret)})
    elif res.get("totp_token"):
        if not secret:
            fail("%s needs a TOTP code and no secret is saved" % user["email"])
        res = c.must(200, "POST", "/api/v1/auth/totp", {"totp_token": res["totp_token"], "code": totp(secret)})
    if res.get("status") != "authenticated":
        fail("sign-in of %s did not authenticate: %s" % (user["email"], res))
    c.csrf = res["csrf_token"]
    return c, secret


def first_run(base, admin):
    c = Client(base)
    if c.must(200, "GET", "/api/v1/setup") != {"ready": False, "setup_code_required": True}:
        fail("the install is not waiting for first-run setup")
    enroll = c.must(201, "POST", "/api/v1/setup", {
        "setup_code": read_setup_code(), "firm_name": "Backup Synthetic Firm", "time_zone": "America/Chicago", "admin_name": admin["name"],
        "admin_email": admin["email"], "password": admin["password"], "backup_passphrase": PASSPHRASE})
    done = c.must(200, "POST", "/api/v1/auth/totp/confirm",
                  {"enrollment_token": enroll["enrollment_token"], "code": totp(enroll["secret"])})
    if done.get("status") != "authenticated":
        fail("two-factor confirm did not sign in: %s" % done)
    c.csrf = done["csrf_token"]
    if c.must(200, "GET", "/api/v1/setup") != {"ready": True}:
        fail("install is not ready after setup")
    return c, enroll["secret"]


def upload(c, matter, name, media, body):
    sha = hashlib.sha256(body).hexdigest()
    up = must(c, 201, "POST", "/api/v1/file-uploads",
              {"file_name": name, "matter_id": matter, "media_type": media, "size_bytes": len(body), "sha256": sha})
    chunk = int(up.get("chunk_size_bytes") or len(body)) or len(body)
    off = 0
    while off < len(body):
        part = body[off:off + chunk]
        status, out = raw(c, "PUT", "/api/v1/file-uploads/" + up["id"], part,
                          {"Content-Type": "application/octet-stream",
                           "Content-Range": "bytes %d-%d/%d" % (off, off + len(part) - 1, len(body))})
        if status != 200:
            fail("upload chunk of %s: %d %s" % (name, status, out[:300]))
        off += len(part)
    must(c, 200, "POST", "/api/v1/file-uploads/%s/complete" % up["id"])
    f = must(c, 201, "POST", "/api/v1/files", {"upload_id": up["id"], "matter_id": matter, "name": name})
    return f["id"], sha


def step_setup(base, path):
    admin, secret = first_run(base, ADMIN)
    state = {"admin_user": ADMIN, "admin_secret": secret}
    # A staff user, created on the admin page, who enrolls two-factor at first sign-in.
    form = urllib.parse.urlencode({"name": STAFF["name"], "email": STAFF["email"], "password": STAFF["password"],
                                   "roles_sent": "1", "roles": "staff", "csrf": admin.csrf}).encode()
    status, out = raw(admin, "POST", "/admin/users", form, {"Content-Type": "application/x-www-form-urlencoded"})
    if status != 303:
        fail("create staff user: %d %s" % (status, out[:300]))
    me = must(admin, 200, "GET", "/api/v1/me")
    staff, _ = sign_in(base, STAFF)
    staff_me = must(staff, 200, "GET", "/api/v1/me")
    staff_id = (staff_me.get("user") or staff_me).get("id")
    tok = must(admin, 201, "POST", "/api/v1/api-tokens",
               {"name": "staff synthetic", "owner_user_id": staff_id, "scopes": ["matters:read"]})
    atok = must(admin, 201, "POST", "/api/v1/api-tokens", {"name": "admin backups", "scopes": ["backups:admin"]})
    # Synthetic records.
    area = must(admin, 201, "POST", "/api/v1/practice-areas", {"name": "Probate", "stages": ["Intake", "Open"]})
    matters = []
    for i in range(3):
        m = must(admin, 201, "POST", "/api/v1/matters",
                 {"name": "Backup Estate %d" % i, "practice_area_id": area["id"], "billing_type": "hourly"})
        matters.append(m["id"])
    for i in range(2):
        must(admin, 201, "POST", "/api/v1/contacts", {"kind": "person", "given_name": "Synthetic%d" % i, "family_name": "Client"})
    # Doc Tender on a synthetic OpenAI-compatible server (tests/e2e/fake_model.py), so the
    # text files get Markdown copies.
    for key, value in (("ai.compatible_base_url", "http://fakeai:8000/v1"), ("ai.compatible_api_key", "synthetic-key"),
                       ("ai.primary_provider", "compatible"), ("ai.primary_fast_model", "synthetic-fast"),
                       ("ai.primary_strong_model", "synthetic-strong")):
        must(admin, 200, "PATCH", "/api/v1/settings/" + key, {"value": value})
    files = {}
    blobs = [("will-draft.txt", "text/plain", b"Last will of a synthetic testator.\n" * 40),
             ("inventory.md", "text/markdown", b"# Inventory\n\n- one synthetic chair\n- one synthetic table\n"),
             ("scan.bin", "application/octet-stream", os.urandom(300000))]
    for name, media, body in blobs:
        fid, sha = upload(admin, matters[0], name, media, body)
        files[fid] = name
    end = time.time() + 240
    want = [fid for fid, name in files.items() if not name.endswith(".bin")]
    while True:
        have = [fid for fid in want if any(r["kind"] == "markdown" for r in
                must(admin, 200, "GET", "/api/v1/files/%s/renditions" % fid)["data"])]
        if len(have) == len(want):
            break
        if time.time() > end:
            fail("Doc Tender made Markdown copies of %d of %d text files" % (len(have), len(want)))
        time.sleep(3)
    print("PASS: Doc Tender made a Markdown copy of each of the %d text files" % len(want))
    state.update({"admin": {"cookies": admin.cookies, "csrf": admin.csrf, "id": (me.get("user") or me).get("id")},
                  "staff": {"cookies": staff.cookies, "csrf": staff.csrf},
                  "staff_token": tok["secret"], "admin_token": atok["secret"],
                  "matters": matters, "files": files})
    save(path, state)
    print("PASS: setup (admin, staff, %d matters, %d files)" % (len(matters), len(files)))


DENIED = [("GET", "/api/v1/backups", None), ("POST", "/api/v1/backups", None),
          ("GET", "/api/v1/backup-destinations", None),
          ("POST", "/api/v1/backup-destinations", {"kind": "network_path", "name": "x", "retention_days": 7, "settings": {"path": "/tmp"}}),
          ("POST", "/api/v1/restores", {"backup_id": "20260101T000000Z-0000000000000000", "passphrase": "x"}),
          ("GET", "/api/v1/backups/20260101T000000Z-0000000000000000/download", None)]


def step_denied(base, path):
    state = load(path)
    staff = client(base, state, "staff")
    for method, p, body in DENIED:
        for how, bearer in (("session", None), ("token", state["staff_token"])):
            status, _, out = jcall(staff, method, p, body, bearer)
            if status != 403:
                fail("staff %s %s %s: want 403, got %d: %s" % (how, method, p, status, out[:200]))
    print("PASS: staff session and staff token get 403 on %d backup routes" % len(DENIED))


def file_objects(c, state):
    """Every version and rendition of the synthetic files with its downloaded SHA-256."""
    out = {}
    for fid in state["files"]:
        vs = must(c, 200, "GET", "/api/v1/files/%s/versions" % fid)["data"]
        for v in vs:
            status, body = raw(c, "GET", "/api/v1/files/%s/versions/%s/download" % (fid, v["id"]))
            if status != 200:
                fail("download version %s: %d %s" % (v["id"], status, body[:200]))
            got = hashlib.sha256(body).hexdigest()
            if got != v["sha256"]:
                fail("version %s downloads as %s, recorded %s" % (v["id"], got, v["sha256"]))
            out["version:" + v["id"]] = got
        rs = must(c, 200, "GET", "/api/v1/files/%s/renditions" % fid)["data"]
        for r in rs:
            status, body = raw(c, "GET", "/api/v1/files/%s/renditions/%s" % (fid, r["id"]))
            if status != 200:
                fail("download rendition %s: %d" % (r["id"], status))
            out["%s:%s" % (r["kind"], r["id"])] = hashlib.sha256(body).hexdigest()
    return out


def step_hashes(base, path, out_file):
    state = load(path)
    c = client(base, state)
    got = file_objects(c, state)
    if len([k for k in got if k.startswith("version:")]) < len(state["files"]):
        fail("fewer versions than files: %s" % got)
    with open(out_file, "w") as f:
        json.dump(got, f, indent=1, sort_keys=True)
    md = len([k for k in got if k.startswith("markdown:")])
    print("PASS: downloaded %d objects (%d Markdown copies) and recorded SHA-256" % (len(got), md))


def sha_file(p):
    h = hashlib.sha256()
    with open(p, "rb") as f:
        for b in iter(lambda: f.read(1 << 20), b""):
            h.update(b)
    return h.hexdigest()


def find(root, name):
    hits = []
    for d, _, fs in os.walk(root):
        hits += [os.path.join(d, f) for f in fs if f == name]
    return hits


def step_destinations(base, path):
    state = load(path)
    c = client(base, state)
    net = must(c, 201, "POST", "/api/v1/backup-destinations",
               {"kind": "network_path", "name": "Office NAS", "retention_days": 30, "settings": {"path": "/mnt/netpath"}})
    s3 = must(c, 201, "POST", "/api/v1/backup-destinations",
              {"kind": "s3", "name": "Offsite S3", "retention_days": 30,
               "settings": {"endpoint": "http://s3:9000", "region": "us-east-1", "bucket": "togavsu-backups",
                            "prefix": "firm", "access_key": "bkaccesskey", "secret_key": "bksecretkey-synthetic"}})
    for d in (net, s3):
        must(c, 200, "POST", "/api/v1/backup-destinations/%s/test" % d["id"])
    names = sorted(d["name"] for d in must(c, 200, "GET", "/api/v1/backup-destinations")["data"])
    if names != ["Office NAS", "Offsite S3"]:
        fail("destination list: %s" % names)
    print("PASS: network path and S3 destinations added and tested")


def step_backup(base, path, netpath_host, s3_host, out_dir):
    state = load(path)
    c = client(base, state)
    b = must(c, 202, "POST", "/api/v1/backups")
    if b.get("status") != "completed" or not b.get("checksum"):
        fail("backup did not complete: %s" % b)
    ids = [x["id"] for x in must(c, 200, "GET", "/api/v1/backups")["data"]]
    if b["id"] not in ids:
        fail("backup %s is not listed: %s" % (b["id"], ids))
    os.makedirs(out_dir, exist_ok=True)
    archive = os.path.join(out_dir, b["id"] + ".tgbk")
    status, body = raw(c, "GET", "/api/v1/backups/%s/download" % b["id"], timeout=600)
    if status != 200:
        fail("download backup: %d %s" % (status, body[:200]))
    with open(archive, "wb") as f:
        f.write(body)
    local = sha_file(archive)
    if local != b["checksum"] or len(body) != b.get("bytes", len(body)):
        fail("downloaded archive sha256 %s (%d bytes), backup says %s (%s bytes)" % (local, len(body), b["checksum"], b.get("bytes")))
    print("PASS: backup %s downloaded to the admin's computer (%d bytes, sha256 matches)" % (b["id"], len(body)))
    # A bot downloads the same encrypted archive in parts over /mcp.
    parts_body, parts = mcp_download_backup(Client(base), state["admin_token"], b["id"])
    if parts_body != body:
        fail("the archive downloaded in parts over /mcp differs from the REST download")
    mcp_archive = os.path.join(out_dir, b["id"] + ".mcp.tgbk")
    with open(mcp_archive, "wb") as f:
        f.write(parts_body)
    print("PASS: backup %s downloaded over /mcp in %d parts; it matches the REST download byte for byte" % (b["id"], parts))
    # The supervisor writes the network path as root with private modes; open it up for
    # this host-side check (a throwaway root container, the same image the stack uses).
    subprocess.run([os.environ.get("DOCKER", "docker"), "run", "--rm", "-v", os.path.abspath(netpath_host) + ":/n",
                    "togavsu-postgres:local", "chmod", "-R", "a+rX", "/n"], check=True, stdout=subprocess.DEVNULL)
    for label, root in (("network path", netpath_host), ("S3", s3_host)):
        hits = find(root, b["id"] + ".tgbk")
        if len(hits) != 1:
            fail("%s holds %d copies of %s.tgbk" % (label, len(hits), b["id"]))
        if sha_file(hits[0]) != local:
            fail("%s copy %s differs from the download" % (label, hits[0]))
        side = find(root, b["id"] + ".sha256")
        if len(side) != 1 or open(side[0]).read().split()[0] != local:
            fail("%s checksum sidecar is missing or wrong" % label)
        print("PASS: %s copy %s matches the download" % (label, os.path.relpath(hits[0], root)))
    state["backup"] = b
    state["archive"] = archive
    state["mcp_archive"] = mcp_archive
    save(path, state)


def step_mcp(base, path):
    state = load(path)
    c = Client(base)
    status, doc, out = jcall(c, "POST", "/mcp", {"jsonrpc": "2.0", "id": 1, "method": "tools/list"}, state["admin_token"])
    if status != 200 or not doc or "result" not in doc:
        fail("mcp tools/list: %d %s" % (status, out[:300]))
    names = {t["name"] for t in doc["result"]["tools"]}
    want = {"createBackup", "listBackup", "downloadBackup", "deleteBackup", "createBackupDestination", "updateBackupDestination",
            "testBackupDestination", "deleteBackupDestination", "createRestore", "getRestore", "createBackupUpload"}
    if want - names:
        fail("mcp does not offer %s" % sorted(want - names))
    status, doc, out = jcall(c, "POST", "/mcp", {"jsonrpc": "2.0", "id": 2, "method": "tools/call",
                                                "params": {"name": "listBackup", "arguments": {}}}, state["admin_token"])
    if status != 200 or not doc or "result" not in doc or doc["result"].get("isError"):
        fail("mcp listBackup: %d %s" % (status, out[:300]))
    # tools/list is the same for every caller; the call itself is refused for staff.
    before = must(c, 200, "GET", "/api/v1/backups", bearer=state["admin_token"])["data"]
    for how, caller, bearer, code in (("token", c, state["staff_token"], "scope_denied"),
                                       ("session", client(base, state, "staff"), None, "forbidden")):
        for name in ("listBackup", "createBackup"):
            status, doc, out = jcall(caller, "POST", "/mcp", {"jsonrpc": "2.0", "id": 3, "method": "tools/call",
                                                           "params": {"name": name, "arguments": {}}}, bearer)
            result = (doc or {}).get("result") or {}
            problem = result.get("structuredContent") or {}
            if (status != 200 or (doc or {}).get("error") or result.get("isError") is not True
                    or problem.get("status") != 403 or problem.get("code") != code):
                fail("mcp %s by a staff %s: want %s/403, got %d %s" % (name, how, code, status, out[:300]))
    after = must(c, 200, "GET", "/api/v1/backups", bearer=state["admin_token"])["data"]
    if after != before:
        fail("staff MCP calls changed the backups: %s -> %s" % (before, after))
    print("PASS: /mcp offers %d backup tools; admin lists backups; staff session and token are refused and create nothing" % len(want))


def step_resetup(base, path):
    state = load(path)
    c, secret = first_run(base, SECOND)
    status, doc, _ = jcall(c, "GET", "/api/v1/matters")
    if status != 200 or (doc or {}).get("data"):
        fail("the wiped install still lists matters: %d %s" % (status, doc))
    tok = must(c, 201, "POST", "/api/v1/api-tokens", {"name": "restore bot", "scopes": ["backups:admin"]})
    state["second"] = {"cookies": c.cookies, "csrf": c.csrf}
    state["second_token"] = tok["secret"]
    save(path, state)
    print("PASS: wiped install has no matters; first-run done again with the same backup passphrase")


def wait_health(base, timeout=300):
    c = Client(base)
    end = time.time() + timeout
    while time.time() < end:
        try:
            status, _, _, _ = c.call("GET", "/api/v1/health")
            if status == 200:
                return True
        except Exception:
            pass
        time.sleep(2)
    return False


REASON = "End-to-end restore test"
TIME = re.compile(r"^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d+))?(Z|[+-]\d\d:\d\d)$")


def ts(value):
    """An RFC 3339 time from the API (Go writes up to nanoseconds) as epoch seconds."""
    m = TIME.match(value or "")
    if not m:
        fail("not an RFC 3339 time: %r" % (value,))
    at = calendar.timegm(time.strptime(m.group(1), "%Y-%m-%dT%H:%M:%S")) + float("0." + (m.group(2) or "0"))
    if m.group(3) != "Z":
        sign = 1 if m.group(3)[0] == "+" else -1
        at -= sign * (int(m.group(3)[1:3]) * 3600 + int(m.group(3)[4:6]) * 60)
    return at


def backup_time(backup_id):
    """When a backup was made, from its id's YYYYMMDDTHHMMSSZ prefix."""
    return calendar.timegm(time.strptime(backup_id[:16], "%Y%m%dT%H%M%SZ"))


def notice(c):
    return must(c, 200, "GET", "/api/v1/restore-notice")


def staff_page(c):
    """The page a signed-in user lands on, following the core's redirects from /."""
    path = "/"
    for _ in range(4):
        status, _, body, loc = c.call("GET", path)
        if status in (301, 302, 303, 307, 308) and loc:
            path = urllib.parse.urlsplit(loc)._replace(scheme="", netloc="").geturl()
            continue
        if status != 200:
            fail("GET %s for the shell page: %d %s" % (path, status, body[:200]))
        return path, body
    fail("the shell page redirected more than 3 times")


def step_restore(base, path, archive):
    state = load(path)
    c = client(base, state, "second")
    if os.environ.get("BK_RESTORE_BY_ID"):
        # Debug only: restore the stored backup by id at once instead of the uploaded download.
        rec = must(c, 201, "POST", "/api/v1/restores",
                   {"backup_id": state["backup"]["id"], "passphrase": PASSPHRASE, "warning_minutes": 0})
        print("NOTE: restore %s started by backup_id (BK_RESTORE_BY_ID), not from the upload" % rec["id"])
        wait_restore(base, state, rec)
        state["restore_id"] = rec["id"]
        return save(path, state)
    with open(archive, "rb") as f:
        body = f.read()
    # A whole archive over REST, as the restore form sends it, with a key: a
    # retry replays the receipt.
    upload_path = "/api/v1/backup-uploads?" + urllib.parse.urlencode({"backup_id": state["backup"]["id"]})
    receipts = []
    for _ in range(2):
        status, out = raw(c, "POST", upload_path, body, {"Content-Type": "application/octet-stream",
                                                         "Idempotency-Key": "e2e-restore-whole"}, timeout=600)
        if status != 201:
            fail("upload archive: %d %s" % (status, out[:300]))
        receipts.append(json.loads(out))
    up = receipts[0]
    if up["checksum"] != hashlib.sha256(body).hexdigest() or up["bytes"] != len(body):
        fail("upload receipt does not match the archive: %s" % up)
    if receipts[1] != up:
        fail("a keyed retry of the whole upload gave %s, want %s" % (receipts[1], up))
    print("PASS: archive uploaded whole over REST (sha256 matches); a keyed retry replayed the receipt")
    # The restore bot uploads the archive it downloaded over /mcp, in parts over
    # /mcp, and the supervisor restores from that upload.
    with open(state["mcp_archive"], "rb") as f:
        parts_body = f.read()
    if parts_body != body:
        fail("the archive downloaded over /mcp differs from the one downloaded over REST")
    bot, bearer = Client(base), state["second_token"]
    up, parts = mcp_upload_backup(bot, bearer, state["backup"]["id"], parts_body)
    print("PASS: archive uploaded over /mcp in %d parts (sha256 matches); a retry of a part replayed its answer" % parts)
    # The core restores an upload whose SHA-256 matches a backup the supervisor holds
    # from the supervisor's copy, by id, and never sends the uploaded bytes. The wipe
    # left the supervisor's backup volume alone, so it still holds this archive. Delete
    # it, so the restore has to import the bytes that came in over /mcp.
    checksum = up["checksum"]
    dropped = drop_held_archive(bot, bearer, checksum)
    print("PASS: deleted %d held backup(s) with the upload's sha256 over /mcp; the supervisor holds none now" % dropped)
    is_err, out = mcp_call(bot, bearer, "createRestore", {"body": {"upload_token": up["upload_token"], "passphrase": "wrong-passphrase", "warning_minutes": 1}})
    if not is_err or out.get("status") != 422 or out.get("code") != "validation_failed":
        fail("mcp restore with a wrong passphrase answered %s" % out)

    # A wrong passphrase is refused before anything is scheduled.
    status, doc, out = jcall(c, "POST", "/api/v1/restores",
                             {"upload_token": up["upload_token"], "passphrase": "wrong-passphrase", "warning_minutes": 1})
    if status != 422 or (doc or {}).get("code") != "validation_failed":
        fail("restore with a wrong passphrase answered %d: %s" % (status, out[:200]))
    got = notice(c)
    if got["state"] in ("scheduled", "running", "called_off"):
        fail("a refused restore changed the notice: %s" % got)
    must(c, 404, "GET", "/api/v1/restores/scheduled")
    print("PASS: archive uploaded (sha256 matches); a wrong passphrase was refused and scheduled nothing")

    # Call-off: set a five-minute countdown, see a second one refused, call it off.
    first = must(c, 202, "POST", "/api/v1/restores",
                 {"upload_token": up["upload_token"], "passphrase": PASSPHRASE, "warning_minutes": 5})
    if first.get("status") != "scheduled" or first.get("warning_minutes") != 5 or "id" in first:
        fail("five-minute schedule: %s" % first)
    status, doc, out = jcall(c, "POST", "/api/v1/restores",
                             {"upload_token": up["upload_token"], "passphrase": PASSPHRASE, "warning_minutes": 0})
    if status != 409 or (doc or {}).get("code") != "conflict" or "Call it off first." not in (doc or {}).get("message", ""):
        fail("a second restore while one waits answered %d: %s" % (status, out[:300]))
    status, _, out = jcall(c, "DELETE", "/api/v1/restores/scheduled")
    if status != 204:
        fail("call off the waiting restore: %d %s" % (status, out[:200]))
    must(c, 404, "DELETE", "/api/v1/restores/scheduled")
    must(c, 404, "GET", "/api/v1/restores/scheduled")
    got = notice(c)
    if got["state"] != "called_off" or got["outcome"] != "cancelled" or ts(got["starts_at"]) != ts(first["starts_at"]):
        fail("notice after the call-off: %s" % got)
    print("PASS: a five-minute countdown was set, a second restore was refused (409), and the countdown was called off")

    # The real one: a one-minute countdown every signed-in user sees.
    is_err, sched = mcp_call(bot, bearer, "createRestore", {"body": {
        "upload_token": up["upload_token"], "passphrase": PASSPHRASE, "warning_minutes": 1, "reason": REASON}})
    if is_err:
        fail("MCP schedule refused: %s" % sched)
    lead = ts(sched.get("starts_at")) - ts(sched.get("created_at"))
    if (sched.get("status") != "scheduled" or sched.get("warning_minutes") != 1 or sched.get("reason") != REASON
            or sched.get("interrupts_users") is not True or "id" in sched or not 58 <= lead <= 62):
        fail("one-minute schedule (starts %.1f s after it was set): %s" % (lead, sched))
    got = notice(c)
    if (got["state"] != "scheduled" or got["reason"] != REASON or ts(got["starts_at"]) != ts(sched["starts_at"])
            or not isinstance(got["seconds_left"], int) or not 0 < got["seconds_left"] <= 60):
        fail("notice while the restore waits: %s" % got)
    if not got.get("backup_made_at") or ts(got["backup_made_at"]) != backup_time(state["backup"]["id"]):
        fail("notice names the wrong backup time: %s (backup %s)" % (got, state["backup"]["id"]))
    page_path, html = staff_page(c)
    if 'id="restore-notice"' not in html or "/ui/static/restore-notice.js" not in html:
        fail("the shell page %s has no restore notice or does not load its script" % page_path)
    status, js = raw(c, "GET", "/ui/static/restore-notice.js")
    if status != 200 or b"/api/v1/restore-notice" not in js:
        fail("restore-notice.js: %d" % status)
    waiting = must(c, 200, "GET", "/api/v1/restores/scheduled")
    if ts(waiting.get("starts_at")) != ts(sched["starts_at"]) or waiting.get("reason") != REASON or "seconds_left" not in waiting:
        fail("the waiting restore reads back differently: %s" % waiting)
    print("PASS: restore set for %s; the notice counts down (%d s left, reason shown) and %s carries it"
          % (sched["starts_at"], got["seconds_left"], page_path))

    # A write during the countdown rolls back, but its history must survive.
    actor = must(c, 200, "GET", "/api/v1/me")
    state["countdown_actor"] = (actor.get("user") or actor)["id"]
    must(c, 200, "PATCH", "/api/v1/settings/backups.restore_warning_minutes", {"value": 17})

    # At starts_at the core starts it. Find it in the supervisor's list: the second
    # admin's session works until the database is swapped, the original admin's
    # token after. While the core is down Caddy answers 503, never a bare 502.
    time.sleep(max(0, waiting["seconds_left"] - 1))
    rec, seen = None, {}
    end = time.time() + 300
    while (rec is None or "503 unavailable" not in seen) and time.time() < end:
        for caller, bearer in ((c, None), (Client(base), state["admin_token"])):
            try:
                status, doc, out = jcall(caller, "GET", "/api/v1/restores", None, bearer)
            except OSError as err:
                seen["error " + type(err).__name__] = seen.get("error " + type(err).__name__, 0) + 1
                continue
            key = "%d %s" % (status, (doc or {}).get("code", "")) if status != 200 else "200"
            seen[key] = seen.get(key, 0) + 1
            if status in (502, 504) and not isinstance(doc, dict):
                # The core's own errors carry a JSON body; a bare one is Caddy's proxy error.
                fail("a bare %d reached the client while the core was down: %s" % (status, out[:200]))
            if status == 200:
                newer = [r for r in doc["data"] if ts(r["created_at"]) >= ts(sched["created_at"]) - 1]
                if newer:
                    rec = max(newer, key=lambda r: ts(r["created_at"]))
                    break
            if bearer is None and status == 200:
                status, got, _ = jcall(c, "GET", "/api/v1/restore-notice")
                if status == 200 and got["state"] == "called_off" and ts(got["starts_at"]) == ts(sched["starts_at"]):
                    fail("the countdown ended but the restore did not start: %s" % got)
        if rec and rec.get("status") in ("completed", "failed"):
            break
        time.sleep(0.25)
    if rec is None:
        fail("no restore started after the countdown ended; answers seen: %s" % seen)
    if "503 unavailable" not in seen:
        fail("did not observe proxy maintenance during restore: %s" % seen)
    print("PASS: while the core was down, API calls got 503 unavailable from Caddy (%d times)" % seen["503 unavailable"])
    print("PASS: restore %s started when the countdown ended; answers seen while it started: %s" % (rec["id"], seen))
    wait_restore(base, state, rec)
    # With no held copy to fall back to, the supervisor took the upload in: it now holds
    # the archive under its backup id, marked imported, with the uploaded bytes' SHA-256.
    if rec.get("backup_id") != state["backup"]["id"]:
        fail("restore %s names backup %s, want %s" % (rec["id"], rec.get("backup_id"), state["backup"]["id"]))
    held = [b for b in must(Client(base), 200, "GET", "/api/v1/backups", bearer=state["admin_token"])["data"]
            if b.get("checksum") == checksum]
    if [(b["id"], b.get("kind"), b.get("bytes")) for b in held] != [(state["backup"]["id"], "imported", len(parts_body))]:
        fail("after the restore the supervisor holds %s with sha256 %s, want only %s imported from the upload"
             % (held, checksum, state["backup"]["id"]))
    print("PASS: the supervisor imported the archive sent over /mcp (%s, kind imported, sha256 matches)" % state["backup"]["id"])

    # The original admin reads that it finished in the signin step: a sign-in here
    # would add session and audit rows before the driver compares row counts.
    state["restore_id"] = rec["id"]
    save(path, state)


def wait_restore(base, state, rec):
    # The core stops and restarts. The restored database has the original admin, so the
    # status is read with the admin token restored with it.
    time.sleep(3)
    end = time.time() + 600
    last = None
    while time.time() < end:
        if not wait_health(base, 30):
            continue
        status, doc, out = jcall(Client(base), "GET", "/api/v1/restores/" + rec["id"], None, state["admin_token"])
        if status == 200:
            last = doc
            if doc["status"] in ("completed", "failed"):
                break
        time.sleep(3)
    if not last or last["status"] != "completed":
        fail("restore did not complete: %s" % last)
    if not wait_health(base, 60):
        fail("core is not healthy after the restore")
    print("PASS: restore %s completed and the core is healthy" % rec["id"])


def step_signin(base, path, hashes_before):
    state = load(path)
    c, _ = sign_in(base, state["admin_user"], state["admin_secret"])
    status, doc, _ = jcall(c, "GET", "/api/v1/matters")
    ids = {m["id"] for m in (doc or {}).get("data", [])}
    if status != 200 or not set(state["matters"]) <= ids:
        fail("restored matters missing: %d %s" % (status, ids))
    got = file_objects(c, state)
    with open(hashes_before) as f:
        want = json.load(f)
    if got != want:
        missing = sorted(set(want) - set(got))
        diff = sorted(k for k in want if k in got and got[k] != want[k])
        fail("restored objects differ: missing %s, changed %s, extra %s" % (missing, diff, sorted(set(got) - set(want))))
    print("PASS: original admin signed in; %d restored versions and renditions match their SHA-256" % len(got))
    if state.get("restore_id"):
        # Every signed-in user reads that the restore finished, from which backup.
        end, seen = time.time() + 120, None
        while time.time() < end:
            seen = notice(c)
            if seen["state"] == "finished" and seen.get("restore_id") == state["restore_id"]:
                break
            time.sleep(5)
        if seen["state"] != "finished" or seen["outcome"] != "completed" or seen.get("restore_id") != state["restore_id"]:
            fail("notice after the restore: %s" % seen)
        if seen.get("backup_made_at") is None or ts(seen["backup_made_at"]) != backup_time(state["backup"]["id"]):
            fail("finished notice names the wrong backup time: %s (backup %s)" % (seen, state["backup"]["id"]))
        print("PASS: the original admin reads that restore %s finished (completed, backup made %s)"
              % (state["restore_id"], seen["backup_made_at"]))


if __name__ == "__main__":
    steps = {"setup": (step_setup, 0), "denied": (step_denied, 0), "hashes": (step_hashes, 1), "destinations": (step_destinations, 0), "backup": (step_backup, 3),
             "mcp": (step_mcp, 0), "resetup": (step_resetup, 0), "restore": (step_restore, 1), "signin": (step_signin, 1)}
    if len(sys.argv) < 4 or sys.argv[1] not in steps or len(sys.argv) != 4 + steps[sys.argv[1]][1]:
        raise SystemExit(__doc__)
    steps[sys.argv[1]][0](*sys.argv[2:])
