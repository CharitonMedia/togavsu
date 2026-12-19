#!/usr/bin/env python3
"""Write the approved module documents for a Module checkpoint review.

A module_prd assignment is reviewed against its PRD and the module's docs/SPEC.md as
they stand at the pull request's exact base, so a candidate can't approve its own scope
by editing them. Usage:

    module_review_docs.py CANDIDATE_DIR BASE_SHA HEAD_SHA MODULE_PRD OUT_DIR

For each document it writes approved-module-prd.md or approved-module-spec.md in OUT_DIR:
the document's text at the base; or, only when exact tree lookups show the document
absent at the base and at the merge base and present at the head (so this pull request
adds it), a NEW IN THIS CHANGE marker. Any failed lookup or read, a document missing at
both, one the base removed after the branch point, or an empty document stops with exit 1.
"""
import re
import subprocess
import sys
from pathlib import Path

DOCS = (("prd", "approved-module-prd.md"), ("spec", "approved-module-spec.md"))


def git(repo, *args):
    return subprocess.run(["git", "-C", str(repo), *args], capture_output=True, check=False)


def entry(repo, sha, path):
    """The blob id of path at sha, or None when the exact tree has no such entry.

    Raises on a failed lookup, so a read error is never taken for absence."""
    r = git(repo, "ls-tree", "-z", "--full-tree", sha, "--", path)
    if r.returncode != 0:
        raise SystemExit("tree lookup failed for %s at %s" % (path, sha))
    if not r.stdout:
        return None
    meta, _, name = r.stdout.rstrip(b"\0").partition(b"\t")
    mode, kind, blob = meta.split()
    if name.decode() != path or kind != b"blob" or mode not in (b"100644", b"100755"):
        raise SystemExit("%s at %s is not a regular file" % (path, sha))
    return blob.decode()


def merge_base(repo, base, head):
    """The commit the pull request branched from, as the review diff (BASE...HEAD) uses it."""
    r = git(repo, "merge-base", base, head)
    sha = r.stdout.decode().strip()
    if r.returncode != 0 or not re.fullmatch(r"[0-9a-f]{40}", sha):
        raise SystemExit("cannot find where %s branched from %s" % (head, base))
    return sha


def approved(repo, base, head, path):
    blob = entry(repo, base, path)
    if blob is not None:
        r = git(repo, "cat-file", "blob", blob)
        if r.returncode != 0:
            raise SystemExit("cannot read %s at the base" % path)
        if not r.stdout.strip():
            raise SystemExit("approved %s is empty at the base" % path)
        return r.stdout
    if entry(repo, head, path) is None:
        raise SystemExit("approved %s is missing at the base and this pull request doesn't add it" % path)
    if entry(repo, merge_base(repo, base, head), path) is not None:
        raise SystemExit("%s was removed on the base after this pull request branched; it isn't new in this change" % path)
    return ("NEW IN THIS CHANGE: %s does not exist at the base and this pull request adds it.\n" % path).encode()


def main(argv):
    if len(argv) != 6:
        raise SystemExit(__doc__)
    repo, base, head, prd, out = argv[1:]
    for sha in (base, head):
        if not re.fullmatch(r"[0-9a-f]{40}", sha):
            raise SystemExit("bad revision %r" % sha)
    if not re.fullmatch(r"docs/[A-Za-z0-9._/-]+\.md", prd) or ".." in prd:
        raise SystemExit("bad module_prd %r" % prd)
    paths = {"prd": prd, "spec": "docs/SPEC.md"}
    texts = {key: approved(repo, base, head, paths[key]) for key, _ in DOCS}
    for key, name in DOCS:
        (Path(out) / name).write_bytes(texts[key])


if __name__ == "__main__":
    main(sys.argv)
