"""Check TLS selection, adapt both modes, and exercise IP TLS and log redaction."""
import json
import os
from pathlib import Path
import socket
import ssl
import subprocess
import tempfile
import threading
import time

ROOT = Path(__file__).resolve().parents[1]


def check():
    caddy = os.environ.get("CADDY", "caddy")
    cases = {
        "localhost": "internal", "127.0.0.1": "internal", "192.168.1.25": "internal",
        "::1": "internal", "printer": "internal", "firm.local": "internal",
        "firm.lan": "internal", "firm.home": "internal", "firm.internal": "internal",
        "firm.test": "internal", "firm.localhost": "internal", "firm.home.arpa": "internal",
        "firm.invalid": "internal", "firm.example": "internal", "firm.onion": "internal",
        "FIRM.LOCAL.": "internal", "firm.localdomain": "internal",
        "togavsu.yourfirm.com": "public", "legal.example.org": "public",
    }
    # Run the same shell mode selection sourced by the container's entrypoint.
    for host, override, expected in [(host, "auto", mode) for host, mode in cases.items()] + [
        ("legal.example.org", "internal", "internal"),
        ("firm.lan", "public", "public"), ("localhost", "public", "public"), ("127.0.0.1", "public", "public"),
    ]:
        env = dict(os.environ, TOGAVSU_DOMAIN=host, TOGAVSU_TLS=override)
        selected = subprocess.check_output(
            ["sh", "-eu", "-c", '. "$1"; printf "%s" "$TOGAVSU_TLS"', "sh", str(ROOT / "deploy/caddy/tls-mode.sh")],
            env=env, text=True,
        )
        assert selected == expected, (host, override, selected)
        env["TOGAVSU_TLS"] = selected
        with tempfile.TemporaryDirectory() as temp:
            env.update(XDG_DATA_HOME=temp, XDG_CONFIG_HOME=temp)
            result = subprocess.run([caddy, "adapt", "--config", str(ROOT / "deploy/caddy/Caddyfile"), "--adapter", "caddyfile"],
                                    env=env, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=True)
        config = json.loads(result.stdout)
        policies = config["apps"].get("tls", {}).get("automation", {}).get("policies", [])
        internal = any(issuer["module"] == "internal" for policy in policies for issuer in policy.get("issuers", []))
        assert internal == (expected == "internal"), (host, override, policies)
        if expected == "public":
            issuers = policies[0]["issuers"]
            assert issuers == [{"module": "acme"}, {"module": "acme", "ca": "https://acme.zerossl.com/v2/DV90"}], issuers
        assert config["admin"]["listen"] == "unix//run/caddy-admin/admin.sock"
        servers = config["apps"]["http"]["servers"].values()
        secure = next(server for server in servers if ":443" in server["listen"])
        assert all(policy["default_sni"] == host.strip("[]") for policy in secure["tls_connection_policies"]), host
        filters = config["logging"]["logs"]["default"]["encoder"]["fields"]
        assert filters["request>uri"] == {"filter": "regexp", "regexp": r"^/share/f/[^?]*|\?.*"}, filters["request>uri"]
        assert filters["request>headers>Referer"]["filter"] == "delete"
    invalid = subprocess.run(["sh", "-eu", "-c", '. "$1"', "sh", str(ROOT / "deploy/caddy/tls-mode.sh")],
                             env=dict(os.environ, TOGAVSU_TLS="invalid"), capture_output=True)
    assert invalid.returncode == 2
    print("PASS: Caddy internal/public selection, overrides, IP default_sni and setup-code log redaction (23 adaptations).")
    check_live(caddy)


def free_port():
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        return listener.getsockname()[1]


def tls_connect(port, ctx):
    tcp = socket.create_connection(("127.0.0.1", port))
    try:
        return ctx.wrap_socket(tcp, server_hostname=None)
    except BaseException:
        tcp.close()
        raise


def tls_connect_first(proc, port, ctx):
    """Open the first no-SNI connection, waiting while Caddy loads its certificate.

    Caddy logs "certificate obtained successfully" a moment before it serves the
    certificate; a handshake in that gap gets a TLS internal_error alert. Only that
    alert is retried, and only while Caddy is running. Any other TLS error fails at
    once, and so does every later handshake.
    """
    while True:
        try:
            return tls_connect(port, ctx)
        except ssl.SSLError as err:
            if "TLSV1_ALERT_INTERNAL_ERROR" not in str(err) or proc.poll() is not None:
                raise
            time.sleep(0.2)


def check_live(caddy):
    with tempfile.TemporaryDirectory(prefix="togavsu-edge-") as temp:
        port, http_port = free_port(), free_port()
        text = (ROOT / "deploy/caddy/Caddyfile").read_text().replace(
            "admin unix//run/caddy-admin/admin.sock",
            f"admin off\n skip_install_trust\n http_port {http_port}\n https_port {port}",
        )
        config = Path(temp) / "Caddyfile"
        config.write_text(text)
        env = dict(os.environ, TOGAVSU_DOMAIN="127.0.0.1", TOGAVSU_TLS="internal",
                   CORE_UPSTREAM="127.0.0.1:1", XDG_CONFIG_HOME=temp, XDG_DATA_HOME=temp)
        proc = subprocess.Popen([caddy, "run", "--config", str(config), "--adapter", "caddyfile"],
                                env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        logs = []
        drain = None
        try:
            for line in proc.stdout:
                logs.append(line)
                if "certificate obtained successfully" in line:
                    break
            else:
                raise RuntimeError("Caddy exited before obtaining local IP certificate: " + "".join(logs))
            # Keep reading Caddy's log so retried handshakes cannot fill the pipe and stall it.
            drain = threading.Thread(target=lambda: logs.extend(proc.stdout), daemon=True)
            drain.start()
            # The test trusts no host CA and explicitly sends no SNI, like an IP browser.
            ctx = ssl._create_unverified_context()
            with tls_connect_first(proc, port, ctx) as tls:
                tls.sendall(b'GET /ready HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n')
                response = b""
                while part := tls.recv(65536):
                    response += part
                assert b"200 OK" in response and response.endswith(b"ok"), response
            sentinel = "SETUP-QUERY-MUST-NOT-LOG"
            with tls_connect(port, ctx) as tls:
                tls.sendall((f"GET /setup?keep=yes&code={sentinel} HTTP/1.1\r\nHost: 127.0.0.1\r\n"
                             f"Referer: https://127.0.0.1/setup?code={sentinel}\r\nConnection: close\r\n\r\n").encode())
                response = b""
                while part := tls.recv(65536):
                    response += part
                assert b"502 Bad Gateway" in response, response
        finally:
            proc.terminate()
            proc.wait()
            if drain is None:
                logs.append(proc.stdout.read())
            else:
                drain.join()
        assert sentinel not in "".join(logs), "Setup code leaked into Caddy runtime logs: " + "".join(logs)
        assert "keep=yes" not in "".join(logs), "Setup query string appeared in proxy error log"
        assert '"uri":"/setup"' in "".join(logs), "Proxy error path did not log the setup path"
        print("PASS: IP TLS without SNI serves /ready; actual proxy error logs omit query strings and Referer.")


if __name__ == "__main__":
    check()
