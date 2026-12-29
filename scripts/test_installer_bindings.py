"""Installer bind address, host ports, preflight, Compose rendering, and public URLs."""
from io import StringIO
from pathlib import Path
import importlib.util
import os
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
COMPOSE = ROOT / "compose.yaml"
PREFLIGHT = ROOT / "deploy" / "install" / "preflight.py"
CADDYFILE = ROOT / "deploy" / "caddy" / "Caddyfile"
ENTRYPOINT = ROOT / "deploy" / "caddy" / "entrypoint.sh"
INSTALL = ROOT / "docs" / "release" / "INSTALL.md"
SKILL = ROOT / "skills" / "togavsu-setup" / "SKILL.md"
TRUST_PS1 = ROOT / "deploy" / "trust" / "trust-local-certificate.ps1"
TRUST_SH = ROOT / "deploy" / "trust" / "trust-local-certificate.sh"

BIND = "TOGAVSU_BIND_ADDRESS"
HTTP = "TOGAVSU_HTTP_PORT"
HTTPS = "TOGAVSU_HTTPS_PORT"


# These tests are about addresses and ports. test_installer_conflicts.py covers Docker.
NO_DOCKER = "togavsu-tests-run-without-docker"


def setUpModule():
    patcher = patch.dict(os.environ, {"DOCKER": NO_DOCKER})
    patcher.start()
    unittest.addModuleCleanup(patcher.stop)


def free_port():
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        return listener.getsockname()[1]


def occupy(address, port):
    listener = socket.socket()
    listener.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 0)
    listener.bind((address, port))
    listener.listen(1)
    return listener


def occupy_ipv6_dual_stack(port):
    listener = socket.socket(socket.AF_INET6, socket.SOCK_STREAM)
    listener.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 0)
    listener.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 0)
    listener.bind(("::", port))
    listener.listen(1)
    return listener


def address_assigned(address, port):
    probe = socket.socket()
    try:
        probe.bind((address, port))
        return True
    except OSError:
        return False
    finally:
        probe.close()


def windows_docker_from_wsl():
    if os.name == "nt" or not shutil.which("wslpath"):
        return False
    docker = shutil.which("docker") or shutil.which("docker.exe") or ""
    if not docker:
        return False
    resolved = docker
    try:
        resolved = str(Path(docker).resolve())
    except OSError:
        pass
    blob = f"{docker} {resolved}".lower().replace("\\", "/")
    return blob.endswith(".exe") or "docker.exe" in blob or "/mnt/c/" in blob


def run_preflight(env=None, cwd=None, extra=None):
    merged = os.environ.copy()
    for name in (BIND, HTTP, HTTPS, "TOGAVSU_DOMAIN"):
        merged.pop(name, None)
    merged["DOCKER"] = NO_DOCKER
    if env:
        merged.update(env)
    command = [sys.executable, str(PREFLIGHT)]
    if extra:
        command.extend(extra)
    return subprocess.run(
        command,
        cwd=cwd or ROOT,
        env=merged,
        text=True,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
    )


def compose_file_arg():
    path = str(COMPOSE)
    docker = "docker"
    # WSL may invoke the Windows docker.exe, which needs a Windows path.
    if windows_docker_from_wsl():
        converted = subprocess.run(["wslpath", "-w", path], text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        if converted.returncode == 0 and converted.stdout.strip():
            path = converted.stdout.strip()
    return docker, path


def compose_config(env=None):
    merged = os.environ.copy()
    for name in (BIND, HTTP, HTTPS, "TOGAVSU_DOMAIN"):
        merged.pop(name, None)
    if env:
        merged.update(env)
    docker, compose = compose_file_arg()
    values = {
        BIND: "0.0.0.0",
        HTTP: "80",
        HTTPS: "443",
        "TOGAVSU_DOMAIN": "localhost",
    }
    if env:
        values.update(env)
    handle = tempfile.NamedTemporaryFile("w", suffix=".env", delete=False, encoding="utf-8")
    try:
        for key, value in values.items():
            handle.write(f"{key}={value}\n")
        handle.close()
        env_file = handle.name
        if windows_docker_from_wsl() and env_file.startswith("/"):
            converted = subprocess.run(["wslpath", "-w", env_file], text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
            if converted.returncode == 0 and converted.stdout.strip():
                env_file_arg = converted.stdout.strip()
            else:
                env_file_arg = env_file
        else:
            env_file_arg = env_file
        return subprocess.run(
            [docker, "compose", "--env-file", env_file_arg, "-f", compose, "config"],
            cwd=ROOT,
            env=merged,
            text=True,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
        )
    finally:
        handle.close()
        os.unlink(handle.name)


class InstallerBindingTests(unittest.TestCase):
    def test_compose_defaults_keep_wildcard_80_and_443(self):
        text = COMPOSE.read_text(encoding="utf-8")
        self.assertIn("${TOGAVSU_BIND_ADDRESS:-0.0.0.0}:${TOGAVSU_HTTP_PORT:-80}:80", text)
        self.assertIn("${TOGAVSU_BIND_ADDRESS:-0.0.0.0}:${TOGAVSU_HTTPS_PORT:-443}:443", text)
        self.assertNotIn('\n      - "80:80"\n', text)
        self.assertNotIn('\n      - "443:443"\n', text)

    def test_published_docs_name_the_bind_and_port_options(self):
        for path in (INSTALL, SKILL):
            text = path.read_text(encoding="utf-8")
            self.assertIn(BIND, text, path)
            self.assertIn(HTTP, text, path)
            self.assertIn(HTTPS, text, path)
            self.assertIn("preflight", text.lower(), path)
        install = INSTALL.read_text(encoding="utf-8")
        self.assertIn("cosign verify --key deploy/release/cosign.pub --insecure-ignore-tlog=true", install)
        self.assertEqual(install.count("cosign verify --key deploy/release/cosign.pub"), 5)

    def test_caddy_redirect_uses_the_https_host_port_suffix(self):
        caddy = CADDYFILE.read_text(encoding="utf-8")
        entry = ENTRYPOINT.read_text(encoding="utf-8")
        self.assertIn("{$TOGAVSU_HTTPS_SUFFIX}", caddy)
        self.assertIn("redir https://{host}{$TOGAVSU_HTTPS_SUFFIX}{uri} 308", caddy)
        self.assertIn("TOGAVSU_HTTPS_PORT", entry)
        self.assertIn("TOGAVSU_HTTPS_SUFFIX", entry)

    def test_preflight_accepts_defaults_and_prints_the_public_url(self):
        result = run_preflight()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("0.0.0.0", result.stdout)
        self.assertIn("80", result.stdout)
        self.assertIn("443", result.stdout)
        self.assertIn("https://localhost/", result.stdout)

    def test_preflight_accepts_a_nondefault_address_and_port_pair(self):
        http_port = free_port()
        https_port = free_port()
        result = run_preflight({
            BIND: "127.0.0.1",
            HTTP: str(http_port),
            HTTPS: str(https_port),
            "TOGAVSU_DOMAIN": "localhost",
        })
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("127.0.0.1", result.stdout)
        self.assertIn(str(http_port), result.stdout)
        self.assertIn(str(https_port), result.stdout)
        self.assertIn(f"https://localhost:{https_port}/", result.stdout)

    def test_preflight_reads_dotenv_without_editing_shipped_files(self):
        http_port = free_port()
        https_port = free_port()
        with tempfile.TemporaryDirectory() as tmp:
            work = Path(tmp)
            (work / "compose.yaml").write_text(COMPOSE.read_text(encoding="utf-8"), encoding="utf-8")
            (work / ".env").write_text(
                f"{BIND}=127.0.0.1\n{HTTP}={http_port}\n{HTTPS}={https_port}\nTOGAVSU_DOMAIN=localhost\n",
                encoding="utf-8",
            )
            before = COMPOSE.read_bytes()
            result = run_preflight(cwd=work)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn(f"https://localhost:{https_port}/", result.stdout)
            self.assertEqual(COMPOSE.read_bytes(), before)

    def test_preflight_reads_exported_https_port_from_dotenv(self):
        https_port = 18443
        http_port = free_port()
        with tempfile.TemporaryDirectory() as tmp:
            work = Path(tmp)
            (work / "compose.yaml").write_text(COMPOSE.read_text(encoding="utf-8"), encoding="utf-8")
            (work / ".env").write_text(
                f"{BIND}=127.0.0.1\n{HTTP}={http_port}\nexport {HTTPS}={https_port}\nTOGAVSU_DOMAIN=localhost\n",
                encoding="utf-8",
            )
            try:
                held = occupy("127.0.0.1", https_port)
            except OSError as error:
                self.skipTest(f"this host cannot occupy port {https_port}: {error}")
            try:
                blocked = run_preflight(cwd=work)
                self.assertNotEqual(blocked.returncode, 0, blocked.stdout)
                self.assertIn(str(https_port), blocked.stderr)
                self.assertNotIn("Port 443 ", blocked.stderr)
                err = blocked.stderr.lower()
                self.assertTrue("in use" in err or "occupied" in err or "conflict" in err, blocked.stderr)
            finally:
                held.close()
            result = run_preflight(cwd=work)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn(f"HTTPS host port: {https_port}", result.stdout)
            self.assertNotIn("HTTPS host port: 443", result.stdout)
            self.assertIn(f"https://localhost:{https_port}/", result.stdout)

    def test_preflight_rejects_invalid_bind_and_ports(self):
        cases = [
            {BIND: "not-an-address"},
            {HTTP: "0"},
            {HTTPS: "65536"},
            {HTTP: "abc"},
            {HTTP: "8443", HTTPS: "8443"},
            {BIND: "localhost"},
        ]
        self.assertTrue(PREFLIGHT.is_file(), PREFLIGHT)
        for env in cases:
            result = run_preflight(env)
            self.assertNotEqual(result.returncode, 0, env)
            self.assertTrue(result.stderr.strip(), env)
            self.assertRegex(result.stderr.lower(), r"invalid|must|port|address")
            self.assertNotIn("can't open file", result.stderr)

    def test_preflight_reports_an_occupied_port_and_leaves_the_listener_alone(self):
        port = free_port()
        other = free_port()
        held = occupy("127.0.0.1", port)
        try:
            result = run_preflight({
                BIND: "127.0.0.1",
                HTTP: str(other),
                HTTPS: str(port),
            })
            self.assertNotEqual(result.returncode, 0)
            err = result.stderr.lower()
            self.assertIn(str(port), result.stderr)
            self.assertTrue("in use" in err or "occupied" in err or "conflict" in err, result.stderr)
            self.assertIn(HTTPS, result.stderr)
            probe = socket.socket()
            probe.settimeout(1)
            probe.connect(("127.0.0.1", port))
            probe.close()
        finally:
            held.close()

    def test_preflight_allows_a_second_bind_address_when_another_address_holds_the_port(self):
        port = free_port()
        other = free_port()
        held = occupy("127.0.0.1", port)
        try:
            blocked = run_preflight({
                BIND: "0.0.0.0",
                HTTP: str(other),
                HTTPS: str(port),
            })
            self.assertNotEqual(blocked.returncode, 0, blocked.stdout)
            recovered = run_preflight({
                BIND: "127.0.0.2",
                HTTP: str(other),
                HTTPS: str(port),
            })
            if recovered.returncode != 0 and "127.0.0.2" in recovered.stderr:
                self.skipTest("this host cannot bind 127.0.0.2")
            self.assertEqual(recovered.returncode, 0, recovered.stderr)
            probe = socket.socket()
            probe.settimeout(1)
            probe.connect(("127.0.0.1", port))
            probe.close()
        finally:
            held.close()

    def test_compose_config_renders_default_and_nondefault_bindings(self):
        default = compose_config()
        self.assertEqual(default.returncode, 0, default.stderr)
        self.assertRegex(default.stdout, r"published:\s*\"80\"")
        self.assertRegex(default.stdout, r"published:\s*\"443\"")
        http_port = free_port()
        https_port = free_port()
        custom = compose_config({
            BIND: "127.0.0.1",
            HTTP: str(http_port),
            HTTPS: str(https_port),
        })
        self.assertEqual(custom.returncode, 0, custom.stderr)
        self.assertIn("host_ip: 127.0.0.1", custom.stdout)
        self.assertIn(f'published: "{http_port}"', custom.stdout)
        self.assertIn(f'published: "{https_port}"', custom.stdout)
        self.assertIn(f"{HTTPS}: \"{https_port}\"", custom.stdout.replace("'", '"'))

    def test_caddy_http_redirect_includes_nondefault_https_port(self):
        caddy = os.environ.get("CADDY", "caddy")
        if not shutil.which(caddy) and not Path(caddy).is_file():
            self.skipTest("caddy is not available")
        http_port = free_port()
        https_port = free_port()
        text = CADDYFILE.read_text(encoding="utf-8").replace(
            "admin unix//run/caddy-admin/admin.sock",
            f"admin off\n skip_install_trust\n http_port {http_port}\n https_port {https_port}",
        )
        with tempfile.TemporaryDirectory() as tmp:
            config = Path(tmp) / "Caddyfile"
            config.write_text(text, encoding="utf-8")
            env = dict(os.environ, TOGAVSU_DOMAIN="127.0.0.1", TOGAVSU_TLS="internal",
                       TOGAVSU_HTTPS_SUFFIX=f":{https_port}", CORE_UPSTREAM="127.0.0.1:1",
                       XDG_CONFIG_HOME=tmp, XDG_DATA_HOME=tmp)
            proc = subprocess.Popen([caddy, "run", "--config", str(config), "--adapter", "caddyfile"],
                                    env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
            try:
                deadline = time.time() + 15
                while time.time() < deadline:
                    try:
                        with socket.create_connection(("127.0.0.1", http_port), timeout=0.3):
                            break
                    except OSError:
                        time.sleep(0.1)
                else:
                    self.fail("caddy did not start")
                for host in ("127.0.0.1", f"127.0.0.1:{http_port}"):
                    request = f"GET /home HTTP/1.1\r\nHost: {host}\r\nConnection: close\r\n\r\n".encode()
                    with socket.create_connection(("127.0.0.1", http_port), timeout=2) as tcp:
                        tcp.sendall(request)
                        data = b""
                        while True:
                            part = tcp.recv(65536)
                            if not part:
                                break
                            data += part
                    head = data.split(b"\r\n\r\n", 1)[0].decode()
                    self.assertIn("308", head)
                    self.assertIn(f"https://127.0.0.1:{https_port}/home", head)
                    self.assertNotIn(f":{http_port}:{https_port}", head)
            finally:
                proc.terminate()
                proc.wait(timeout=5)
                if proc.stdout:
                    proc.stdout.close()

    def test_setup_link_source_includes_the_https_host_port(self):
        source = (ROOT / "cmd" / "core" / "main.go").read_text(encoding="utf-8")
        bootstrap = (ROOT / "internal" / "bootstrap" / "config.go").read_text(encoding="utf-8")
        self.assertIn("TOGAVSU_HTTPS_PORT", bootstrap)
        self.assertIn("PublicHost", source)
        self.assertIn("PrintSetupLink", source)

    def test_preflight_rejects_an_unassigned_ipv4_bind_address(self):
        http_port = free_port()
        https_port = free_port()
        if address_assigned("192.0.2.123", http_port):
            self.skipTest("this host has 192.0.2.123 assigned")
        result = run_preflight({
            BIND: "192.0.2.123",
            HTTP: str(http_port),
            HTTPS: str(https_port),
        })
        self.assertNotEqual(result.returncode, 0, result.stdout)
        err = result.stderr.lower()
        self.assertIn("192.0.2.123", result.stderr)
        self.assertTrue(
            "not assigned" in err or "cannot assign" in err or "not available" in err,
            result.stderr,
        )

    def test_preflight_detects_ipv6_dual_stack_occupancy_of_the_ipv4_port(self):
        port = free_port()
        other = free_port()
        try:
            held = occupy_ipv6_dual_stack(port)
        except OSError as error:
            self.skipTest(f"this host cannot listen on IPv6 dual-stack: {error}")
        try:
            result = run_preflight({
                BIND: "127.0.0.1",
                HTTP: str(other),
                HTTPS: str(port),
            })
            self.assertNotEqual(result.returncode, 0, result.stdout)
            err = result.stderr.lower()
            self.assertIn(str(port), result.stderr)
            self.assertTrue("in use" in err or "occupied" in err or "conflict" in err, result.stderr)
            probe = socket.socket(socket.AF_INET6, socket.SOCK_STREAM)
            probe.settimeout(1)
            probe.connect(("::1", port))
            probe.close()
        finally:
            held.close()

    def test_preflight_rejects_fullwidth_and_leading_zero_ports(self):
        cases = [
            {HTTP: "１８４４３"},
            {HTTPS: "１８４４３"},
            {HTTP: "0443"},
            {HTTPS: "0443"},
        ]
        for env in cases:
            result = run_preflight(env)
            self.assertNotEqual(result.returncode, 0, env)
            self.assertTrue(result.stderr.strip(), env)
            self.assertRegex(result.stderr.lower(), r"invalid|must|port")

    def test_preflight_rejects_whitespace_padded_and_blank_ports(self):
        cases = [
            {HTTPS: " 18443 "},
            {HTTP: " 18443 "},
            {HTTPS: " "},
            {HTTP: " "},
            {HTTPS: "0443"},
            {HTTP: "0443"},
        ]
        for env in cases:
            result = run_preflight(env)
            self.assertNotEqual(result.returncode, 0, env)
            self.assertTrue(result.stderr.strip(), env)
            self.assertRegex(result.stderr.lower(), r"invalid|must|port")

    def test_preflight_empty_https_port_uses_the_default(self):
        http_port = free_port()
        result = run_preflight({
            BIND: "127.0.0.1",
            HTTP: str(http_port),
            HTTPS: "",
            "TOGAVSU_DOMAIN": "localhost",
        })
        combined = result.stdout + result.stderr
        if result.returncode == 0:
            self.assertIn("HTTPS host port: 443", result.stdout)
        else:
            self.assertIn("443", combined)

    def test_preflight_rejects_permission_denied_bind_on_a_high_port(self):
        spec = importlib.util.spec_from_file_location("togavsu_preflight", PREFLIGHT)
        preflight = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(preflight)
        http_port = free_port()
        https_port = free_port()
        original_bind = socket.socket.bind

        def denied_bind(sock, address):
            port = address[1]
            if port == https_port:
                error = PermissionError(13, "Permission denied")
                error.errno = 13
                error.winerror = 10013
                raise error
            return original_bind(sock, address)

        stderr = StringIO()
        env = {
            BIND: "127.0.0.1",
            HTTP: str(http_port),
            HTTPS: str(https_port),
            "TOGAVSU_DOMAIN": "localhost",
        }
        with patch.dict(os.environ, env, clear=False):
            for name in (BIND, HTTP, HTTPS, "TOGAVSU_DOMAIN"):
                os.environ[name] = env[name]
            with patch.object(preflight.socket.socket, "bind", denied_bind):
                with patch.object(preflight.sys, "stderr", stderr):
                    with self.assertRaises(SystemExit) as raised:
                        preflight.main()
        self.assertNotEqual(raised.exception.code, 0)
        message = stderr.getvalue().lower()
        self.assertIn(str(https_port), stderr.getvalue())
        self.assertTrue(
            "denied" in message or "permission" in message or "reserved" in message or "excluded" in message,
            stderr.getvalue(),
        )
        self.assertTrue("port" in message or "address" in message, stderr.getvalue())

    def test_preflight_empty_exported_port_overrides_dotenv_like_compose(self):
        http_port = free_port()
        with tempfile.TemporaryDirectory() as tmp:
            work = Path(tmp)
            (work / "compose.yaml").write_text(COMPOSE.read_text(encoding="utf-8"), encoding="utf-8")
            (work / ".env").write_text(
                f"{BIND}=127.0.0.1\n{HTTP}={http_port}\n{HTTPS}=18443\nTOGAVSU_DOMAIN=localhost\n",
                encoding="utf-8",
            )
            result = run_preflight({HTTPS: ""}, cwd=work)
            combined = result.stdout + result.stderr
            self.assertNotIn("18443", combined, combined)
            if result.returncode == 0:
                self.assertIn("HTTPS host port: 443", result.stdout)
            else:
                self.assertIn("443", result.stderr)

    def test_compose_empty_exported_https_port_uses_the_default(self):
        rendered = compose_config({HTTPS: ""})
        self.assertEqual(rendered.returncode, 0, rendered.stderr)
        self.assertRegex(rendered.stdout, r"published:\s*\"443\"")
        self.assertNotIn("18443", rendered.stdout)

    def test_caddy_entrypoint_rejects_leading_zero_and_fullwidth_https_ports(self):
        for value in ("0443", "１８４４３", " 18443 ", " "):
            env = os.environ.copy()
            env["TOGAVSU_HTTPS_PORT"] = value
            result = subprocess.run(
                ["sh", str(ENTRYPOINT)],
                cwd=ROOT,
                env=env,
                text=True,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
            )
            self.assertEqual(result.returncode, 2, value + result.stderr)
            self.assertIn("TOGAVSU_HTTPS_PORT", result.stderr)

    def test_compose_paths_skip_wslpath_unless_windows_docker_runs_from_wsl(self):
        source = Path(__file__).read_text(encoding="utf-8")
        self.assertIn("if windows_docker_from_wsl() and env_file.startswith(\"/\")", source)
        self.assertIn("if windows_docker_from_wsl():", source)
        if os.name != "nt" and not shutil.which("wslpath"):
            self.assertFalse(windows_docker_from_wsl())

    def load_preflight(self):
        spec = importlib.util.spec_from_file_location("togavsu_preflight", PREFLIGHT)
        preflight = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(preflight)
        return preflight

    def proc_tcp_table(self, listeners):
        lines = [
            "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode"
        ]
        for index, (address, port) in enumerate(listeners):
            packed = socket.inet_aton(address)
            hex_ip = packed[::-1].hex().upper()
            lines.append(
                f"  {index}: {hex_ip}:{port:04X} 00000000:0000 0A "
                f"00000000:00000000 00:00000000 00000000     0        0 1 1 0000000000000000 100 0 0 10 0"
            )
        return "\n".join(lines) + "\n"

    def proc_tcp6_table(self, listeners):
        lines = [
            "  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode"
        ]
        for index, (address, port) in enumerate(listeners):
            packed = socket.inet_pton(socket.AF_INET6, address)
            words = [
                packed[offset:offset + 4][::-1].hex().upper()
                for offset in range(0, 16, 4)
            ]
            lines.append(
                f"  {index}: {''.join(words)}:{port:04X} "
                f"00000000000000000000000000000000:0000 0A "
                f"00000000:00000000 00:00000000 00000000     0        0 1 1 0000000000000000 100 0 0 10 0"
            )
        return "\n".join(lines) + "\n"

    def run_linux_privileged_preflight(self, env, tcp_text, tcp6_text, deny_ports, unreadable=False):
        preflight = self.load_preflight()
        original_bind = socket.socket.bind
        original_read_text = Path.read_text

        def denied_bind(sock, address):
            port = address[1]
            if port in deny_ports:
                error = PermissionError(13, "Permission denied")
                error.errno = 13
                raise error
            return original_bind(sock, address)

        def fake_read_text(path, *args, **kwargs):
            location = str(path).replace("\\", "/")
            if location.endswith("/proc/net/tcp") or location.endswith("/proc/net/tcp6"):
                if unreadable:
                    raise OSError(13, "Permission denied")
                if location.endswith("/proc/net/tcp6"):
                    return tcp6_text
                return tcp_text
            return original_read_text(path, *args, **kwargs)

        stdout = StringIO()
        stderr = StringIO()
        merged = {
            BIND: "0.0.0.0",
            HTTP: str(free_port()),
            HTTPS: "443",
            "TOGAVSU_DOMAIN": "localhost",
        }
        merged.update(env)
        with patch.dict(os.environ, merged, clear=False):
            for name, value in merged.items():
                os.environ[name] = value
            with patch.object(preflight.socket.socket, "bind", denied_bind):
                with patch.object(preflight.Path, "read_text", fake_read_text):
                    with patch.object(preflight.sys, "stdout", stdout):
                        with patch.object(preflight.sys, "stderr", stderr):
                            try:
                                code = preflight.main()
                            except SystemExit as raised:
                                code = raised.code
        return code, stdout.getvalue(), stderr.getvalue()

    def skip_unless_linux_proc(self):
        if os.name == "nt" or not Path("/proc/net/tcp").is_file():
            self.skipTest("Linux /proc/net/tcp is required")

    def test_linux_eacces_wildcard_conflicts_with_address_specific_listener(self):
        self.skip_unless_linux_proc()
        code, stdout, stderr = self.run_linux_privileged_preflight(
            {BIND: "0.0.0.0", HTTPS: "443"},
            self.proc_tcp_table([("127.0.0.2", 443)]),
            self.proc_tcp6_table([]),
            deny_ports={443},
        )
        self.assertNotEqual(code, 0, stdout)
        self.assertIn("127.0.0.2:443", stderr)
        self.assertIn(BIND, stderr)
        self.assertTrue("in use" in stderr.lower() or "conflict" in stderr.lower(), stderr)

    def test_linux_eacces_specific_bind_ignores_listener_on_another_address(self):
        self.skip_unless_linux_proc()
        code, stdout, stderr = self.run_linux_privileged_preflight(
            {BIND: "127.0.0.1", HTTPS: "443"},
            self.proc_tcp_table([("127.0.0.2", 443)]),
            self.proc_tcp6_table([]),
            deny_ports={443},
        )
        self.assertEqual(code, 0, stderr)
        self.assertIn("127.0.0.1", stdout)

    def test_linux_eacces_wildcard_conflicts_with_ipv6_listeners(self):
        self.skip_unless_linux_proc()
        for listener in ("::", "::ffff:127.0.0.2"):
            code, stdout, stderr = self.run_linux_privileged_preflight(
                {BIND: "0.0.0.0", HTTPS: "443"},
                self.proc_tcp_table([]),
                self.proc_tcp6_table([(listener, 443)]),
                deny_ports={443},
            )
            self.assertNotEqual(code, 0, listener + stdout)
            self.assertTrue("443" in stderr, stderr)
            self.assertTrue("in use" in stderr.lower() or "conflict" in stderr.lower(), stderr)

    def test_linux_eacces_unassigned_bind_address_is_rejected(self):
        self.skip_unless_linux_proc()
        if address_assigned("192.0.2.123", 0):
            self.skipTest("this host has 192.0.2.123 assigned")
        code, stdout, stderr = self.run_linux_privileged_preflight(
            {BIND: "192.0.2.123", HTTP: "80", HTTPS: "443"},
            self.proc_tcp_table([]),
            self.proc_tcp6_table([]),
            deny_ports={80, 443},
        )
        self.assertNotEqual(code, 0, stdout)
        err = stderr.lower()
        self.assertIn("192.0.2.123", stderr)
        self.assertTrue(
            "not assigned" in err or "cannot assign" in err or "not available" in err,
            stderr,
        )

    def test_linux_eacces_fails_closed_when_proc_net_tcp_cannot_be_read(self):
        self.skip_unless_linux_proc()
        code, stdout, stderr = self.run_linux_privileged_preflight(
            {BIND: "0.0.0.0", HTTPS: "443"},
            "",
            "",
            deny_ports={443},
            unreadable=True,
        )
        self.assertNotEqual(code, 0, stdout)
        err = stderr.lower()
        self.assertTrue(
            "sudo" in err or "ss -tln" in err or "1024" in err or "verify" in err,
            stderr,
        )

    def test_trust_scripts_and_docs_use_the_reachable_host_and_http_port(self):
        ps1 = TRUST_PS1.read_text(encoding="utf-8")
        sh = TRUST_SH.read_text(encoding="utf-8")
        install = INSTALL.read_text(encoding="utf-8")
        skill = SKILL.read_text(encoding="utf-8")
        self.assertIn("HttpPort", ps1)
        self.assertRegex(ps1, r"HttpPort\s*=\s*'80'|HttpPort\s*=\s*\"80\"")
        self.assertTrue("HTTP_PORT" in sh or "HttpPort" in sh or "http_port" in sh, sh[:400])
        self.assertIn("togavsu-local-root.crt", ps1)
        self.assertIn("Fingerprint", ps1)
        for text, path in ((install, INSTALL), (skill, SKILL)):
            self.assertIn("TOGAVSU_HTTP_PORT", text, path)
            self.assertRegex(text, r"HttpPort|HTTP host port|HTTP_PORT", path)
            self.assertNotIn("-Address localhost -Fingerprint", text, path)
        self.assertEqual(install.count("cosign verify --key deploy/release/cosign.pub"), 5)
        self.assertIn("Fingerprint", install)
        self.assertIn("Fingerprint", skill)


if __name__ == "__main__":
    unittest.main()
