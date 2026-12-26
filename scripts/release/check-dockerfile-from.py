#!/usr/bin/env python3
"""Fail if a Dockerfile builds from Debian or a Debian-based image.

Usage: check-dockerfile-from.py [--all | FILE...]

--all (the default) checks every Dockerfile git tracks under the current folder, so the
module release workflow can run this copy on a module's checkout. With FILE arguments it
checks only those: a file that no longer exists, or isn't named like a Dockerfile, is skipped.
It reads FROM, COPY --from= and RUN --mount=...from=, and needs no Docker and no network.
"""
from pathlib import Path
import re
import subprocess
import sys


# Docker Hub official images whose default variant is Debian. A tag must say "alpine" to pass.
DEBIAN_BY_DEFAULT = frozenset({
    "buildpack-deps", "gcc", "golang", "haproxy", "httpd", "memcached", "nginx", "node",
    "perl", "php", "postgres", "python", "redis", "ruby", "rust",
})
# Words in a tag that mean Debian.
DEBIAN_TAG_WORDS = ("debian", "bookworm", "trixie", "bullseye", "buster", "stretch", "forky", "sid")
DOCKER_HUB = frozenset({"docker.io", "index.docker.io", "registry-1.docker.io"})

VARIABLE = re.compile(r"\$(?:(\w+)|\{(\w+)(?::([-+])([^}]*))?\})")


def is_dockerfile(path):
    name = Path(path).name
    return name == "Dockerfile" or name.startswith("Dockerfile.") or name.endswith(".Dockerfile")


def split_image(image):
    """Return (registry, repository path, tag) in lower case; the digest is dropped."""
    name = image.lower().split("@", 1)[0]
    tag = None
    last = name.rsplit("/", 1)[-1]
    if ":" in last:
        name, tag = name.rsplit(":", 1)
    parts = name.split("/")
    registry = None
    if len(parts) > 1 and ("." in parts[0] or ":" in parts[0] or parts[0] == "localhost"):
        registry = parts.pop(0)
    return registry, parts, tag


def debian_reason(image):
    """Say why an image is Debian, or return None when it isn't known to be."""
    registry, parts, tag = split_image(image)
    path = "/".join(parts)
    words = re.findall(r"[a-z]+", tag or "")
    if "debian" in parts:
        return "the image is Debian"
    if "distroless" in path:
        return "distroless images are built from Debian"
    for word in DEBIAN_TAG_WORDS:
        if word in words:
            return f"the tag names Debian ({word})"
    if "alpine" in words:
        return None
    if "slim" in words:
        return "a slim tag is a Debian image"
    if registry is None or registry in DOCKER_HUB:
        official = parts[1:] if parts[0] == "library" else parts
        if len(official) == 1 and official[0] in DEBIAN_BY_DEFAULT:
            if tag is None:
                return f"{official[0]} with no tag is the Debian image; use an alpine tag"
            return f"{official[0]}:{tag} is the Debian image; use an alpine tag"
    return None


def instructions(text):
    """Yield (line number, instruction text), with continuation lines joined and comments dropped."""
    escape = "\\"
    directive = re.match(r"\s*#\s*escape\s*=\s*(\S)", text)
    if directive:
        escape = directive.group(1)
    start, joined = 0, ""
    for number, line in enumerate(text.splitlines(), 1):
        stripped = line.strip()
        if stripped.startswith("#") or (joined and not stripped):
            continue
        if not joined:
            start = number
        if stripped.endswith(escape):
            joined += stripped[:-1] + " "
            continue
        joined += stripped
        if joined.strip():
            yield start, joined.strip()
        joined = ""
    if joined.strip():
        yield start, joined.strip()


def expand(value, args):
    """Fill in $NAME, ${NAME} and ${NAME:-fallback} from ARG defaults.

    Returns (text, None), or (None, NAME) for the first variable with no default.
    """
    missing = []

    def replace(match):
        name = match.group(1) or match.group(2)
        operator, word = match.group(3), match.group(4)
        default = args.get(name)
        if operator == "-":
            return default if default else word
        if operator == "+":
            return word if default else ""
        if default is None:
            missing.append(name)
            return ""
        return default

    text = VARIABLE.sub(replace, value)
    return (None, missing[0]) if missing else (text, None)


def unquote(value):
    if len(value) >= 2 and value[0] == value[-1] and value[0] in "\"'":
        return value[1:-1]
    return value


def outside_sources(keyword, rest):
    """List the --from= values of a COPY, and the from= values of a RUN's --mount flags."""
    found = []
    for word in rest.split():
        if not word.startswith("--"):
            break
        flag, _, value = word.partition("=")
        if keyword == "COPY" and flag == "--from":
            found.append(("COPY --from=", unquote(value)))
        if keyword == "RUN" and flag == "--mount":
            for option in value.split(","):
                key, _, source = option.partition("=")
                if key == "from":
                    found.append(("RUN --mount from=", unquote(source)))
    return found


def check_text(text, label):
    """Return one message for each Debian base, or base that can't be checked, in a Dockerfile."""
    problems = []
    global_args, args = {}, {}
    stages = []
    seen_from = False

    def check(line, prefix, written, stage_ok):
        image, missing = expand(written, args)
        if missing:
            problems.append(f"{label}:{line}: {prefix}{written}: can't be checked: no default for {missing}")
            return None
        if image == "scratch" or image.lower() in stages or (stage_ok and image.isdigit()):
            return image
        if not image:
            problems.append(f"{label}:{line}: {prefix}{written}: can't be checked: the image name is empty")
            return None
        reason = debian_reason(image)
        if reason:
            problems.append(f"{label}:{line}: {prefix}{image}: {reason}")
        return image

    for line, instruction in instructions(text):
        keyword, _, rest = instruction.partition(" ")
        keyword, rest = keyword.upper(), rest.strip()
        if keyword == "ARG":
            # ARG NAME=default. A bare ARG NAME inside a stage takes the global default.
            for word in rest.split():
                name, equals, default = word.partition("=")
                value = unquote(default) if equals else (global_args.get(name) if seen_from else None)
                if value is not None:
                    value, _ = expand(value, args)
                args[name] = value
                if not seen_from:
                    global_args[name] = value
        elif keyword == "FROM":
            seen_from = True
            # Only the ARGs before the first FROM count in a FROM line.
            args = dict(global_args)
            words = [word for word in rest.split() if not word.startswith("--")]
            if not words:
                continue
            check(line, "FROM ", unquote(words[0]), False)
            if len(words) >= 3 and words[1].upper() == "AS":
                stages.append(words[2].lower())
        elif keyword in ("COPY", "RUN"):
            for prefix, source in outside_sources(keyword, rest):
                check(line, prefix, source, True)
    return problems


def tracked_dockerfiles():
    listed = subprocess.check_output(["git", "ls-files", "-z"]).decode("utf-8")
    return [(Path(name), name) for name in listed.split("\0") if name and is_dockerfile(name)]


def main(arguments):
    if any(argument in ("-h", "--help") for argument in arguments):
        print(__doc__.strip())
        return 0
    if not arguments or arguments == ["--all"]:
        files = tracked_dockerfiles()
    elif "--all" in arguments:
        print("Give --all or a list of files, not both", file=sys.stderr)
        return 2
    else:
        files = [(Path(name), name) for name in arguments if is_dockerfile(name)]
    problems = []
    checked = 0
    for path, label in files:
        if not path.is_file():
            continue
        checked += 1
        problems += check_text(path.read_text(encoding="utf-8", errors="replace"), label)
    if problems:
        print("\n".join(problems))
        print(f"{len(problems)} Debian or unchecked base image(s) in {checked} Dockerfile(s). "
              "Use an Alpine, Ubuntu or scratch base.")
        return 1
    print(f"No Debian base image in {checked} Dockerfile(s)")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
