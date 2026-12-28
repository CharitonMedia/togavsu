"""An install behind a web server the computer already runs: the port in the address staff
type, the certificate mode, and whose client address Caddy believes."""
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
import os
import re
import shutil
import socket
import ssl
import subprocess
import tempfile
import threading
import time
import unittest

from test_installer_bindings import (
    BIND, CADDYFILE, ENTRYPOINT, HTTP, HTTPS, INSTALL, ROOT, SKILL, compose_config, free_port, run_preflight)

PUBLIC = "TOGAVSU_PUBLIC_HTTPS_PORT"
PROXY = "TOGAVSU_TRUSTED_PROXY"
TLS_MODE = ROOT / "deploy" / "caddy" / "tls-mode.sh"


def run_entrypoint(env, route_table=""):
    """Run the shipped entrypoint with a stand-in caddy that prints what it was given."""
    with tempfile.TemporaryDirectory() as tmp:
        work = Path(tmp)
        (work / "route").write_text(route_table, encoding="utf-8")
        (work / "caddy").write_text(
            '#!/bin/sh\necho "ranges=$TOGAVSU_TRUSTED_PROXY_RANGES suffix=$TOGAVSU_HTTPS_SUFFIX tls=$TOGAVSU_TLS"\n',
            encoding="utf-8")
        (work / "caddy").chmod(0o755)
        script = ENTRYPOINT.read_text(encoding="utf-8")
        script = script.replace("/etc/caddy/tls-mode.sh", str(TLS_MODE)).replace("/run/caddy-admin", str(work / "admin"))
        (work / "entrypoint.sh").write_text(script, encoding="utf-8")
        merged = {k: v for k, v in os.environ.items() if not k.startswith("TOGAVSU_")}
        merged.update(env, PATH=f"{work}{os.pathsep}{os.environ['PATH']}", TOGAVSU_ROUTE_TABLE=str(work / "route"))
        return subprocess.run(["sh", str(work / "entrypoint.sh")], env=merged, text=True,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE)


class BehindProxyTests(unittest.TestCase):
    def test_compose_sends_the_public_port_to_the_containers_and_publishes_the_host_port(self):
        rendered = compose_config({BIND: "127.0.0.1", HTTP: "18080", HTTPS: "18443", PUBLIC: "443", PROXY: "host"})
        self.assertEqual(rendered.returncode, 0, rendered.stderr)
        self.assertIn('published: "18443"', rendered.stdout)
        self.assertEqual(re.findall(r'TOGAVSU_HTTPS_PORT: "(\d+)"', rendered.stdout), ["443"] * 3)
        self.assertIn("TOGAVSU_TRUSTED_PROXY: host", rendered.stdout)

    def test_compose_without_a_public_port_uses_the_host_port(self):
        for env, want in (({HTTPS: "18443"}, "18443"), ({HTTPS: "18443", PUBLIC: ""}, "18443"), ({}, "443")):
            rendered = compose_config(env)
            self.assertEqual(rendered.returncode, 0, rendered.stderr)
            self.assertEqual(re.findall(r'TOGAVSU_HTTPS_PORT: "(\d+)"', rendered.stdout), [want] * 3, env)

    def test_preflight_prints_the_address_staff_type(self):
        env = {BIND: "127.0.0.1", HTTP: str(free_port()), HTTPS: str(free_port()), "TOGAVSU_DOMAIN": "firm.example.org"}
        behind = run_preflight(dict(env, **{PUBLIC: "443"}))
        self.assertEqual(behind.returncode, 0, behind.stderr)
        self.assertIn("public URL: https://firm.example.org/\n", behind.stdout)
        for bad in ("0443", "65536", "x"):
            refused = run_preflight(dict(env, **{PUBLIC: bad}))
            self.assertEqual(refused.returncode, 2, refused.stdout)
            self.assertIn(PUBLIC, refused.stderr)

    def test_entrypoint_trusts_only_what_it_is_told_to(self):
        # 172.18.0.1, as /proc/net/route prints it.
        route = ("Iface\tDestination\tGateway\tFlags\n"
                 "eth0\t000012AC\t00000000\t0001\n"
                 "eth0\t00000000\t010012AC\t0003\n")
        for value, want in (("", "127.0.0.1/32"), ("host", "172.18.0.1/32"),
                            ("10.0.0.5 10.1.0.0/16 fd00::/8", "10.0.0.5 10.1.0.0/16 fd00::/8")):
            result = run_entrypoint({PROXY: value, "TOGAVSU_DOMAIN": "firm.example.org"}, route)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn(f"ranges={want} suffix=", result.stdout)
        for value in ("everyone", "10.0.0.5;id", "{env.HOME}", "10.0.0.5\nadmin"):
            result = run_entrypoint({PROXY: value}, route)
            self.assertEqual(result.returncode, 2, value + result.stdout)
            self.assertIn(PROXY, result.stderr)
        self.assertEqual(run_entrypoint({PROXY: "host"}, "Iface\tDestination\tGateway\n").returncode, 2)

    def test_a_public_name_behind_a_proxy_uses_the_local_certificate(self):
        for env, want in (({PROXY: "host"}, "internal"), ({}, "public"),
                          ({PROXY: "host", "TOGAVSU_TLS": "public"}, "public")):
            result = run_entrypoint(dict(env, TOGAVSU_DOMAIN="togavsu.yourfirm.com"),
                                    "Iface\tDestination\tGateway\neth0\t00000000\t010012AC\n")
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn(f"tls={want}\n", result.stdout, env)

    def test_core_gets_the_client_address_only_from_a_trusted_proxy(self):
        caddy = shutil.which(os.environ.get("CADDY", "caddy"))
        if not caddy:
            self.skipTest("caddy is not available")
        seen = []

        class Core(BaseHTTPRequestHandler):
            def do_GET(self):
                seen.append(self.headers.get_all("X-Forwarded-For"))
                self.send_response(204)
                self.end_headers()

            def log_message(self, *args):
                pass

        core = HTTPServer(("127.0.0.1", 0), Core)
        threading.Thread(target=core.serve_forever, daemon=True).start()
        self.addCleanup(core.server_close)
        self.addCleanup(core.shutdown)
        for ranges, sent, want in (
            ("127.0.0.1/32", "203.0.113.9", "203.0.113.9"),
            # The client wrote the first address itself; the proxy added the second.
            ("127.0.0.1/32", "198.51.100.7, 203.0.113.9", "203.0.113.9"),
            ("192.0.2.1/32 192.0.2.2/32", "203.0.113.9", "127.0.0.1"),
        ):
            http_port, https_port = free_port(), free_port()
            with tempfile.TemporaryDirectory() as tmp:
                config = Path(tmp) / "Caddyfile"
                config.write_text(CADDYFILE.read_text(encoding="utf-8").replace(
                    "admin unix//run/caddy-admin/admin.sock",
                    f"admin off\n skip_install_trust\n http_port {http_port}\n https_port {https_port}"), encoding="utf-8")
                env = dict(os.environ, TOGAVSU_DOMAIN="127.0.0.1", TOGAVSU_TLS="internal", TOGAVSU_HTTPS_SUFFIX="",
                           TOGAVSU_TRUSTED_PROXY_RANGES=ranges, CORE_UPSTREAM=f"127.0.0.1:{core.server_port}",
                           XDG_CONFIG_HOME=tmp, XDG_DATA_HOME=tmp)
                proc = subprocess.Popen([caddy, "run", "--config", str(config), "--adapter", "caddyfile"],
                                        env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                try:
                    self.assertIn(" 204 ", self.get(https_port, sent))
                finally:
                    proc.terminate()
                    proc.wait(timeout=10)
            self.assertEqual(seen.pop(), [want], (ranges, sent))

    def get(self, port, forwarded):
        context = ssl.create_default_context()
        context.check_hostname = False
        context.verify_mode = ssl.CERT_NONE
        deadline = time.time() + 20
        while True:
            try:
                with socket.create_connection(("127.0.0.1", port), timeout=2) as tcp:
                    with context.wrap_socket(tcp) as tls:
                        tls.sendall(f"GET / HTTP/1.1\r\nHost: 127.0.0.1\r\nX-Forwarded-For: {forwarded}\r\n"
                                    "Connection: close\r\n\r\n".encode())
                        return tls.recv(4096).decode()
            except OSError:
                if time.time() > deadline:
                    raise
                time.sleep(0.2)

    def test_guide_and_skill_cover_a_web_server_already_on_the_computer(self):
        for path in (INSTALL, SKILL):
            text = path.read_text(encoding="utf-8")
            self.assertIn(PUBLIC, text, path)
            self.assertIn(PROXY, text, path)
        guide = INSTALL.read_text(encoding="utf-8")
        self.assertIn("### Behind a web server you already run", guide)
        self.assertIn("proxy_ssl_server_name on;", guide)


if __name__ == "__main__":
    unittest.main()
