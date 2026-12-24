"""Print the Go packages whose tests a pull request can change.

A package is selected when a changed file is in it, or when it or its tests depend, at any
depth, on a package with a changed non-test file. A changed file outside every package
selects all packages when it is in EVERYTHING and none otherwise. Compares HEAD^1 with HEAD, the pull
request's merge commit.
"""
import json
import subprocess
from pathlib import Path

EVERYTHING = ("go.mod", "go.sum", "Dockerfile", "deploy/", "examples/", "scripts/ci/",
              ".github/workflows/product-ci.yml")


def affected(changed, packages):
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
        needs = set(pkg.get("Deps", [])) | direct
        for dep in direct & set(by_path):
            needs |= set(by_path[dep].get("Deps", []))
        if needs & production:
            selected.add(name)
    return selected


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
    print("\n".join(sorted(affected([p for p in changed if p], packages))))


if __name__ == "__main__":
    main()
