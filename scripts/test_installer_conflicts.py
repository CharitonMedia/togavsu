"""What preflight says when something on the computer is in the way: who holds a port, a
second install with the same project name, and Docker networks with no address range left."""
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import unittest

from test_installer_bindings import BIND, COMPOSE, HTTP, HTTPS, INSTALL, ROOT, SKILL, free_port, occupy, run_preflight

NO_RANGE = "Error response from daemon: all predefined address pools have been fully subnetted"

# Stands in for the docker command: answers from state.json and keeps the networks it is
# asked to make, so a test can see that none is left behind.
FAKE_DOCKER = r'''
import ipaddress, json, sys
from pathlib import Path
path = Path(__file__).with_name("state.json")
state = json.loads(path.read_text())
args = sys.argv[1:]
state.setdefault("calls", []).append(args)
code = 0
if args[:2] == ["compose", "config"]:
    print(json.dumps(state["config"]))
elif args[0] == "ps":
    for row in state.get("containers", []):
        print("\t".join(row))
elif args[:2] == ["network", "ls"]:
    print("\n".join(state["networks"]))
elif args[:2] == ["network", "inspect"]:
    print("\n".join(subnet for subnet in state["networks"].values() if subnet))
elif args[:2] == ["network", "create"]:
    subnet = next((item.split("=")[1] for item in args if item.startswith("--subnet=")), None)
    if subnet and any(ipaddress.ip_network(subnet).overlaps(ipaddress.ip_network(other))
                      for other in state["networks"].values() if other):
        print("Error response from daemon: Pool overlaps with other one on this address space", file=sys.stderr)
        code = 1
    elif not subnet and state["pools"] < 1:
        print(state["error"], file=sys.stderr)
        code = 1
    else:
        state["pools"] -= 0 if subnet else 1
        state["networks"][args[-1]] = subnet or ""
elif args[:2] == ["network", "rm"]:
    for name in args[2:]:
        if not state["networks"].pop(name):
            state["pools"] += 1
path.write_text(json.dumps(state))
sys.exit(code)
'''


class ConflictTests(unittest.TestCase):
    def setUp(self):
        self.folder = Path(tempfile.mkdtemp()).resolve()
        self.addCleanup(shutil.rmtree, self.folder)
        self.install = self.folder / "togavsu"
        self.install.mkdir()
        shutil.copy(COMPOSE, self.install / "compose.yaml")
        (self.folder / "fake.py").write_text(FAKE_DOCKER, encoding="utf-8")
        docker = self.folder / "docker"
        docker.write_text(f'#!/bin/sh\nexec "{sys.executable}" "{self.folder / "fake.py"}" "$@"\n', encoding="utf-8")
        docker.chmod(0o755)
        self.docker = str(docker)
        self.http, self.https = free_port(), free_port()
        self.state = {
            "config": {"name": "togavsu", "networks": {
                "default": {"name": "togavsu_default", "ipam": {}},
                "modules": {"name": "togavsu_modules", "ipam": {}, "internal": True},
                "category_model": {"name": "togavsu_decision_private", "ipam": {}, "internal": True}}},
            "networks": {"bridge": "172.17.0.0/16"}, "pools": 9, "error": NO_RANGE, "containers": [],
        }

    def preflight(self, *extra, **env):
        if os.name == "nt":
            self.skipTest("the stand-in docker command is a shell script")
        path = self.folder / "state.json"
        path.write_text(json.dumps(self.state), encoding="utf-8")
        result = run_preflight({"DOCKER": self.docker, BIND: "127.0.0.1", HTTP: str(self.http), HTTPS: str(self.https),
                                **env}, cwd=self.install, extra=list(extra))
        self.after = json.loads(path.read_text(encoding="utf-8"))
        self.assertFalse([name for name in self.after["networks"] if "preflight" in name], "a probe network was left")
        self.assertEqual((self.install / "compose.yaml").read_bytes(), COMPOSE.read_bytes())
        return result

    def test_a_free_computer_passes_and_probes_the_networks_together(self):
        result = self.preflight()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("Docker can create the 3 networks Togavsu needs", result.stdout)
        # Two ranges left are not enough for three networks.
        self.state["pools"] = 2
        self.assertEqual(self.preflight().returncode, 2)

    def test_a_busy_port_names_its_holder_and_offers_settings_that_pass(self):
        self.state["containers"] = [["blog-web-1", "blog", "/srv/blog", "web", f"127.0.0.1:{self.https}->443/tcp"]]
        held = occupy("127.0.0.1", self.https)
        self.addCleanup(held.close)
        result = self.preflight(TOGAVSU_DOMAIN="firm.example.org")
        self.assertEqual(result.returncode, 2, result.stdout)
        self.assertIn(f"Port {self.https} on 127.0.0.1 is in use by the Docker container blog-web-1.", result.stderr)
        self.assertIn("Behind a web server you already run", result.stderr)
        self.assertEqual([call for call in self.after["calls"] if call[0] == "network"], [])
        # Each block it prints is a .env that passes as it stands.
        blocks = re.findall(r"(?:^  \w+=\S+\n)+", result.stderr, re.M)
        self.assertEqual(len(blocks), 2, result.stderr)
        for block, url in zip(blocks, (r"https://firm\.example\.org:\d+/", r"https://firm\.example\.org/")):
            values = dict(line.strip().split("=") for line in block.splitlines())
            again = self.preflight(TOGAVSU_DOMAIN="firm.example.org", **values)
            self.assertEqual(again.returncode, 0, again.stderr)
            self.assertRegex(again.stdout, f"public URL: {url}\n")

    def test_a_port_docker_published_counts_even_when_nothing_listens_on_it(self):
        self.state["containers"] = [["blog-web-1", "blog", "/srv/blog", "web", f"0.0.0.0:{self.http}->80/tcp"]]
        result = self.preflight()
        self.assertEqual(result.returncode, 2, result.stdout)
        self.assertIn("blog-web-1", result.stderr)

    def test_it_does_not_offer_a_port_docker_published(self):
        self.state["containers"] = [["blog-web-1", "blog", "/srv/blog", "web",
                                     f"0.0.0.0:{self.http}->80/tcp, 0.0.0.0:8080->81/tcp, 127.0.0.1:8443->443/tcp"]]
        result = self.preflight()
        self.assertEqual(result.returncode, 2, result.stdout)
        self.assertNotRegex(result.stderr, r"PORT=(8080|8443)\n")

    def test_a_port_on_another_address_is_no_conflict(self):
        self.state["containers"] = [["blog-web-1", "blog", "/srv/blog", "web", f"192.0.2.10:{self.http}->80/tcp"]]
        self.assertEqual(self.preflight().returncode, 0)

    def test_an_install_that_is_already_running_passes(self):
        ports = f"127.0.0.1:{self.http}->80/tcp, 443/udp, 127.0.0.1:{self.https}->443/tcp"
        self.state["containers"] = [["togavsu-caddy-1", "togavsu", str(self.install), "caddy", ports]]
        self.state["networks"].update(togavsu_default="", togavsu_modules="", togavsu_decision_private="")
        self.state["pools"] = 0
        for port in (self.http, self.https):
            held = occupy("127.0.0.1", port)
            self.addCleanup(held.close)
        result = self.preflight()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f"this install already answers on port {self.https}", result.stdout)
        self.assertIn("this install's Docker networks exist", result.stdout)

    def test_a_second_install_must_not_share_the_first_ones_project_name(self):
        self.state["containers"] = [["togavsu-core-1", "togavsu", "/srv/firm-one/togavsu", "core", "8080/tcp"],
                                    ["togavsu-2-core-1", "togavsu-2", "/srv/firm-two/togavsu", "core", "8080/tcp"]]
        result = self.preflight()
        self.assertEqual(result.returncode, 2, result.stdout)
        self.assertIn("/srv/firm-one/togavsu", result.stderr)
        self.assertIn("COMPOSE_PROJECT_NAME=togavsu-3", result.stderr)
        # Naming the project in .env settles it, for a new name and for a moved folder.
        for name in ("togavsu-3", "togavsu"):
            self.state["config"]["name"] = name
            (self.install / ".env").write_text(f"COMPOSE_PROJECT_NAME={name}\n", encoding="utf-8")
            self.assertEqual(self.preflight().returncode, 0, name)

    def test_no_address_range_left_offers_free_ones_and_writes_them_only_when_asked(self):
        self.state["pools"] = 1
        self.state["networks"]["taken"] = "10.89.0.0/23"
        override = self.install / "compose.override.yaml"
        for error in (NO_RANGE, "Error response from daemon: could not find an available, non-overlapping IPv4 address "
                                "pool among the defaults to assign to the network"):
            self.state["error"] = error
            result = self.preflight()
            self.assertEqual(result.returncode, 2, result.stdout)
            self.assertIn("Docker has no free address range for Togavsu's networks", result.stderr)
            self.assertIn("--fix-networks", result.stderr)
            self.assertFalse(override.exists())
        fixed = self.preflight("--fix-networks")
        self.assertEqual(fixed.returncode, 0, fixed.stderr)
        subnets = re.findall(r"subnet: (\S+)", override.read_text(encoding="utf-8"))
        self.assertEqual(len(set(subnets)), 3)
        self.assertNotIn("10.89.0.0/24", subnets)
        self.assertNotIn("10.89.1.0/24", subnets)
        # With the file in place Compose reports the ranges, and preflight passes on them.
        for network, subnet in zip(self.state["config"]["networks"].values(), subnets):
            network["ipam"] = {"config": [{"subnet": subnet}]}
        before = override.read_bytes()
        self.assertEqual(self.preflight("--fix-networks").returncode, 0)
        self.assertEqual(override.read_bytes(), before)
        # A range someone took since: the file is theirs to edit, so it is not rewritten.
        self.state["networks"]["late"] = subnets[1]
        result = self.preflight("--fix-networks")
        self.assertEqual(result.returncode, 2, result.stdout)
        self.assertIn("Put them in compose.override.yaml", result.stderr)
        self.assertEqual(override.read_bytes(), before)

    def test_compose_reads_the_file_it_writes(self):
        if not shutil.which("docker") or subprocess.run(["docker", "compose", "version"], capture_output=True).returncode:
            self.skipTest("docker compose is not available")
        self.state["pools"] = 0
        self.assertEqual(self.preflight("--fix-networks").returncode, 0)
        shown = subprocess.run(["docker", "compose", "config", "--format", "json"], cwd=self.install, text=True,
                               capture_output=True)
        self.assertEqual(shown.returncode, 0, shown.stderr)
        networks = json.loads(shown.stdout)["networks"]
        self.assertEqual(set(networks), {"default", "modules", "category_model"})
        for name, network in networks.items():
            self.assertTrue(network["ipam"]["config"][0]["subnet"].startswith("10."), name)
        self.assertTrue(networks["modules"]["internal"])
        self.assertEqual(networks["category_model"]["driver_opts"]["com.docker.network.bridge.inhibit_ipv4"], "true")

    def test_without_docker_it_says_what_was_not_checked(self):
        result = run_preflight({BIND: "127.0.0.1", HTTP: str(self.http), HTTPS: str(self.https)}, cwd=self.install)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("Start Docker, then run this again.", result.stderr)

    def test_unknown_arguments_are_refused(self):
        self.assertEqual(run_preflight(extra=["--fix-network"]).returncode, 2)

    def test_guide_and_skill_name_the_network_fix_and_the_project_name(self):
        for path in (INSTALL, SKILL):
            text = path.read_text(encoding="utf-8")
            self.assertIn("--fix-networks", text, path)
            self.assertIn("COMPOSE_PROJECT_NAME", text, path)
        self.assertIn("deploy/install/preflight.py", (ROOT / "scripts/release/package-install.sh").read_text(encoding="utf-8"))


if __name__ == "__main__":
    unittest.main()
