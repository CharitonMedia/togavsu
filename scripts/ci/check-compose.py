#!/usr/bin/env python3
"""Static checks for the Compose project. Docker config is extra when present."""
from pathlib import Path
import re
import sys

root = Path(__file__).resolve().parents[2]
text = (root / "compose.yaml").read_text()
required = [
    "name: togavsu",
    "  bootstrap:",
    "  postgres:",
    "  caddy:",
    "  supervisor:",
    "  core:",
    "deploy/postgres/Dockerfile",
    "${TOGAVSU_BIND_ADDRESS:-0.0.0.0}:${TOGAVSU_HTTP_PORT:-80}:80",
    "${TOGAVSU_BIND_ADDRESS:-0.0.0.0}:${TOGAVSU_HTTPS_PORT:-443}:443",
    "TOGAVSU_HTTPS_PORT: ${TOGAVSU_PUBLIC_HTTPS_PORT:-${TOGAVSU_HTTPS_PORT:-443}}",
    "TOGAVSU_TRUSTED_PROXY: ${TOGAVSU_TRUSTED_PROXY:-}",
    "\"-c\", \"max_connections=100\", \"-c\", \"max_prepared_transactions=100\"",
    "    build:\n      context: ./deploy/caddy\n    image: togavsu-caddy:local\n",
    "/var/run/docker.sock",
    "POSTGRES_PASSWORD_FILE",
    "SUPERVISOR_TOKEN_FILE",
    "FIELD_KEY_FILE",
    "deploy/core.Dockerfile",
    "togavsu.role: core",
    "TOGAVSU_PROJECT: ${COMPOSE_PROJECT_NAME:-togavsu}",
    "TOGAVSU_MODULE_NETWORK: ${COMPOSE_PROJECT_NAME:-togavsu}_modules",
    "TOGAVSU_CATEGORY_MODEL_NETWORK: ${COMPOSE_PROJECT_NAME:-togavsu}_decision_private",
    "networks:\n  modules:\n    internal: true",
]
required += [
    '    name: ${COMPOSE_PROJECT_NAME:-togavsu}_decision_private\n    internal: true\n    enable_ipv6: false\n'
    '    driver: bridge\n    driver_opts:\n      com.docker.network.container_iface_prefix: tgvdec\n'
    '      com.docker.network.bridge.inhibit_ipv4: "true"',
    '  laya:\n    profiles: ["laya"]\n',
    "    image: ${TOGAVSU_LAYA_IMAGE:-togavsu-laya:local}\n    user: \"65532:65532\"\n    networks: [category_model]\n",
    "        aliases: [togavsu-core-modules]\n      category_model: {}\n",
]
missing = [item for item in required if item not in text]
if missing:
    print("compose.yaml missing:", ", ".join(missing), file=sys.stderr)
    sys.exit(1)
published = [line.strip() for line in text.splitlines() if "5432:" in line or "8081:" in line]
if published:
    print("postgres or supervisor port published:", published, file=sys.stderr)
    sys.exit(1)


def services(text):
    """Service name -> (environment lines, volume entries), from the two-space layout."""
    out, name, block = {}, None, None
    in_services = False
    for line in text.splitlines():
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        if not line.startswith(" "):
            in_services = line.startswith("services:")
            name = None
            continue
        if not in_services:
            continue
        if line.startswith("  ") and not line.startswith("   "):
            name = line.strip().rstrip(":")
            out[name] = ([], [])
            block = None
        elif line.startswith("    ") and not line.startswith("     "):
            block = line.strip().rstrip(":")
        elif name and block == "environment":
            out[name][0].append(line.strip())
        elif name and block == "volumes" and line.strip().startswith("- "):
            out[name][1].append(line.strip()[2:])
    return out


# PRD section 6, AC-006, AC-024: the serving core never sees the superuser URL. Only
# bootstrap (writes it), migrate (seals the ledgers) and the supervisor (restores) mount
# adminsecrets; the core mounts its own secrets read-only.
svc = services(text)
problems = []
for name, (env, vols) in svc.items():
    if any(v.split(":")[0] == "adminsecrets" for v in vols) and name not in ("bootstrap", "migrate", "supervisor"):
        problems.append(name + " mounts adminsecrets")
    if any("ADMIN_DATABASE_URL" in e for e in env) and name != "supervisor":
        problems.append(name + " is given ADMIN_DATABASE_URL")
core_env, core_vols = svc.get("core", ([], []))
if "appsecrets:/appsecrets:ro" not in core_vols:
    problems.append("core does not mount appsecrets read-only: %s" % core_vols)
for v in core_vols:
    if v.split(":")[0] in ("adminsecrets", "pgsecrets", "pgdata"):
        problems.append("core mounts " + v)
if "adminsecrets:/adminsecrets:ro" not in svc.get("migrate", ([], []))[1]:
    problems.append("migrate does not mount adminsecrets read-only")
sup_env = svc.get("supervisor", ([], []))[0]
# The release key ships in the supervisor image; release signatures are not in the
# public transparency log, so only that lookup is skipped by default.
if "COSIGN_KEY: ${COSIGN_KEY:-/usr/share/togavsu/cosign.pub}" not in sup_env:
    problems.append("supervisor COSIGN_KEY is not the in-image release key")
if "COSIGN_VERIFY_FLAGS: ${COSIGN_VERIFY_FLAGS:---insecure-ignore-tlog=true}" not in sup_env:
    problems.append("supervisor COSIGN_VERIFY_FLAGS does not default to --insecure-ignore-tlog=true")
dockerfile = (root / "Dockerfile").read_text()
if "COPY deploy/release/cosign.pub /usr/share/togavsu/cosign.pub" not in dockerfile:
    problems.append("the supervisor image does not ship deploy/release/cosign.pub")

# Marketplace profile: only under profiles: ["marketplace"], mounts marketsecrets
# read-only and marketdata at /var/lib/togavsu-marketplace, publishes no port.
# Only bootstrap and marketplace mount marketsecrets.
def service_block(text, name):
    needle = "  %s:" % name
    if needle not in text:
        return None
    lines = []
    for line in text.split(needle, 1)[1].splitlines()[1:]:
        if not line.startswith(" ") or (line.startswith("  ") and not line.startswith("   ")):
            break
        lines.append(line)
    return "\n".join(lines)


mkt = service_block(text, "togavsu-marketplace")
if mkt is None:
    problems.append("togavsu-marketplace service is missing")
else:
    if 'profiles: ["marketplace"]' not in mkt:
        problems.append("togavsu-marketplace is not only under the marketplace profile")
    if "marketsecrets:/marketsecrets:ro" not in mkt:
        problems.append("togavsu-marketplace does not mount marketsecrets read-only")
    if "marketdata:/var/lib/togavsu-marketplace" not in mkt:
        problems.append("togavsu-marketplace does not mount marketdata at /var/lib/togavsu-marketplace")
    in_ports = False
    for line in mkt.splitlines():
        stripped = line.strip().rstrip(":")
        if stripped == "ports":
            in_ports = True
            continue
        if in_ports:
            if line.strip().startswith("- "):
                problems.append("togavsu-marketplace publishes a port: " + line.strip())
            elif line.startswith("    ") and not line.startswith("     "):
                in_ports = False
for name, (env, vols) in svc.items():
    if any(v.split(":")[0] == "marketsecrets" for v in vols) and name not in ("bootstrap", "togavsu-marketplace"):
        problems.append(name + " mounts marketsecrets")
scanner = service_block(text, "togavsu-marketplace-scanner")
if scanner is None:
    problems.append("togavsu-marketplace-scanner service is missing")
else:
    for required in ('profiles: ["marketplace"]', 'dockerfile: marketplace/scanner.Dockerfile',
                     'scannersecrets:/scannersecrets:ro', 'scannerdb:/var/lib/clamav',
                     'scannercache:/var/cache/trivy', 'TOKEN_FILE: /scannersecrets/scanner_token',
                     'expose:\n      - "8091"'):
        if required not in scanner:
            problems.append("scanner missing " + required)
    if any(line.strip() == "ports:" for line in scanner.splitlines()):
        problems.append("scanner publishes a port")
    if any(v.split(":")[0] in ("appsecrets", "adminsecrets", "pgsecrets", "pgdata", "marketdata", "marketsecrets", "backupkey")
           for v in svc.get("togavsu-marketplace-scanner", ([], []))[1]):
        problems.append("scanner mounts unrelated secrets or marketplace state")
for name, (_, vols) in svc.items():
    if any(v.split(":")[0] == "scannersecrets" for v in vols) and name not in ("bootstrap", "togavsu-marketplace", "togavsu-marketplace-scanner"):
        problems.append(name + " mounts scannersecrets")
for name in ("togavsu-marketplace", "togavsu-marketplace-scanner"):
    if "scannersecrets:/scannersecrets:ro" not in svc.get(name, ([], []))[1]:
        problems.append(name + " must mount scannersecrets read-only")
# Scanner joins its own internet-capable network, shared only with marketplace.
if "networks: [marketplace_scanner]" not in (scanner or ""):
    problems.append("scanner must join only marketplace_scanner")
if "networks: [default, marketplace_scanner]" not in (mkt or ""):
    problems.append("marketplace must join default and marketplace_scanner")
if "  marketplace_scanner: {}" not in text:
    problems.append("marketplace_scanner network is missing")
for name in svc:
    if name not in ("togavsu-marketplace", "togavsu-marketplace-scanner") and "marketplace_scanner" in (service_block(text, name) or ""):
        problems.append(name + " shares the scanner network")
allowed_scanner_volumes = {"scannersecrets:/scannersecrets:ro", "scannerdb:/var/lib/clamav", "scannercache:/var/cache/trivy"}
if set(svc.get("togavsu-marketplace-scanner", ([], []))[1]) != allowed_scanner_volumes:
    problems.append("scanner must mount only its token and database/cache volumes")
boot_vols = svc.get("bootstrap", ([], []))[1]
if not any(v.split(":")[0] == "marketsecrets" for v in boot_vols):
    problems.append("bootstrap does not mount marketsecrets")
if "pgdata:/pgdata:ro" not in boot_vols:
    problems.append("bootstrap does not mount pgdata read-only")
if "scannersecrets:/scannersecrets" not in boot_vols:
    problems.append("bootstrap does not mount scannersecrets")

# bootstrap, postgres and dbinit all run the Togavsu Postgres image, built from
# deploy/postgres/Dockerfile on a source install. No service names an upstream Postgres image.
postgres_build = "    build:\n      context: .\n      dockerfile: deploy/postgres/Dockerfile\n    image: togavsu-postgres:local"
for name in ("bootstrap", "postgres", "dbinit"):
    if postgres_build not in (service_block(text, name) or ""):
        problems.append(name + " must build and run togavsu-postgres:local from deploy/postgres/Dockerfile")
if text.count("image: togavsu-postgres:local") != 3:
    problems.append("only bootstrap, postgres and dbinit run togavsu-postgres:local")
if re.search(r"^\s*image:\s*postgres:", text, re.M):
    problems.append("a service runs an upstream Postgres image")
postgres_dockerfile = (root / "deploy/postgres/Dockerfile").read_text()
for needle in ("postgresql-17", "resolute-pgdg", 'ENTRYPOINT ["docker-entrypoint.sh"]',
               "PGDATA=/var/lib/postgresql/data", "LICENSE.docker-entrypoint", "rm -f /usr/bin/pebble"):
    if needle not in postgres_dockerfile:
        problems.append("deploy/postgres/Dockerfile is missing " + needle)
if "setpriv" not in (root / "deploy/postgres/docker-entrypoint.sh").read_text():
    problems.append("the Postgres entrypoint does not drop to the postgres user with setpriv")
if "networks: [default, modules]" not in (service_block(text, "postgres") or ""):
    problems.append("postgres must join default and modules networks")
core_networks = "    networks:\n      default: {}\n      modules:\n        aliases: [togavsu-core-modules]"
if core_networks not in (service_block(text, "core") or ""):
    problems.append("core must join default and modules, with its proxy alias only on modules")
if problems:
    print("compose.yaml:", "; ".join(problems), file=sys.stderr)
    sys.exit(1)
print("compose static check passed")
