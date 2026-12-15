"""Resolve the version of Cosign approved for release certification."""
import hashlib
import platform
from pathlib import Path
import shutil
import sys


# SHA-256 values from the upstream v2.4.1 release's cosign_checksums.txt.
CHECKSUMS = {
    ("Linux", "amd64"): "8b24b946dd5809c6bd93de08033bcf6bc0ed7d336b7785787c080f574b89249b",
    ("Linux", "arm64"): "3b2e2e3854d0356c45fe6607047526ccd04742d20bd44afb5be91fa2a6e7cb4a",
    ("Darwin", "amd64"): "666032ca283da92b6f7953965688fd51200fdc891a86c19e05c98b898ea0af4e",
    ("Darwin", "arm64"): "13343856b69f70388c4fe0b986a31dde5958e444b41be22d785d3dc5e1a9cc62",
    ("Windows", "amd64"): "8d57f8a42a981d27290c4227271fa9f0f62ca6630eb4a21d316bd6b01405b87c",
}


def pinned_cosign(requested):
    machine = platform.machine().lower()
    arch = {"x86_64": "amd64", "aarch64": "arm64"}.get(machine, machine)
    system = "Windows" if sys.platform == "cygwin" else platform.system()
    expected = CHECKSUMS.get((system, arch))
    found = shutil.which(requested)
    if expected is None or found is None:
        raise ValueError("Certification requires an upstream Cosign v2.4.1 binary for this platform")
    binary = Path(found).resolve()
    with binary.open("rb") as stream:
        digest = hashlib.file_digest(stream, "sha256").hexdigest()
    if digest != expected:
        raise ValueError("Cosign SHA-256 does not match the approved upstream v2.4.1 binary")
    return str(binary)


if __name__ == "__main__":
    try:
        print(pinned_cosign(sys.argv[1]))
    except (OSError, ValueError) as exc:
        raise SystemExit(str(exc))
