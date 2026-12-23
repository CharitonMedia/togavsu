"""Select changed Go packages and direct importers, including test imports."""
import json
from pathlib import Path
import subprocess
import sys

base, head = sys.argv[1:3]
root = Path.cwd()
changed = subprocess.check_output(
    ["git", "diff", "--name-only", "-z", "--no-renames", base, head, "--"]
).decode().rstrip("\0").split("\0")
listing = subprocess.check_output(["go", "list", "-json", "./..."], text=True)
decoder = json.JSONDecoder()
packages = {}
while listing.strip():
    pkg, end = decoder.raw_decode(listing.lstrip())
    listing = listing.lstrip()[end:]
    packages[str(Path(pkg["Dir"]).relative_to(root))] = pkg
selected, production = set(), set()
for path in changed:
    directory = str(Path(path).parent)
    if directory not in packages:
        sys.exit(f"No Go package for {path}; full routing required")
    name = packages[directory]["ImportPath"]
    selected.add(name)
    if not path.endswith("_test.go"):
        production.add(name)
for pkg in packages.values():
    imports = set(pkg.get("Imports", []) + pkg.get("TestImports", []) + pkg.get("XTestImports", []))
    if imports & production:
        selected.add(pkg["ImportPath"])
if not selected:
    sys.exit("No affected packages")
print("\n".join(sorted(selected)))
