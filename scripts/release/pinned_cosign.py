"""Resolve the version of Cosign approved for release certification."""
import hashlib
import platform
from pathlib import Path
import shutil
import sys


# SHA-256 values from the upstream v3.1.7 release's cosign_checksums.txt.
CHECKSUMS = {
    ("Linux", "amd64"): "51c91de4d1a42872db0067b48518175e8cb08f6c1d53c21bdc8cb1c552f53afe",
    ("Linux", "arm64"): "c84ae4e7cf6e53144927a255cc74f160d737d916332d2e78eec681ec33b90977",
    ("Darwin", "amd64"): "95e7b4de8ede9874d7e3550e80ba792341490fa6ad33b8dd704dec9fa86943b6",
    ("Darwin", "arm64"): "b631fe3891235e5359c0564b789b958862b36cb16ef476954caac7e57c150522",
    ("Windows", "amd64"): "be12bfd0f59136ea1c044edbca976a15b448a931239c58e020edc90dd6721695",
}


def pinned_cosign(requested):
    machine = platform.machine().lower()
    arch = {"x86_64": "amd64", "aarch64": "arm64"}.get(machine, machine)
    system = "Windows" if sys.platform == "cygwin" else platform.system()
    expected = CHECKSUMS.get((system, arch))
    found = shutil.which(requested)
    if expected is None or found is None:
        raise ValueError("Certification requires an upstream Cosign v3.1.7 binary for this platform")
    binary = Path(found).resolve()
    with binary.open("rb") as stream:
        digest = hashlib.file_digest(stream, "sha256").hexdigest()
    if digest != expected:
        raise ValueError("Cosign SHA-256 does not match the approved upstream v3.1.7 binary")
    return str(binary)


if __name__ == "__main__":
    try:
        print(pinned_cosign(sys.argv[1]))
    except (OSError, ValueError) as exc:
        raise SystemExit(str(exc))
