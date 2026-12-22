"""Conservative routing for ordinary Go-only PRs; every unknown change gets full CI."""
import subprocess
import sys

# Shared infrastructure, startup, database schema and packaging changes are not isolated.
CROSS_CUTTING = {b"bootstrap", b"db", b"demo", b"domain", b"repository",
                b"supervisor", b"testkit", b"fieldkey", b"ledgerseal",
                b"moduleproxy", b"editor", b"doctender"}
# New package types or embedded assets need explicit routing before they qualify.
FOCUSABLE = {b"access", b"audit", b"billing", b"calendar", b"calsync", b"core",
             b"courtcal", b"dashboard", b"egress", b"files", b"frame", b"help",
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
    for metadata, path in zip(fields[:-1:2], fields[1:-1:2]):
        change = metadata.split()
        parts = path.split(b"/")
        if (len(change) != 5 or change[-1] not in {b"A", b"M"}
                or change[1] != b"100644" or change[0] not in {b":100644", b":000000"}
                or len(parts) != 3 or parts[0] != b"internal"
                or parts[1] not in FOCUSABLE or parts[1] in CROSS_CUTTING
                or not path.endswith(b".go")):
            return "full"
        if parts[1] == b"core" and any(word in parts[2] for word in
                (b"document", b"editor", b"doc_tender", b"doctender", b"demo",
                 b"first_run", b"migration", b"setup", b"image", b"app.go")):
            return "full"
        api |= parts[1] in API_RELATED
        backup |= parts[1] in BACKUP_RELATED or (
            parts[1] == b"core" and any(word in parts[2] for word in
                                      (b"backup", b"restore", b"carryover")))
    return f"focused {str(api).lower()} {str(backup).lower()}"


if __name__ == "__main__":
    base, head = sys.argv[1:3]
    if subprocess.check_output(["git", "merge-base", base, head], text=True).strip() != base:
        print("full")
    else:
        print(plan(subprocess.check_output(
            ["git", "diff", "--raw", "-z", "--no-renames", "--no-ext-diff", base, head, "--"])))
