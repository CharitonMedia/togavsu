"""Check TLS selection, adapt both modes, and exercise IP TLS and log redaction."""
import json
import os
from pathlib import Path
import socket
import ssl
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[1]
API_TEXT = "Togavsu isn't answering right now. Try again in a few seconds."
PAGE_HEADING = "Togavsu isn't answering right now"
PAGE_BODY = ("If an admin started a restore or an update, Togavsu comes back on its own when it's done. "
             "This page tries again every 10 seconds.")


def handlers(value, name):
    """Yield every handler with this name anywhere in an adapted config."""
    if isinstance(value, dict):
        if value.get("handler") == name:
            yield value
        for child in value.values():
            yield from handlers(child, name)
    elif isinstance(value, list):
        for child in value:
            yield from handlers(child, name)


def static_responses(routes, paths=None, headers=None):
    """Flatten error routes into the answers they give: path matcher, headers set, status and body."""
    headers = dict(headers or {})
    found = []
    for route in routes:
        route_paths = paths
        for match in route.get("match", []):
            route_paths = match.get("path", route_paths)
        local = dict(headers)
        for handler in route.get("handle", []):
            if handler["handler"] == "headers":
                for key, values in handler.get("response", {}).get("set", {}).items():
                    local[key] = values[0]
            elif handler["handler"] == "subroute":
                found += static_responses(handler.get("routes", []), route_paths, local)
            elif handler["handler"] == "static_response":
                found.append({"paths": route_paths, "headers": local,
                              "status": int(handler.get("status_code", 200)), "body": handler.get("body", "")})
        if not route.get("match"):
            # A route with no matcher runs for every request, so its headers
            # carry to the routes after it.
            headers = local
    return found


def check_proxy_and_errors(config, secure):
    """The supervisor rewrites exactly one reverse_proxy's single static dial
    (CaddyProxy.post / collectProxyUpstreams). The maintenance answers must
    not add another proxy, and must split HTML from API callers."""
    proxies = list(handlers(config, "reverse_proxy"))
    assert len(proxies) == 1, proxies
    assert [upstream.get("dial") for upstream in proxies[0].get("upstreams", [])] == ["core:8080"], proxies
    errors = secure.get("errors", {}).get("routes", [])
    assert errors, "https site has no handle_errors routes"
    assert "{http.error.status_code} in [502, 503, 504]" in json.dumps(errors), errors
    answers = static_responses(errors)
    assert len(answers) == 3, answers
    frame = next(answer for answer in answers if answer["paths"] == ["/m/*"])
    assert frame["status"] == 204 and not frame["body"], frame
    answers.remove(frame)
    api = next(answer for answer in answers if answer["paths"])
    page = next(answer for answer in answers if not answer["paths"])
    assert sorted(api["paths"]) == ["/api/*", "/mcp*"], api
    for answer in (api, page):
        assert answer["status"] == 503, answer
        assert answer["headers"].get("Retry-After") == "10", answer
        assert answer["headers"].get("Cache-Control") == "no-store", answer
        assert answer["headers"].get("Togavsu-Unavailable") == "1", answer
    assert api["headers"].get("Content-Type") == "application/problem+json", api
    assert json.loads(api["body"]) == {"code": "unavailable", "message": API_TEXT}, api["body"]
    assert page["headers"].get("Content-Type") == "text/html; charset=utf-8", page
    for part in ('<meta http-equiv="refresh" content="10">', f"<h1>{PAGE_HEADING}</h1>", f"<p>{PAGE_BODY}</p>"):
        assert part in page["body"], (part, page["body"])
    assert "http://" not in page["body"] and "https://" not in page["body"], "maintenance page loads an outside asset"


def check_local_root_routes(config, mode):
    """Only internal mode serves the local root. Public mode answers 404 on both
    listeners, even when an install switched from internal keeps the old root."""
    servers = list(config["apps"]["http"]["servers"].values())
    assert len(servers) == 2, [server["listen"] for server in servers]
    for server in servers:
        text = json.dumps(server)
        assert "/togavsu-local-root.crt" in text, (mode, server["listen"])
        files = list(handlers(server, "file_server"))
        if mode == "internal":
            assert len(files) == 1, (server["listen"], files)
            assert "pki/authorities/local" in text, server["listen"]
        else:
            assert not files and "pki/authorities" not in text, (server["listen"], files)
            assert any(str(answer.get("status_code")) == "404" for answer in handlers(server, "static_response")), server["listen"]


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
        env = dict(os.environ, TOGAVSU_DOMAIN=host, TOGAVSU_TLS=override, TOGAVSU_HTTPS_SUFFIX="")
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
        check_proxy_and_errors(config, secure)
        check_local_root_routes(config, expected)
    invalid = subprocess.run(["sh", "-eu", "-c", '. "$1"', "sh", str(ROOT / "deploy/caddy/tls-mode.sh")],
                             env=dict(os.environ, TOGAVSU_TLS="invalid"), capture_output=True)
    assert invalid.returncode == 2
    print("PASS: Caddy internal/public selection, overrides, IP default_sni and setup-code log redaction, one managed upstream, the maintenance answers and the local root only in internal mode (23 adaptations).")
    check_live(caddy)


def free_port():
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        return listener.getsockname()[1]


def fetch(port, request):
    # The test trusts no host CA and explicitly sends no SNI, like an IP browser.
    ctx = ssl._create_unverified_context()
    with socket.create_connection(("127.0.0.1", port)) as tcp:
        with ctx.wrap_socket(tcp, server_hostname=None) as tls:
            tls.sendall(request.encode())
            response = b""
            while part := tls.recv(65536):
                response += part
    head, _, body = response.partition(b"\r\n\r\n")
    lines = head.decode().split("\r\n")
    headers = {}
    for line in lines[1:]:
        key, _, value = line.partition(":")
        headers[key.strip().lower()] = value.strip()
    return lines[0], headers, body


def fetch_plain(port, request):
    """Plain HTTP on the redirect listener, as a staff computer that trusts nothing yet."""
    with socket.create_connection(("127.0.0.1", port)) as tcp:
        tcp.sendall(request.encode())
        response = b""
        while part := tcp.recv(65536):
            response += part
    head, _, body = response.partition(b"\r\n\r\n")
    lines = head.decode().split("\r\n")
    headers = {}
    for line in lines[1:]:
        key, _, value = line.partition(":")
        headers[key.strip().lower()] = value.strip()
    return lines[0], headers, body


def check_local_root(port, http_port, temp):
    """Both listeners hand out the local root, and only the root: never its private key."""
    authority = Path(temp) / "caddy" / "pki" / "authorities" / "local"
    root = (authority / "root.crt").read_bytes()
    assert root.startswith(b"-----BEGIN CERTIFICATE-----"), root[:40]
    assert (authority / "root.key").exists(), "test setup: Caddy wrote no root key to guard"
    request = "GET /togavsu-local-root.crt HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n"
    for name, answer in (("https", fetch(port, request)), ("http", fetch_plain(http_port, request))):
        status, headers, body = answer
        assert status.endswith("200 OK"), (name, status, body)
        assert body == root, (name, body[:80])
        assert headers.get("content-type") == "application/x-x509-ca-cert", (name, headers)
        assert headers.get("content-disposition") == "attachment; filename=togavsu-local-root.crt", (name, headers)
    for path in ("/root.key", "/root.crt", "/togavsu-local-root.crt/../root.key", "/togavsu-local-root.crt%2f..%2froot.key",
                 "/togavsu-local-root.key", "/intermediate.key"):
        req = f"GET {path} HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n"
        for name, (status, _, body) in (("https", fetch(port, req)), ("http", fetch_plain(http_port, req))):
            assert b"PRIVATE KEY" not in body, (name, path, status)
            assert body != root, (name, path, status)
    # Everything else on plain HTTP still redirects to HTTPS.
    status, headers, _ = fetch_plain(http_port, "GET /home HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n")
    assert status.endswith("308 Permanent Redirect") and headers.get("location") == "https://127.0.0.1/home", (status, headers)


def check_live(caddy):
    with tempfile.TemporaryDirectory(prefix="togavsu-edge-") as temp:
        port, http_port = free_port(), free_port()
        # debug makes Caddy write the proxy error it now answers with the
        # maintenance page; that line must still be redacted.
        text = (ROOT / "deploy/caddy/Caddyfile").read_text().replace(
            "admin unix//run/caddy-admin/admin.sock",
            f"admin off\n debug\n skip_install_trust\n http_port {http_port}\n https_port {port}",
        )
        config = Path(temp) / "Caddyfile"
        config.write_text(text)
        env = dict(os.environ, TOGAVSU_DOMAIN="127.0.0.1", TOGAVSU_TLS="internal",
                   TOGAVSU_HTTPS_SUFFIX="", CORE_UPSTREAM="127.0.0.1:1",
                   XDG_CONFIG_HOME=temp, XDG_DATA_HOME=temp)
        proc = subprocess.Popen([caddy, "run", "--config", str(config), "--adapter", "caddyfile"],
                                env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        logs = []
        try:
            for line in proc.stdout:
                logs.append(line)
                if "added certificate to cache" in line and '"127.0.0.1"' in line:
                    break
            else:
                raise RuntimeError("Caddy exited before obtaining local IP certificate: " + "".join(logs))
            status, _, body = fetch(port, "GET /ready HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n")
            assert status.endswith("200 OK") and body == b"ok", (status, body)
            sentinel = "SETUP-QUERY-MUST-NOT-LOG"
            # The core is down (nothing listens on 127.0.0.1:1): staff get the
            # maintenance page, not a bare 502.
            status, headers, body = fetch(port, f"GET /setup?keep=yes&code={sentinel} HTTP/1.1\r\nHost: 127.0.0.1\r\n"
                                                f"Referer: https://127.0.0.1/setup?code={sentinel}\r\nConnection: close\r\n\r\n")
            assert status.endswith("503 Service Unavailable"), (status, body)
            assert headers.get("content-type") == "text/html; charset=utf-8", headers
            assert headers.get("retry-after") == "10" and headers.get("cache-control") == "no-store", headers
            page = body.decode()
            assert f"<h1>{PAGE_HEADING}</h1>" in page and PAGE_BODY in page, page
            assert '<meta http-equiv="refresh" content="10">' in page, page
            status, headers, body = fetch(port, "POST /m/example/save HTTP/1.1\r\nHost: 127.0.0.1\r\n"
                                               "Sec-Fetch-Dest: iframe\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
            assert status.endswith("204 No Content") and not body, (status, body)
            assert headers.get("togavsu-unavailable") == "1", headers
            # API and MCP callers get problem JSON they can read.
            for path in ("/api/v1/restore-notice", "/mcp", "/mcp/sse"):
                status, headers, body = fetch(port, f"GET {path} HTTP/1.1\r\nHost: 127.0.0.1\r\nAccept: application/json\r\nConnection: close\r\n\r\n")
                assert status.endswith("503 Service Unavailable"), (path, status, body)
                assert headers.get("content-type") == "application/problem+json", (path, headers)
                assert headers.get("retry-after") == "10" and headers.get("cache-control") == "no-store", (path, headers)
                assert json.loads(body) == {"code": "unavailable", "message": API_TEXT}, (path, body)
            check_local_root(port, http_port, temp)
            # /api with no slash is a page path, not an API one.
            status, headers, _ = fetch(port, "GET /apiary HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n")
            assert headers.get("content-type") == "text/html; charset=utf-8", headers
        finally:
            proc.terminate()
            tail, _ = proc.communicate()
            logs.append(tail)
        assert sentinel not in "".join(logs), "Setup code leaked into Caddy runtime logs: " + "".join(logs)
        assert "keep=yes" not in "".join(logs), "Setup query string appeared in proxy error log"
        assert '"uri":"/setup"' in "".join(logs), "Proxy error path did not log the setup path"
        print("PASS: IP TLS without SNI serves /ready; a down core gets the maintenance page (HTML) and problem JSON "
              "(/api/, /mcp); proxy error logs omit query strings and Referer; "
              "both listeners serve the local root and never its key.")


if __name__ == "__main__":
    check()
