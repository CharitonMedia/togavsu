#!/usr/bin/env python3
"""Check that Togavsu can start here, before anything starts.

Validates the bind address and host ports and checks that they are free, that no other
install on this computer uses the same Compose project, and that Docker can still hand
out the networks the stack needs. A conflict names what is in the way and prints settings
that work.

Reads the same .env names Docker Compose uses. Does not edit compose.yaml or any other
shipped file, and never touches another program or container. To test for free network
ranges it creates empty networks named togavsu-preflight-* and removes them again.
With --fix-networks it may write compose.override.yaml, when there is none.
Exit 0 when the stack can start; exit 2 on bad input or a conflict.
"""
from __future__ import annotations

import errno
import ipaddress
import json
import os
from pathlib import Path
import re
import socket
import subprocess
import sys

BIND = "TOGAVSU_BIND_ADDRESS"
HTTP = "TOGAVSU_HTTP_PORT"
HTTPS = "TOGAVSU_HTTPS_PORT"
PUBLIC_HTTPS = "TOGAVSU_PUBLIC_HTTPS_PORT"
DOMAIN = "TOGAVSU_DOMAIN"
PROJECT = "COMPOSE_PROJECT_NAME"
DEFAULT_BIND = "0.0.0.0"
DEFAULT_HTTP = "80"
DEFAULT_HTTPS = "443"
DEFAULT_DOMAIN = "localhost"
# Tried in this order when a port is taken. Below 32768, where Linux starts handing out
# ports for outgoing connections.
SPARE_HTTP = (8080, 18080, 28080)
SPARE_HTTPS = (8443, 18443, 28443)
# Where --fix-networks looks for /24 ranges. Docker's own defaults are elsewhere.
SPARE_RANGES = ("10.89.0.0/16", "10.213.0.0/16", "172.16.0.0/16")
OVERRIDES = ("compose.override.yaml", "compose.override.yml")
NO_RANGE = ("fully subnetted", "non-overlapping", "overlaps with other one", "invalid pool request")
CANONICAL_PORT = re.compile(r"^[1-9][0-9]*$")
EADDRNOTAVAIL = {errno.EADDRNOTAVAIL, 99, 10049}
EADDRINUSE = {errno.EADDRINUSE, 98, 10048}
EACCES = {errno.EACCES, 13, 10013}


def fail(message: str) -> None:
    print(message, file=sys.stderr)
    raise SystemExit(2)


def install_dir() -> Path:
    cwd = Path.cwd()
    if (cwd / "compose.yaml").is_file():
        return cwd
    return Path(__file__).resolve().parents[2]


def load_dotenv(directory: Path) -> dict[str, str]:
    values: dict[str, str] = {}
    path = directory / ".env"
    if not path.is_file():
        return values
    for raw in path.read_text(encoding="utf-8").splitlines():
        line = raw.strip()
        if not line or line.startswith("#") or "=" not in line:
            continue
        name, _, value = line.partition("=")
        name = re.sub(r"^export\s+", "", name.strip())
        value = value.strip().strip("'").strip('"')
        if name:
            values[name] = value
    return values


def setting(name: str, default: str, dotenv: dict[str, str]) -> str:
    # Match Docker Compose: a set shell variable wins over .env, and an empty
    # value is treated as unset so ${VAR:-default} and this reader agree.
    # Port values stay exact: Compose and Caddy reject leading or trailing spaces.
    if name in os.environ:
        value = os.environ[name]
        if name in (HTTP, HTTPS, PUBLIC_HTTPS):
            return default if value == "" else value
        value = value.strip()
        return value if value else default
    if name in dotenv:
        value = dotenv[name]
        if name in (HTTP, HTTPS, PUBLIC_HTTPS):
            return default if value == "" else value
        value = value.strip()
        return value if value else default
    return default


def parse_bind(value: str) -> str:
    try:
        address = ipaddress.ip_address(value)
    except ValueError:
        fail(
            f"{BIND}={value!r} is not an IPv4 address. "
            f"Use an address on this computer, such as 0.0.0.0 or 127.0.0.1. "
            f"Do not edit compose.yaml; set {BIND} in .env or the shell."
        )
    if address.version != 4:
        fail(
            f"{BIND}={value!r} is not an IPv4 address. "
            f"Togavsu binds IPv4 host ports. Set {BIND} in .env or the shell."
        )
    return str(address)


def parse_port(name: str, value: str) -> int:
    if not CANONICAL_PORT.fullmatch(value):
        fail(
            f"{name}={value!r} is not a valid port. "
            f"Use a whole number from 1 to 65535, with no leading zeros. "
            f"Set {name} in .env or the shell; do not edit compose.yaml."
        )
    port = int(value)
    if port > 65535:
        fail(
            f"{name}={value!r} is not a valid port. "
            f"Use a whole number from 1 to 65535. Set {name} in .env or the shell; "
            f"do not edit compose.yaml."
        )
    return port


def public_url(domain: str, https_port: int) -> str:
    host = domain
    if ":" in host and not host.startswith("["):
        host = f"[{host}]"
    if https_port == 443:
        return f"https://{host}/"
    return f"https://{host}:{https_port}/"


def error_codes(error: OSError) -> set[int]:
    codes = set()
    if getattr(error, "errno", None) is not None:
        codes.add(error.errno)
    if getattr(error, "winerror", None) is not None:
        codes.add(error.winerror)
    return codes


def linux_privileged_port(port: int) -> bool:
    # Unprivileged Linux users cannot bind ports below 1024, but the Docker
    # daemon usually can. Windows and high ports do not get that exception.
    return os.name != "nt" and port < 1024


def bind_denied(address: str, port: int, name: str) -> str:
    return (
        f"The host denied binding {address} port {port} for {name}. "
        f"The port may be reserved or excluded, or this process may lack permission to bind it. "
        f"Choose another {name} or {BIND} in .env or the shell, then run this preflight again. "
        f"Do not edit compose.yaml."
    )


def address_unavailable(address: str, name: str) -> str:
    return (
        f"{BIND}={address} is not assigned on this host, so {name} cannot bind there. "
        f"Use an address that belongs to this computer, such as 0.0.0.0 or 127.0.0.1. "
        f"Set {BIND} in .env or the shell, then run this preflight again. "
        f"Do not edit compose.yaml."
    )


def ensure_local_bind_address(address: str, name: str) -> None:
    if address == "0.0.0.0":
        return
    sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    try:
        sock.bind((address, 0))
    except OSError as error:
        if error_codes(error) & EADDRNOTAVAIL:
            fail(address_unavailable(address, name))
        fail(
            f"{BIND}={address} cannot be used on this host ({error}). "
            f"Set {BIND} in .env or the shell, then run this preflight again. "
            f"Do not edit compose.yaml."
        )
    finally:
        sock.close()


def decode_proc_ipv4(hex_ip: str) -> str:
    packed = bytes.fromhex(hex_ip)
    return socket.inet_ntoa(packed[::-1])


def decode_proc_ipv6(hex_ip: str) -> ipaddress.IPv6Address:
    raw = b"".join(bytes.fromhex(hex_ip[index:index + 8])[::-1] for index in range(0, 32, 8))
    return ipaddress.IPv6Address(raw)


def parse_proc_listeners(text: str, ipv6: bool) -> list[tuple[str, int, str]]:
    listeners: list[tuple[str, int, str]] = []
    for raw in text.splitlines()[1:]:
        parts = raw.split()
        if len(parts) < 4 or parts[3] != "0A":
            continue
        local = parts[1]
        if ":" not in local:
            continue
        hex_ip, hex_port = local.rsplit(":", 1)
        try:
            port = int(hex_port, 16)
            if ipv6:
                address = decode_proc_ipv6(hex_ip)
                mapped = address.ipv4_mapped
                if mapped is not None:
                    listeners.append(("ipv4", str(mapped), port))
                else:
                    listeners.append(("ipv6", str(address), port))
            else:
                listeners.append(("ipv4", decode_proc_ipv4(hex_ip), port))
        except (ValueError, OSError):
            continue
    return listeners


def read_linux_listeners() -> list[tuple[str, int, str]]:
    tcp = Path("/proc/net/tcp").read_text(encoding="utf-8")
    try:
        tcp6 = Path("/proc/net/tcp6").read_text(encoding="utf-8")
    except FileNotFoundError:
        tcp6 = ""
    return parse_proc_listeners(tcp, ipv6=False) + parse_proc_listeners(tcp6, ipv6=True)


def listener_conflicts(bind_address: str, family: str, listener: str) -> bool:
    if family == "ipv4":
        if bind_address == "0.0.0.0":
            return True
        return listener in ("0.0.0.0", bind_address)
    if listener == "::":
        return True
    return False


def format_listener(family: str, listener: str, port: int) -> str:
    if family == "ipv6":
        return f"[{listener}]:{port}"
    return f"{listener}:{port}"


def privileged_unverified(address: str, port: int, name: str) -> str:
    return (
        f"Could not verify whether port {port} on {address} is free for {name}. "
        f"This process cannot bind privileged ports, and the Linux listener tables "
        f"/proc/net/tcp or /proc/net/tcp6 could not be read. "
        f"Run this preflight with sudo, set {HTTP} and {HTTPS} to 1024 or higher, "
        f"or inspect listeners with ss -tln. Then run this preflight again. "
        f"Do not edit compose.yaml."
    )


def privileged_conflict(address: str, port: int, name: str, listener: str) -> str:
    return (
        f"Port {port} on {address} conflicts with an existing listener on {listener}{port_holder(address, port)}. "
        + ways_on(address, name)
    )


def verify_linux_privileged_bind(address: str, port: int, name: str) -> None:
    ensure_local_bind_address(address, name)
    try:
        listeners = read_linux_listeners()
    except OSError:
        fail(privileged_unverified(address, port, name))
    for family, listener, listener_port in listeners:
        if listener_port != port:
            continue
        if listener_conflicts(address, family, listener):
            fail(privileged_conflict(address, port, name, format_listener(family, listener, port)))


def handle_bind_permission(address: str, port: int, name: str) -> None:
    if linux_privileged_port(port):
        verify_linux_privileged_bind(address, port, name)
        return
    fail(bind_denied(address, port, name))


def probe(address: str, port: int, name: str) -> None:
    sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    try:
        sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 0)
        if hasattr(socket, "SO_EXCLUSIVEADDRUSE"):
            sock.setsockopt(socket.SOL_SOCKET, socket.SO_EXCLUSIVEADDRUSE, 1)
        sock.bind((address, port))
    except PermissionError:
        handle_bind_permission(address, port, name)
        return
    except OSError as error:
        codes = error_codes(error)
        if codes & EADDRNOTAVAIL:
            fail(address_unavailable(address, name))
        if codes & EADDRINUSE:
            fail(port_conflict(address, port, name))
        if codes & EACCES:
            handle_bind_permission(address, port, name)
            return
        fail(
            f"Port {port} on {address} cannot be bound ({error}). "
            f"{name} cannot use that address and port. Set {BIND} or {name} in .env "
            f"or the shell, then run this preflight again. Do not edit compose.yaml."
        )
    finally:
        sock.close()


def port_conflict(address: str, port: int, name: str) -> str:
    return f"Port {port} on {address} is in use{port_holder(address, port)}. " + ways_on(address, name)


def command(*args: str, cwd: Path | None = None) -> subprocess.CompletedProcess | None:
    try:
        return subprocess.run(args, cwd=cwd, text=True, encoding="utf-8", errors="replace",
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=30)
    except (OSError, subprocess.TimeoutExpired):
        return None


def docker(*args: str, cwd: Path | None = None) -> subprocess.CompletedProcess | None:
    return command(os.environ.get("DOCKER") or "docker", *args, cwd=cwd)


def compose_containers() -> list[dict]:
    """Every container, with its Compose labels and the IPv4 host ports it publishes."""
    fields = ['{{.Names}}'] + ['{{.Label "com.docker.compose.%s"}}' % label
                               for label in ("project", "project.working_dir", "service")] + ['{{.Ports}}']
    listed = docker("ps", "--all", "--no-trunc", "--format", "\t".join(fields))
    if listed is None or listed.returncode != 0:
        return []
    found = []
    for line in listed.stdout.splitlines():
        parts = line.split("\t")
        if len(parts) != 5:
            continue
        ports = [(host, int(first), int(last or first)) for host, first, last in
                 re.findall(r"([0-9.]+):(\d+)(?:-(\d+))?->[0-9-]+/tcp", parts[4])]
        found.append(dict(zip(("name", "project", "folder", "service"), parts), ports=ports))
    return found


def publishers(address: str, port: int) -> list[dict]:
    return [c for c in compose_containers()
            if any(first <= port <= last and listener_conflicts(address, "ipv4", host) for host, first, last in c["ports"])]


def port_holder(address: str, port: int) -> str:
    """What holds the port, as the end of a sentence, or "" when this account can't tell."""
    held = publishers(address, port)
    if held:
        return f" by the Docker container {held[0]['name']}"
    if os.name == "nt":
        found = command("powershell", "-NoProfile", "-Command",
                        f"Get-NetTCPConnection -State Listen -LocalPort {port} | ForEach-Object "
                        "{ (Get-Process -Id $_.OwningProcess).ProcessName } | Select-Object -First 1")
        name = found.stdout.strip() if found else ""
    elif sys.platform == "darwin":
        found = command("lsof", "-nP", f"-iTCP:{port}", "-sTCP:LISTEN", "-Fc")
        name = next((line[1:] for line in (found.stdout if found else "").splitlines() if line.startswith("c")), "")
    else:
        found = command("ss", "-Hltnp", f"sport = :{port}")
        match = re.search(r'users:\(\("([^"]+)"', found.stdout if found else "")
        name = match.group(1) if match else ""
        if found and not name:
            return f" (run \"sudo ss -ltnp 'sport = :{port}'\" to see by what)"
    return f" by {name}" if name else ""


def port_free(address: str, port: int) -> bool:
    sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    try:
        if hasattr(socket, "SO_EXCLUSIVEADDRUSE"):
            sock.setsockopt(socket.SOL_SOCKET, socket.SO_EXCLUSIVEADDRUSE, 1)
        sock.bind((address, port))
    except OSError:
        return False
    finally:
        sock.close()
    # Docker can hold a published port with nothing listening on it.
    return not publishers(address, port)


def ways_on(address: str, name: str) -> str:
    """Settings that work here, once a port is taken."""
    domain = setting(DOMAIN, DEFAULT_DOMAIN, load_dotenv(install_dir()))
    http_port, https_port = (
        next((port for port in ports if port_free(address, port) and port_free("127.0.0.1", port)), None)
        for ports in (SPARE_HTTP, SPARE_HTTPS))
    message = f"{name} cannot bind there. Leave the existing listener alone. Do not edit compose.yaml.\n"
    if http_port is None or https_port is None:
        return message + (f"Set {HTTP} and {HTTPS} to free ports, or {BIND} to an address where they are free, "
                          f"in .env or the shell, then run this preflight again.")
    message += (
        f"Put one of these in .env, then run this preflight again.\n"
        f"\nOther ports. Staff type {public_url(domain, https_port)}\n"
        f"  {HTTP}={http_port}\n  {HTTPS}={https_port}\n"
    )
    if not re.fullmatch(r"[0-9.]+", domain):
        name_line = "" if domain != DEFAULT_DOMAIN else f"  {DOMAIN}=togavsu.yourfirm.com\n"
        public = public_url(domain if domain != DEFAULT_DOMAIN else "togavsu.yourfirm.com", 443)
        message += (
            f"\nThe usual address, {public}, when the program on the port is a web server that can pass that "
            f"name to Togavsu. That server's own settings are in the install guide, under Behind a web server you already run.\n"
            f"{name_line}  {BIND}=127.0.0.1\n  {HTTP}={http_port}\n  {HTTPS}={https_port}\n"
            f"  {PUBLIC_HTTPS}=443\n  TOGAVSU_TRUSTED_PROXY=host\n"
        )
    return message + (f"\nOr set {BIND} to one address of this computer where the port is free. "
                      f"A public certificate from Togavsu itself needs ports 80 and 443.")


def same_folder(left: str, right: Path) -> bool:
    return os.path.normcase(os.path.realpath(left)) == os.path.normcase(os.path.realpath(right))


def check_project(directory: Path, project: str, chosen: bool) -> None:
    """Two installs with one project name share containers and volumes: the second start
    would take over the first firm's."""
    if chosen:
        return
    containers = compose_containers()
    other = next((c["folder"] for c in containers
                  if c["project"] == project and c["folder"] and not same_folder(c["folder"], directory)), None)
    if other is None:
        return
    taken = {c["project"] for c in containers}
    spare = next(f"{project}-{n}" for n in range(2, 1000) if f"{project}-{n}" not in taken)
    fail(
        f"Another install on this computer already uses the Docker Compose project name {project}, from {other}. "
        f"Starting this one would replace its containers and use its data.\n"
        f"For a second, separate install, put {PROJECT}={spare} in .env here.\n"
        f"If that folder is this same install, moved or under another path, put {PROJECT}={project} in .env.\n"
        f"Then run this preflight again."
    )


def used_ranges() -> list[ipaddress.IPv4Network]:
    used = []
    names = docker("network", "ls", "--quiet")
    if names and names.returncode == 0 and names.stdout.split():
        shown = docker("network", "inspect", "--format", "{{range .IPAM.Config}}{{println .Subnet}}{{end}}",
                       *names.stdout.split())
        for item in (shown.stdout if shown else "").split():
            if ":" not in item:
                used.append(ipaddress.ip_network(item, strict=False))
    try:
        for line in Path("/proc/net/route").read_text(encoding="utf-8").splitlines()[1:]:
            parts = line.split()
            mask = decode_proc_ipv4(parts[7])
            if mask != "0.0.0.0":
                used.append(ipaddress.ip_network(f"{decode_proc_ipv4(parts[1])}/{mask}", strict=False))
    except (OSError, ValueError, IndexError):
        pass
    return used


def try_networks(networks: dict[str, list[str]]) -> str:
    """Create every network at once, the way the first start would, and remove them.
    Returns Docker's complaint about address ranges, or ""."""
    created = []
    try:
        for index, subnets in enumerate(networks.values()):
            name = f"togavsu-preflight-{os.getpid()}-{index}"
            result = docker("network", "create", "--internal", "--label", "togavsu.preflight=1",
                            *[f"--subnet={subnet}" for subnet in subnets], name)
            if result is None:
                return ""
            if result.returncode != 0:
                error = result.stderr.strip()
                return error if any(text in error.lower() for text in NO_RANGE) else ""
            created.append(name)
        return ""
    finally:
        if created:
            docker("network", "rm", *created)


def spare_ranges(networks: list[str]) -> dict[str, list[str]] | None:
    used = used_ranges()
    for block in SPARE_RANGES:
        free = (str(net) for net in ipaddress.ip_network(block).subnets(new_prefix=24)
                if not any(net.overlaps(other) for other in used))
        found = {name: [subnet] for name, subnet in zip(networks, free)}
        if len(found) == len(networks) and not try_networks(found):
            return found
    return None


def check_networks(directory: Path, config: dict, fix: bool) -> None:
    existing = docker("network", "ls", "--format", "{{.Name}}")
    if existing is None or existing.returncode != 0:
        return
    have = set(existing.stdout.split())
    wanted = {}
    for key, network in (config.get("networks") or {}).items():
        network = network or {}
        if not network.get("external") and network.get("name") not in have:
            wanted[key] = [item["subnet"] for item in (network.get("ipam") or {}).get("config") or [] if item.get("subnet")]
    problem = try_networks(wanted)
    if not problem:
        print(f"preflight: Docker can create the {len(wanted)} networks Togavsu needs" if wanted
              else "preflight: this install's Docker networks exist")
        return
    message = (f"Docker has no free address range for Togavsu's networks. It said: {problem}\n"
               f"Each Docker project on this computer holds a range. Leave the others alone.\n")
    spare = spare_ranges(list(wanted))
    if spare is None:
        fail(message + "Give the networks free ranges in compose.override.yaml, or remove Docker networks nothing "
                       "uses with \"docker network prune\", then run this preflight again.")
    block = "networks:\n" + "".join(
        f"  {name}:\n    ipam:\n      config:\n        - subnet: {subnets[0]}\n" for name, subnets in spare.items())
    present = next((name for name in OVERRIDES if (directory / name).exists()), None)
    if present or os.environ.get("COMPOSE_FILE"):
        fail(message + f"These ranges are free. Put them in {present or 'one of the files COMPOSE_FILE names'}, "
                       f"then run this preflight again:\n\n{block}")
    if not fix:
        fail(message + "These ranges are free:\n\n" + block +
             "\nRun this preflight again with --fix-networks to save them in compose.override.yaml, "
             "which Docker Compose reads on its own. Do not edit compose.yaml.")
    (directory / OVERRIDES[0]).write_text(
        "# Docker on this computer had no free address range left for Togavsu's networks, so\n"
        "# deploy/install/preflight.py --fix-networks gave them these. Keep this file: Docker\n"
        "# Compose reads it beside compose.yaml every time, also after an upgrade.\n" + block, encoding="utf-8")
    print(f"preflight: wrote {OVERRIDES[0]} with free address ranges for {len(spare)} Docker networks")


def main(arguments: list[str] | tuple[str, ...] = ()) -> int:
    if [item for item in arguments if item != "--fix-networks"]:
        fail("usage: preflight.py [--fix-networks]")
    directory = install_dir()
    dotenv = load_dotenv(directory)
    bind = parse_bind(setting(BIND, DEFAULT_BIND, dotenv))
    http_port = parse_port(HTTP, setting(HTTP, DEFAULT_HTTP, dotenv))
    https_port = parse_port(HTTPS, setting(HTTPS, DEFAULT_HTTPS, dotenv))
    # The port in the address staff type. It differs from the host port only when another
    # web server on the way in passes requests to Togavsu.
    public_port = parse_port(PUBLIC_HTTPS, setting(PUBLIC_HTTPS, str(https_port), dotenv))
    domain = setting(DOMAIN, DEFAULT_DOMAIN, dotenv)
    if http_port == https_port:
        fail(
            f"{HTTP} and {HTTPS} are both {http_port}. "
            f"Give HTTP and HTTPS different host ports in .env or the shell. "
            f"Do not edit compose.yaml."
        )
    # Compose resolves the project name, .env and any override file itself.
    rendered = docker("compose", "config", "--format", "json", cwd=directory)
    config = None
    if rendered is not None and rendered.returncode == 0:
        config = json.loads(rendered.stdout)
        check_project(directory, config["name"], bool(setting(PROJECT, "", dotenv)))
    for port, name in ((http_port, HTTP), (https_port, HTTPS)):
        held = publishers(bind, port)
        if config and any(c["project"] == config["name"] and c["service"] == "caddy" for c in held):
            print(f"preflight: this install already answers on port {port}")
        elif held:
            fail(port_conflict(bind, port, name))
        else:
            probe(bind, port, name)
    print(f"bind address: {bind}")
    print(f"HTTP host port: {http_port}")
    print(f"HTTPS host port: {https_port}")
    print(f"public URL: {public_url(domain, public_port)}")
    print("preflight: bind address and host ports are free")
    if config is None:
        reason = rendered.stderr.strip().splitlines()[-1:] if rendered is not None else []
        print("preflight: could not check Docker's networks or other installs. "
              + (f"Docker Compose said: {reason[0]}" if reason else "Start Docker, then run this again."), file=sys.stderr)
        return 0
    check_networks(directory, config, bool(arguments))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
