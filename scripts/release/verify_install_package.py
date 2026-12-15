#!/usr/bin/env python3
"""Match a published installer to the package generated from the tagged tree."""
from pathlib import Path
import subprocess
import sys
import zipfile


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



if __name__ == "__main__":
    checkout, revision, directory, downloaded = sys.argv[1:]
    try:
        check_tagged_install(Path(checkout), revision, Path(directory), Path(downloaded))
    except (OSError, ValueError, zipfile.BadZipFile, subprocess.CalledProcessError) as error:
        sys.exit(str(error))
