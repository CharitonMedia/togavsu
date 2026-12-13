#!/usr/bin/env python3
"""Record the Docker Desktop acceptance result for the current host and exact release checkout."""
import argparse
import json
import os
from pathlib import Path
import platform
import re
import subprocess
import sys
import tempfile


def host_platform():
    if sys.platform in ("win32", "cygwin") or (
        sys.platform == "linux" and "microsoft" in platform.release().lower()
    ):
        return "windows"
    if sys.platform == "darwin":
        return "macos"
    raise SystemExit("Run on Windows (including WSL) or macOS with local Docker Desktop")


def require_local_docker():
    context = os.environ.get("DOCKER_CONTEXT")
    endpoint = None if context else os.environ.get("DOCKER_HOST")
    if not endpoint:
        command = [os.environ.get("DOCKER", "docker"), "context", "inspect", "--format", "{{.Endpoints.docker.Host}}"]
        if context:
            command.append(context)
        endpoint = subprocess.check_output(command, text=True).strip()
    if not endpoint.startswith(("unix://", "npipe://")):
        raise SystemExit("Use a local Docker Desktop socket to record platform evidence")


def record(checkout, tag, phase_dir):
    host = host_platform()
    if not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.]+)?", tag):
        raise SystemExit("Expected a release tag")
    revision = subprocess.check_output(["git", "rev-parse", "--verify", "HEAD"], cwd=checkout, text=True).strip()
    tagged = subprocess.run(
        ["git", "rev-parse", "--verify", f"refs/tags/{tag}^{{commit}}"],
        cwd=checkout, capture_output=True, text=True,
    )
    if tagged.returncode or tagged.stdout.strip() != revision:
        raise SystemExit("The release tag must resolve to the checked-out commit")

    require_local_docker()
    phase_dir.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix="togavsu-desktop-") as output:
        result = subprocess.run(
            ["sh", "scripts/ci/full-acceptance.sh"], cwd=checkout,
            env=dict(os.environ, TOGAVSU_ACCEPTANCE_IDS="AC-001", TOGAVSU_ACCEPTANCE_OUT=output,
                     TOGAVSU_RELEASE_TAG=tag),
        )
        result_path = Path(output) / "results.json"
        evidence = json.loads(result_path.read_text(encoding="utf-8")) if result_path.is_file() else {}
    evidence.update(desktop_platform=host, release_tag=tag, run_exit_code=result.returncode)
    destination = phase_dir / f"desktop-install-{host}.json"
    destination.write_text(json.dumps(evidence, indent=2) + "\n", encoding="utf-8")
    destination.with_suffix(".exit").write_text(f"{result.returncode}\n", encoding="utf-8")
    print(f"Desktop evidence: {destination}")
    return result.returncode


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("checkout", type=Path, help="clean checkout of the release tag under test")
    parser.add_argument("tag")
    parser.add_argument("phase_dir", type=Path)
    args = parser.parse_args()
    return record(args.checkout, args.tag, args.phase_dir)


if __name__ == "__main__":
    sys.exit(main())
