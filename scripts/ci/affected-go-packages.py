"""Select changed packages and direct importers, or recursive importers on critical PRs.

The CLI compares the prospective merge with its first parent. Standalone callers
default to conservative selection. Unknown package metadata falls back to Deps.
"""
import os
import runpy
import json
import subprocess
from pathlib import Path

EVERYTHING = ("go.mod", "go.sum", "Dockerfile", "deploy/", "examples/", "scripts/ci/",
              ".github/workflows/product-ci.yml")


def affected(changed, packages, *, recursive=True):
    """packages: {folder: go list -json entry}; returns the selected import paths."""
    by_path = {p["ImportPath"]: p for p in packages.values()}
    selected, production = set(), set()
    for path in changed:
        if path.endswith(".md"):
            continue
        folder = next((str(d) for d in Path(path).parents if str(d) in packages), None)
        if folder in (None, "."):
            if path.startswith(EVERYTHING):
                return set(by_path)
            continue
        name = packages[folder]["ImportPath"]
        selected.add(name)
        if not path.endswith("_test.go") and "/testdata/" not in path:
            production.add(name)
    for name, pkg in by_path.items():
        direct = set(pkg.get("TestImports", []) + pkg.get("XTestImports", []))
        if not recursive and ("Imports" in pkg or "Deps" not in pkg):
            if (set(pkg.get("Imports", [])) | direct) & production:
                selected.add(name)
            continue
        needs = set(pkg.get("Deps", [])) | direct
        for dep in direct & set(by_path):
            needs |= set(by_path[dep].get("Deps", []))
        if needs & production:
            selected.add(name)
    return selected


def recursive_scope(paths):
    # The routing job already evaluated this merge diff for the shard matrix.
    # Standalone runs and missing/unrecognized outputs compute the policy locally.
    decision = os.environ.get("TOGAVSU_PR_RECURSIVE")
    if decision in ("true", "false"):
        return decision == "true"
    policy = runpy.run_path(str(Path(__file__).with_name("repair_scope.py")))
    return policy["recursive"](paths)


def main():
    root = Path.cwd()
    changed = subprocess.check_output(
        ["git", "diff", "--name-only", "-z", "--no-renames", "HEAD^1", "HEAD", "--"]).decode().split("\0")
    listing = subprocess.check_output(["go", "list", "-json", "./..."], text=True).strip()
    decoder, packages = json.JSONDecoder(), {}
    while listing:
        pkg, end = decoder.raw_decode(listing)
        listing = listing[end:].lstrip()
        packages[str(Path(pkg["Dir"]).relative_to(root))] = pkg
    paths = [p for p in changed if p]
    broad = recursive_scope(paths)
    print("\n".join(sorted(affected(paths, packages, recursive=broad))))


if __name__ == "__main__":
    main()
