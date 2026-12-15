#!/usr/bin/env python3
"""Match a published installer to the package generated from the tagged tree."""
from pathlib import Path
import os
import subprocess
import sys
import zipfile


def check_tagged_install(checkout, revision, directory, downloaded, standalone_compose=None):
    """Render the trusted tagged package and compare its entries before using the download."""
    git_env = dict(os.environ, GIT_NO_REPLACE_OBJECTS="1")
    source_compose = directory / "tagged-source-compose.yaml"
    source_compose.write_bytes(subprocess.check_output(
        ["git", "show", f"{revision}:compose.yaml"], cwd=checkout, env=git_env,
    ))
    expected_compose = directory / "tagged-compose.yaml"
    compose_bytes = subprocess.check_output(
        ["bash", str(checkout / "scripts/release/render-compose.sh"), str(directory / "digests.json"), str(source_compose)],
        cwd=checkout, env=git_env,
    )
    compose_bytes = compose_bytes.replace(b"\r\n", b"\n")
    if standalone_compose is not None and standalone_compose.read_bytes() != compose_bytes:
        raise ValueError("The standalone Compose asset does not match the tagged digest-pinned configuration")
    expected_compose.write_bytes(compose_bytes)
    expected_zip = directory / "tagged-install.zip"
    subprocess.run(
        ["bash", str(checkout / "scripts/release/package-install.sh"), revision, str(expected_compose), str(expected_zip)],
        cwd=checkout, env=git_env, check=True, stdout=subprocess.DEVNULL,
    )
    with zipfile.ZipFile(downloaded) as actual, zipfile.ZipFile(expected_zip) as expected:
        if sorted(actual.namelist()) != sorted(expected.namelist()) or any(
            actual.getinfo(name).file_size != expected.getinfo(name).file_size
            or actual.getinfo(name).external_attr != expected.getinfo(name).external_attr
            or actual.read(name) != expected.read(name)
            for name in expected.namelist()
        ):
            raise ValueError("The published installer does not match the tagged Compose and deploy files")



if __name__ == "__main__":
    checkout, revision, directory, downloaded, standalone_compose = sys.argv[1:]
    try:
        check_tagged_install(Path(checkout), revision, Path(directory), Path(downloaded), Path(standalone_compose))
    except (OSError, ValueError, zipfile.BadZipFile, subprocess.CalledProcessError) as error:
        sys.exit(str(error))
