"""Conservative routing for ordinary Go-only PRs; every unknown change gets full CI."""
import subprocess
import sys

# Shared infrastructure, startup, database schema and packaging changes are not isolated.
CROSS_CUTTING = {b"bootstrap", b"db", b"demo", b"domain", b"repository",
                b"supervisor", b"testkit", b"fieldkey", b"ledgerseal",
                b"moduleproxy", b"editor", b"doctender", b"core", b"calsync", b"dashboard"}
# New package types or embedded assets need explicit routing before they qualify.
FOCUSABLE = {b"access", b"audit", b"billing", b"calendar",
             b"courtcal", b"egress", b"files", b"frame", b"help",
             b"identity", b"lawpay", b"marketplace", b"modules", b"netpolicy",
             b"pagelayout", b"pdffont", b"practice", b"qrcode", b"settings",
             b"smtpsend", b"storage", b"trust"}
API_RELATED = {b"core", b"access", b"identity", b"practice", b"modules",
               b"moduleproxy", b"settings", b"marketplace"}
BACKUP_RELATED = {b"storage", b"files", b"ledgerseal", b"audit"}


def plan(diff):
    fields = diff.split(b"\0")
    if fields[-1:] != [b""] or len(fields) < 3 or len(fields) % 2 != 1:
        return "full"
    api = backup = False
    domains = set()
    for metadata, path in zip(fields[:-1:2], fields[1:-1:2]):
        change = metadata.split()
        parts = path.split(b"/")
        if (len(change) != 5 or change[-1] not in {b"A", b"M"}
                or change[1] != b"100644" or change[0] not in {b":100644", b":000000"}
                or len(parts) != 3 or parts[0] != b"internal"
                or parts[1] not in FOCUSABLE or parts[1] in CROSS_CUTTING
                or not path.endswith(b".go")):
            return "full"
        # Core request paths and browser harness packages are shared infrastructure.
        # A single ordinary package is the only demonstrably isolated scope.
        domains.add(parts[1])
        if len(domains) != 1 or b"demo" in parts[2]:
            return "full"
        api |= parts[1] in API_RELATED
        backup |= parts[1] in BACKUP_RELATED
    return f"focused {str(api).lower()} {str(backup).lower()}"


def revision_plan(base, head):
    if subprocess.check_output(["git", "merge-base", base, head], text=True).strip() != base:
        return "full"
    diff = subprocess.check_output(
        ["git", "diff", "--raw", "-z", "--no-renames", "--no-ext-diff", base, head, "--"])
    route = plan(diff)
    if route == "full":
        return route
    # Default Go builds omit tagged code. Inspect both revisions, without executing
    # candidate code, so adding/removing a tag also selects the existing full suite.
    fields = diff.split(b"\0")[:-1]
    for metadata, path in zip(fields[::2], fields[1::2]):
        revisions = (head,) if metadata.split()[-1] == b"A" else (base, head)
        for rev in revisions:
            blob = subprocess.check_output(["git", "show", rev.encode() + b":" + path])
            if any(line.lstrip().startswith((b"//go:build", b"// +build")) for line in blob.splitlines()):
                return "full"
    return route


if __name__ == "__main__":
    print(revision_plan(*sys.argv[1:3]))
