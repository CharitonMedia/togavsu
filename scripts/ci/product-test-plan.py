"""Pick the Product CI jobs a pull request's changed files call for.

Reads the pull request's merge commit (HEAD) against its base (HEAD^1) and prints one
name=true|false line per job group for $GITHUB_OUTPUT. Nightly, manual, tag and batch2
runs do not use this: they run everything.
"""
import subprocess
import sys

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
UI = ("web/", "internal/dashboard/", "tests/ui/", "scripts/ci/ui-qc.sh")
QA = ("tests/", "scripts/", "api/", ".github/")


def plan(paths):
    # Prose never needs a product test; the nightly run covers tests that read a document.
    paths = [p for p in paths if not p.endswith(".md")]

    def hit(prefixes):
        return any(p.startswith(prefixes) for p in paths)

    ci = hit(CI)
    go = ci or hit(GO_TREES) or hit(("go.mod", "go.sum", "Dockerfile", "deploy/"))
    return {
        "go": go,
        "api": ci or hit(("api/", "go.mod", "go.sum")) or any(
            p.startswith("internal/") and p.endswith(".go") and not p.endswith("_test.go") for p in paths),
        "backup": ci or hit(BACKUP),
        "qa": hit(QA),
        "supervisor": hit(SUPERVISOR),
        "ui": hit(UI),
        "image": hit(IMAGE),
    }


def main():
    diff = subprocess.check_output(
        ["git", "diff", "--name-only", "-z", "--no-renames", "HEAD^1", "HEAD", "--"]).decode()
    paths = [p for p in diff.split("\0") if p]
    print("\n".join(paths), file=sys.stderr)
    for name, selected in plan(paths).items():
        print(f"{name}={str(selected).lower()}")


if __name__ == "__main__":
    main()
