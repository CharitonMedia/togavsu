#!/usr/bin/env python3
"""Validate installer bind address and host ports, then check they are free.

Reads the same .env names Docker Compose uses. Does not edit compose.yaml or
any other shipped file. Exit 0 when the stack can bind; exit 2 on bad input
or a conflict.
"""
from __future__ import annotations

import errno
import ipaddress
import os
from pathlib import Path
import re
import socket
import sys

BIND = "TOGAVSU_BIND_ADDRESS"
HTTP = "TOGAVSU_HTTP_PORT"
HTTPS = "TOGAVSU_HTTPS_PORT"
PUBLIC_HTTPS = "TOGAVSU_PUBLIC_HTTPS_PORT"
DOMAIN = "TOGAVSU_DOMAIN"
DEFAULT_BIND = "0.0.0.0"
DEFAULT_HTTP = "80"
DEFAULT_HTTPS = "443"
DEFAULT_DOMAIN = "localhost"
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
        f"Port {port} on {address} conflicts with an existing listener on {listener}. "
        f"{name} cannot bind there. Leave the existing listener alone. "
        f"Set {BIND} to a free address, or set {HTTP} or {HTTPS} to a free port, in .env "
        f"or the shell, then run this preflight again. Do not edit compose.yaml."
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
    return (
        f"Port {port} on {address} is in use. "
        f"{name} cannot bind there. Leave the existing listener alone. "
        f"Set {BIND} to a free address, or set {name} to a free port, in .env "
        f"or the shell, then run this preflight again. Do not edit compose.yaml."
    )


def main() -> int:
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
    probe(bind, http_port, HTTP)
    probe(bind, https_port, HTTPS)
    url = public_url(domain, public_port)
    print(f"bind address: {bind}")
    print(f"HTTP host port: {http_port}")
    print(f"HTTPS host port: {https_port}")
    print(f"public URL: {url}")
    print("preflight: bind address and host ports are free")
    return 0


if __name__ == "__main__":
    sys.exit(main())
