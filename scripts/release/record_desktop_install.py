#!/usr/bin/env python3
"""Record the Docker Desktop acceptance result for the current host and exact release checkout."""
import argparse
import hashlib
import http.client
import json
import os
from pathlib import Path, PurePosixPath
import platform
import re
import ssl
import subprocess
import sys
import tempfile
from urllib.parse import parse_qs, urlsplit
import uuid
import zipfile


REGISTRY = "ghcr.io/charitonmedia"
SERVICES = {"core": "togavsu-core", "migrate": "togavsu-core", "supervisor": "togavsu-supervisor",
            "laya": "togavsu-laya", "laya-train": "togavsu-laya"}


def host_platform():
    if sys.platform in ("win32", "cygwin") or (
        sys.platform == "linux" and "microsoft" in platform.release().lower()
    ):
        return "windows"
    if sys.platform == "darwin":
        return "macos"
    raise SystemExit("Run on Windows (including WSL) or macOS with local Docker Desktop")


def local_docker():
    context = os.environ.get("DOCKER_CONTEXT")
    endpoint = None if context else os.environ.get("DOCKER_HOST")
    if not endpoint:
        command = [os.environ.get("DOCKER", "docker"), "context", "inspect", "--format", "{{.Endpoints.docker.Host}}"]
        if context:
            command.append(context)
        endpoint = subprocess.check_output(command, text=True).strip()
    return endpoint.startswith(("unix://", "npipe://"))


def require_local_docker():
    if not local_docker():
        raise SystemExit("Use a local Docker Desktop socket to record platform evidence")


def published_digests(path, tag, revision):
    record = json.loads(path.read_text(encoding="utf-8"))
    if record.get("revision") != revision:
        raise ValueError("Published digests record a different source revision")
    images = record["images"]
    expected = set(SERVICES.values())
    if record.get("tag") != tag or len(images) != len(expected) or {item["name"] for item in images} != expected:
        raise ValueError("Published digests do not identify the three images for this release tag")
    digests = {}
    for item in images:
        name, digest = item["name"], item["digest"]
        if not re.fullmatch(r"sha256:[0-9a-f]{64}", digest) or item.get("ref") != f"{REGISTRY}/{name}@{digest}":
            raise ValueError(f"Invalid published image digest for {name}")
        digests[name] = digest
    return digests


def unpack_install(archive, directory):
    with zipfile.ZipFile(archive) as zipped:
        paths = set()
        for name in zipped.namelist():
            path = PurePosixPath(name)
            if (not path.parts or path.parts[0] != "togavsu" or ".." in path.parts
                    or "\\" in name or ":" in name or path.as_posix().casefold() in paths):
                raise ValueError("Unexpected or duplicate path in the published install ZIP")
            paths.add(path.as_posix().casefold())
        zipped.extractall(directory)
    return directory / "togavsu"


def check_tagged_install(checkout, revision, directory, downloaded):
    """Render the trusted tagged package and compare its entries before using the download."""
    expected_compose = directory / "tagged-compose.yaml"
    compose_bytes = subprocess.check_output(
        ["bash", str(checkout / "scripts/release/render-compose.sh"), str(directory / "digests.json")],
        cwd=checkout,
    )
    expected_compose.write_bytes(compose_bytes.replace(b"\r\n", b"\n"))
    expected_zip = directory / "tagged-install.zip"
    subprocess.run(
        ["bash", str(checkout / "scripts/release/package-install.sh"), revision, str(expected_compose), str(expected_zip)],
        cwd=checkout, check=True, stdout=subprocess.DEVNULL,
    )
    with zipfile.ZipFile(downloaded) as actual, zipfile.ZipFile(expected_zip) as expected:
        if sorted(actual.namelist()) != sorted(expected.namelist()) or any(
            actual.getinfo(name).file_size != expected.getinfo(name).file_size
            or actual.getinfo(name).external_attr != expected.getinfo(name).external_attr
            or actual.read(name) != expected.read(name)
            for name in expected.namelist()
        ):
            raise ValueError("The published installer does not match the tagged Compose and deploy files")


def check_setup_page(link):
    url = urlsplit(link)
    if (url.scheme != "https" or url.hostname != "localhost" or url.path != "/setup"
            or not parse_qs(url.query).get("code")):
        raise ValueError("The published stack did not produce a localhost first-run setup link")
    connection = http.client.HTTPSConnection("localhost", url.port or 443,
                                             context=ssl._create_unverified_context(), timeout=10)
    try:
        connection.request("GET", f"{url.path}?{url.query}")
        response = connection.getresponse()
        if response.status != 200 or b'name="firm_name"' not in response.read(262144):
            raise ValueError("The published stack did not serve the first-run setup page")
    finally:
        connection.close()


def clean_compose_environment(compose_file):
    # Compose supports $NAME and ${NAME}; compare and run with neither host overrides nor env files.
    inputs = {name.upper() for name in re.findall(r"\$\{?([A-Za-z_][A-Za-z0-9_]*)", compose_file.read_text())}
    return {key: value for key, value in os.environ.items()
            if key.upper() not in inputs and not key.upper().startswith(("COMPOSE_", "TOGAVSU_"))}


def verify_and_start(checkout, directory, trusted_key, digests, tag, revision):
    key = directory / "deploy/release/cosign.pub"
    if key.read_bytes() != trusted_key:
        raise ValueError("The install ZIP's public key does not match the checked-out release key")
    docker = os.environ.get("DOCKER", "docker")
    engine = subprocess.check_output([docker, "info", "--format", "{{.OperatingSystem}}"], text=True)
    if "Docker Desktop" not in engine:
        raise ValueError("The published installer must be tested on Docker Desktop")

    # A new project gives the smoke test fresh volumes and confines cleanup to this run.
    project = "togavsu-certification-" + uuid.uuid4().hex[:12]
    env_file = directory.parent / "empty-compose.env"
    env_file.write_bytes(b"")
    compose = [docker, "compose", "--project-name", project, "--env-file", str(env_file), "-f", "compose.yaml"]
    env = clean_compose_environment(directory / "compose.yaml")
    config = json.loads(subprocess.check_output(
        compose + ["--profile", "*", "config", "--format", "json"], cwd=directory, env=env, text=True,
    ))
    services = config["services"]
    if any("build" in service for service in services.values()) or any(
        services.get(service, {}).get("image") != f"{REGISTRY}/{name}:{tag}@{digests[name]}"
        for service, name in SERVICES.items()
    ):
        raise ValueError("Published Compose must use the recorded image digests and contain no builds")
    cosign_env = {key: value for key, value in os.environ.items() if key.upper() != "COSIGN_REPOSITORY"}
    image_revisions = {}
    for name, digest in digests.items():
        ref = f"{REGISTRY}/{name}@{digest}"
        subprocess.run(
            [os.environ.get("COSIGN_BIN", "cosign"), "verify", "--key", str(key),
             "--insecure-ignore-tlog=true", ref],
            env=cosign_env, check=True, stdout=subprocess.DEVNULL,
        )
        subprocess.run([docker, "pull", "--platform", "linux/amd64", ref], check=True)
        label = subprocess.check_output(
            [docker, "image", "inspect", "--format", '{{ index .Config.Labels "org.opencontainers.image.revision" }}', ref],
            text=True,
        ).strip()
        if label != revision:
            raise ValueError(f"Signed image {name} does not record the tested revision")
        image_revisions[name] = label
        if name == "togavsu-core":
            demo_label = subprocess.check_output(
                [docker, "image", "inspect", "--format", '{{ index .Config.Labels "togavsu.demo" }}', ref], text=True,
            ).strip()
            if demo_label != "false":
                raise ValueError("The published core image is not labeled as a non-demo release")
            core_image_id = subprocess.check_output(
                [docker, "image", "inspect", "--format", "{{.Id}}", ref], text=True,
            ).strip()
    try:
        subprocess.run(compose + ["up", "-d", "--no-build", "--wait"], cwd=directory, env=env, check=True)
        core = subprocess.check_output(compose + ["ps", "-q", "core"], cwd=directory, env=env, text=True).strip()
        running_id = subprocess.check_output([docker, "inspect", "--format", "{{.Image}}", core], text=True).strip()
        if not core_image_id or running_id != core_image_id:
            raise ValueError("The running core is not the verified published image")
        subprocess.run(
            ["bash", str(checkout / "scripts/release/check-non-demo.sh"), "https://localhost", core_image_id],
            check=True,
        )
        # The first-run link includes a setup secret, so keep its output out of the evidence.
        link = subprocess.check_output(
            compose + ["exec", "-T", "core", "/usr/local/bin/core", "setup-link"], cwd=directory, env=env, text=True,
        ).strip()
        check_setup_page(link)
    finally:
        subprocess.run(compose + ["down", "--volumes", "--remove-orphans"], cwd=directory, env=env, check=True)
    return image_revisions


def save_platform_evidence(destination, evidence):
    with tempfile.TemporaryDirectory(dir=destination.parent) as directory:
        temporary = Path(directory, destination.name)
        temporary.write_text(json.dumps(evidence, indent=2) + "\n", encoding="utf-8")
        temporary.replace(destination)


def record(checkout, tag, phase_dir):
    checkout = checkout.resolve()
    host = host_platform()
    phase_dir.mkdir(parents=True, exist_ok=True)
    destination = phase_dir / f"desktop-install-{host}.json"
    evidence = {"desktop_platform": host, "release_tag": tag, "tested_revision": None,
                "working_tree_dirty": None, "status": "pending"}
    save_platform_evidence(destination, evidence)
    try:
        if sys.version_info < (3, 11):
            raise SystemExit("The installer recorder requires Python 3.11 or later")
        if not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.]+)?", tag):
            raise SystemExit("Expected a release tag")
        revision = subprocess.check_output(["git", "rev-parse", "--verify", "HEAD"], cwd=checkout, text=True).strip()
        evidence["tested_revision"] = revision
        tagged = subprocess.run(
            ["git", "rev-parse", "--verify", f"refs/tags/{tag}^{{commit}}"],
            cwd=checkout, capture_output=True, text=True,
        )
        if tagged.returncode or tagged.stdout.strip() != revision:
            raise SystemExit("The release tag must resolve to the checked-out commit")
        evidence["working_tree_dirty"] = bool(subprocess.check_output(
            ["git", "status", "--porcelain", "--untracked-files=no"], cwd=checkout, text=True,
        ).strip())
        if evidence["working_tree_dirty"]:
            raise SystemExit("Run from an unedited tagged checkout")
        published_revision = subprocess.check_output(
            ["bash", str(checkout / "scripts/release/published-tag-revision.sh"), tag], text=True,
        ).strip()
        if published_revision != revision:
            raise ValueError("The published GitHub tag does not match the tested revision")
        require_local_docker()
        archive_name = f"togavsu-install-{tag}.zip"
        gh = os.environ.get("GH", "gh")
        repo = "github.com/CharitonMedia/togavsu"
        gh_env = dict(os.environ, GH_HOST="github.com")
        release = json.loads(subprocess.check_output(
            [gh, "release", "view", tag, "--repo", repo, "--json", "tagName,isDraft,publishedAt"], env=gh_env, text=True,
        ))
        if release.get("tagName") != tag or release.get("isDraft") is not False or not release.get("publishedAt"):
            raise ValueError("The tagged GitHub release must be published")
        with tempfile.TemporaryDirectory(prefix="togavsu-desktop-") as output:
            directory = Path(output)
            subprocess.run(
                [gh, "release", "download", tag, "--repo", repo,
                 "--pattern", archive_name, "--pattern", "digests.json", "--dir", output], env=gh_env, check=True,
            )
            archive = directory / archive_name
            digests = published_digests(directory / "digests.json", tag, revision)
            with archive.open("rb") as data:
                archive_digest = hashlib.file_digest(data, "sha256").hexdigest()
            check_tagged_install(checkout, revision, directory, archive)
            install = unpack_install(archive, directory)
            trusted_key = (checkout / "deploy/release/cosign.pub").read_bytes()
            image_revisions = verify_and_start(checkout, install, trusted_key, digests, tag, revision)
        evidence.update(status="pass", published_release=release, install_zip=archive_name, install_zip_sha256=archive_digest,
                        published_digest_revision=revision, verified_image_digests=digests,
                        verified_image_revisions=image_revisions, core_non_demo=True)
    finally:
        save_platform_evidence(destination, evidence)
    print(f"Desktop evidence: {destination}")
    return 0


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("checkout", type=Path, help="clean checkout of the release tag under test")
    parser.add_argument("tag")
    parser.add_argument("phase_dir", type=Path)
    args = parser.parse_args()
    return record(args.checkout, args.tag, args.phase_dir)


if __name__ == "__main__":
    sys.exit(main())
