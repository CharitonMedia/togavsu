"""Pick the Product CI jobs a pull request's changed files call for.

Reads the pull request's merge commit (HEAD) against its base (HEAD^1) and prints one
name=true|false line per job group for $GITHUB_OUTPUT. Nightly, manual, tag and batch2
runs do not use this: they run everything.

A Dockerfile (any Dockerfile* or *.Dockerfile) or a file under deploy/ is checked by the
image jobs, so by itself it selects no Go test shard: not "go" (Core go tests) and not
"suite" (the Supervisor suite). The Go tests that read such a file still run, alone: go_only
lists them as PACKAGE:PATTERN words for `test-core.sh only`.

The Postgres image has its own job, "postgres": its files under deploy/postgres/ select it
beside the other image jobs, and its test script selects it alone.
"""
import runpy
from pathlib import Path
import os
import posixpath
import re
import subprocess
import sys

POLICY = runpy.run_path(str(Path(__file__).with_name("repair_scope.py")))

GO_TREES = ("api/", "cmd/", "examples/", "internal/", "marketplace/", "pkg/", "web/")
CI = ("scripts/ci/", ".github/workflows/product-ci.yml")
IMAGE = ("deploy/", "Dockerfile", "compose.yaml", ".dockerignore", "web/editor/",
         "scripts/ci/build-core-image.sh", "scripts/ci/test-core-image-cases.sh",
         "scripts/ci/test-core-smoke.sh", "scripts/ci/test-compose-first-run.sh")
SUPERVISOR = ("cmd/supervisor/", "internal/supervisor/", "internal/bootstrap/",
              "internal/moduleproxy/", "internal/fieldkey/", "internal/ledgerseal/",
              "deploy/upgrade/", "scripts/ci/supervisor-test-image/", "scripts/ci/test-supervisor")
BACKUP = SUPERVISOR + ("internal/audit/", "internal/db/", "internal/files/",
                       "internal/storage/", "scripts/ci/test-backup")
# The Postgres image job (scripts/ci/test-postgres-image.sh): the image's files and the test.
POSTGRES_TEST = "scripts/ci/test-postgres-image.sh"
POSTGRES = ("deploy/postgres/", POSTGRES_TEST)
UI = ("web/", "internal/dashboard/", "tests/ui/", "scripts/ci/ui-qc.sh")
QA = ("tests/", "scripts/", "api/", ".github/")


def image_file(path):
    name = path.rsplit("/", 1)[-1]
    return path.startswith("deploy/") or name.startswith("Dockerfile") or name.endswith(".Dockerfile")


def plan(paths):
    # Prose never needs a product test; the nightly run covers tests that read a document.
    paths = [p for p in paths if not p.endswith(".md")]
    postgres = any(p.startswith(POSTGRES) for p in paths)
    # The Postgres image test selects its own job and nothing else: no Go test shard.
    paths = [p for p in paths if p != POSTGRES_TEST]
    code = [p for p in paths if not image_file(p)]

    def hit(prefixes, among=paths):
        return any(p.startswith(prefixes) for p in among)

    ci = hit(CI)
    database = any(POLICY["database_change"](p) for p in paths)
    return {
        "go": hit(CI + GO_TREES + ("go.mod", "go.sum"), code),
        "suite": hit(SUPERVISOR, code),
        "api": ci or hit(("api/", "go.mod", "go.sum")) or any(
            p.startswith("internal/") and p.endswith(".go") and not p.endswith("_test.go") for p in paths),
        "backup": ci or database or hit(BACKUP),
        "qa": hit(QA),
        "supervisor": hit(SUPERVISOR),
        "ui": hit(UI),
        "image": hit(IMAGE),
        "postgres": postgres,
    }


FUNC = re.compile(r"(?m)^func (?:\([^)]*\) )?(\w+)")


def readers(paths, root="."):
    """The Go tests that read a Dockerfile or deploy/ file in paths: {package folder: test names}.

    A test reads a file when it, or a function of its package's test files that it calls at
    any depth, names the file or a folder above it in a string or in filepath.Join words.
    A path that starts with ./ or ../ counts from the test's folder, any other from the
    repository root. The match is by name only, so it can select a test too many, never too few
    of the tests that name the path.
    """
    wanted = [p for p in paths if image_file(p) and not p.endswith(".md")]
    found = {}
    if not wanted:
        return found
    for folder, dirs, files in os.walk(root):
        dirs[:] = [d for d in dirs if d not in (".git", "node_modules", "testdata", "vendor")]
        package = os.path.relpath(folder, root).replace(os.sep, "/")
        bodies = {}
        for name in files:
            if name.endswith("_test.go"):
                with open(os.path.join(folder, name), encoding="utf-8", errors="replace") as f:
                    text = f.read()
                starts = [m.start() for m in FUNC.finditer(text)] + [len(text)]
                for start, end in zip(starts, starts[1:]):
                    func = FUNC.match(text, start).group(1)
                    bodies[func] = bodies.get(func, "") + text[text.index("\n", start):end]
        reading = set()
        for func, body in bodies.items():
            for word in re.findall(r'"([^"\n]+)"', re.sub(r'"\s*,\s*"', "/", body)):
                if word.startswith(("./", "../")):
                    word = posixpath.normpath(posixpath.join(package, word))
                word = word.rstrip("/")
                if (image_file(word) or word == "deploy") and any(p == word or p.startswith(word + "/") for p in wanted):
                    reading.add(func)
        grew = bool(reading)
        while grew:
            calls = re.compile(r"\b(?:" + "|".join(sorted(reading)) + r")\(")
            more = {func for func, body in bodies.items() if func not in reading and calls.search(body)}
            reading |= more
            grew = bool(more)
        tests = sorted(func for func in reading if re.match(r"(Test|Example|Fuzz)", func))
        if tests:
            found[package] = tests
    return found


def main():
    diff = subprocess.check_output(
        ["git", "diff", "--name-only", "-z", "--no-renames", "HEAD^1", "HEAD", "--"]).decode()
    paths = [p for p in diff.split("\0") if p]
    print("\n".join(paths), file=sys.stderr)
    selected = plan(paths)
    broad = POLICY["recursive"](paths)
    print(f"recursive={str(broad).lower()}")
    for name, value in selected.items():
        print(f"{name}={str(value).lower()}")
    # With "go" selected the shards already run every package a deploy/ file or Dockerfile can affect.
    only = {} if selected["go"] else readers(paths)
    print("go_only=" + " ".join(f"./{package}/:^({'|'.join(tests)})$" for package, tests in sorted(only.items())))


if __name__ == "__main__":
    main()
