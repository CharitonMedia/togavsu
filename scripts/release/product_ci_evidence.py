#!/usr/bin/env python3
"""Find the successful Product CI run triggered by the exact release tag."""
import json
import os
import re
import subprocess
import sys


REPO = "CharitonMedia/togavsu"
REQUIRED_JOBS = {"Supervisor image", "Core tests", "API contract tests", "QA harness tests",
                 "Supervisor suite", "Supervisor tests", "Supervisor update under load",
                 "Backup integration", "Supervisor checks and UI QC",
                 "Core first run and demo build"}


def github_api(endpoint, *args):
    command = [os.environ.get("GH", "gh"), "api", "--hostname", "github.com", endpoint, *args]
    return json.loads(subprocess.check_output(command, text=True, timeout=60))


def verified_product_ci(tag, revision):
    if not isinstance(tag, str) or not re.fullmatch(r"v\d+\.\d+\.\d+(?:-[0-9A-Za-z.]+)?", tag):
        return None
    if not isinstance(revision, str) or not re.fullmatch(r"[0-9a-f]{40}", revision):
        return None
    try:
        data = github_api(f"repos/{REPO}/actions/workflows/product-ci.yml/runs", "--method", "GET",
                          "-f", f"head_sha={revision}", "-f", "event=push", "-f", f"branch={tag}")
        candidates = [
            run for run in data["workflow_runs"]
            if run["head_sha"] == revision and run["head_branch"] == tag and run["event"] == "push"
            and type(run["id"]) is int and run["path"] == ".github/workflows/product-ci.yml"
        ]
        if not candidates:
            return None
        run = max(candidates, key=lambda item: item["id"])
        if run["status"] != "completed" or run["conclusion"] != "success":
            return None
        pages = github_api(f"repos/{REPO}/actions/runs/{run['id']}/jobs?per_page=100&filter=all",
                           "--paginate", "--slurp")
        jobs = sorted((job for page in pages for job in page["jobs"]), key=lambda job: job["id"])
        conclusions = {job["name"]: job["conclusion"] for job in jobs}
        if not all(conclusions.get(name) == "success" for name in REQUIRED_JOBS):
            return None
        return {"id": run["id"], "attempt": run["run_attempt"], "release_tag": tag, "tested_revision": revision}
    except (KeyError, OSError, TypeError, ValueError, subprocess.SubprocessError):
        return None


def main():
    revision = subprocess.check_output(["git", "rev-parse", "--verify", "HEAD"], text=True).strip()
    tag = os.environ.get("TOGAVSU_RELEASE_TAG") or subprocess.run(
        ["git", "describe", "--tags", "--exact-match", revision], capture_output=True, text=True,
    ).stdout.strip()
    result = verified_product_ci(tag, revision)
    if result is None:
        print("PENDING Product CI: the release tag needs a passing Product CI run", file=sys.stderr)
        return 1
    print(json.dumps(result, sort_keys=True))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
