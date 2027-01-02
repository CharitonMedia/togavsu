"""Exercise the release acceptance workflow and signed-release verifier.

The verifier runs in a temporary git repository with synthetic registry and release assets.
"""

import os
from pathlib import Path
import base64
import hashlib
import io
import json
import tarfile
import zipfile
import re
import shutil
import socket
import stat
import subprocess
import sys
import tempfile
import time
import unittest

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
ACCEPTANCE = os.path.join(ROOT, ".github", "workflows", "release-acceptance.yml")
PRODUCT = os.path.join(ROOT, ".github", "workflows", "product-ci.yml")
RELEASE = os.path.join(ROOT, ".github", "workflows", "release.yml")
GIT = ["git", "-c", "user.name=test", "-c", "user.email=test@example.invalid",
       "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"]

def _load(path):
    with open(path, encoding="utf-8") as f:
        return f.read()


class ReleaseAcceptanceWorkflow(unittest.TestCase):
    # The QA image has no YAML parser.

    def setUp(self):
        self.workflow = _load(ACCEPTANCE)
        self.job = self.workflow.splitlines()

    def test_certification_runs_only_after_product_ci_or_manual_tag_selection(self):
        triggers = self.workflow.split("on:\n", 1)[1].split("permissions:", 1)[0]
        self.assertEqual([line.strip() for line in triggers.splitlines() if re.match(r"^  \S", line)],
                         ["workflow_run:", "workflow_dispatch:"])
        self.assertIn("    workflows: [Product CI]", triggers)
        self.assertIn("    types: [completed]", triggers)
        self.assertIn("      release_tag:\n        description: Release tag to verify\n        required: true", triggers)
        self.assertNotIn("  full-acceptance:", _load(PRODUCT))

    def test_certification_checks_out_and_verifies_the_same_tag(self):
        job = self.job
        self.assertIn("    name: Full acceptance", job)
        full = job.index("  full-acceptance:")
        checkout = job.index("      - uses: actions/checkout@11d5960a326750d5838078e36cf38b85af677262", full)
        self.assertIn("          ref: ${{ needs.eligible-tag.outputs.revision }}", job[checkout:checkout + 8])
        self.assertIn("          fetch-depth: 0", job[checkout:checkout + 8])
        self.assertIn("          fetch-tags: true", job[checkout:checkout + 8])
        install = job.index("      - name: Install cosign")
        run = job.index("      - name: Full acceptance (all 52 criteria and every release gate)")
        self.assertLess(checkout, install)
        self.assertLess(install, run)
        self.assertIn("          sudo apt-get install -y postgresql-client-17 jq gh", job[checkout:install])
        self.assertIn('          echo "$COSIGN_SHA256_AMD64  $RUNNER_TEMP/cosign" | sha256sum -c -', job[install:run])
        step = job[run:job.index("          sh scripts/ci/run-tagged-acceptance.sh", run) + 1]
        self.assertIn("          COSIGN_BIN: ${{ runner.temp }}/cosign", step)
        self.assertIn("          GH_TOKEN: ${{ github.token }}", step)
        self.assertIn("          TOGAVSU_RELEASE_TAG: ${{ inputs.release_tag || github.event.workflow_run.head_branch }}", step)
        self.assertIn("          unset TOGAVSU_ACCEPTANCE_IDS", step)
        self.assertNotIn("continue-on-error", "\n".join(step))

    def test_tag_push_rejects_a_checkout_at_a_replacement_commit(self):
        start = self.job.index("      - name: Validate the selected release tag")
        end = self.job.index("  full-acceptance:")
        step = self.job[start:end]
        self.assertIn("          PUSH_SHA: ${{ github.event.workflow_run.head_sha || '' }}", step)
        body = "\n".join(line[10:] for line in step[step.index("        run: |") + 1:])
        with tempfile.TemporaryDirectory() as checkout:
            subprocess.run(GIT + ["init", "-q"], cwd=checkout, check=True)
            subprocess.run(GIT + ["commit", "--allow-empty", "-qm", "pushed"], cwd=checkout, check=True)
            pushed = subprocess.check_output(GIT + ["rev-parse", "HEAD"], cwd=checkout, text=True).strip()
            subprocess.run(GIT + ["commit", "--allow-empty", "-qm", "replacement"], cwd=checkout, check=True)
            subprocess.run(GIT + ["tag", "v1.0.0"], cwd=checkout, check=True)
            proc = subprocess.run(["bash", "-ec", body], cwd=checkout,
                                  env=dict(os.environ, PUSH_SHA=pushed, RELEASE_TAG="v1.0.0"),
                                  capture_output=True, text=True)
            self.assertEqual(proc.returncode, 1)
            self.assertIn("does not match the commit tested by Product CI", proc.stdout)

    def test_trusted_main_validates_tags_before_the_self_hosted_job(self):
        full = self.job.index("  full-acceptance:")
        self.assertIn("    runs-on: ubuntu-latest", self.job[:full])
        self.assertIn("      github.ref == 'refs/heads/main' &&", self.job[:full])
        self.assertIn("        (github.event.workflow_run.event == 'push' &&", self.job[:full])
        self.assertIn("          ref: refs/heads/main", self.job[:full])
        self.assertIn('          python3 scripts/release/integrated_release.py "$revision"', self.job[:full])
        self.assertIn('          git cat-file -e "$revision:scripts/ci/run-tagged-acceptance.sh"', self.job[:full])
        self.assertIn("    needs: eligible-tag", self.job[full:])
        self.assertIn("      - name: Prepared transactions on in Postgres", self.job[full:])

    def test_cosign_pin_matches_the_release_workflow(self):
        release = _load(RELEASE)
        for name in ("COSIGN_VERSION", "COSIGN_SHA256_AMD64"):
            pinned = re.search(r"^  %s: (\S+)$" % name, release, re.M).group(1)
            self.assertIn("          %s: %s" % (name, pinned), self.job)

    def test_only_read_access_and_no_secrets(self):
        self.assertRegex(self.workflow, r"(?m)^permissions:\n  contents: read\n(?=[^ \t])")
        self.assertNotIn("secrets.", self.workflow)


def _exe(path, body):
    with open(path, "w", encoding="utf-8") as f:
        f.write("#!/bin/sh\n" + body)
    os.chmod(path, os.stat(path).st_mode | stat.S_IXUSR)


class SupervisorAcceptanceEngine(unittest.TestCase):
    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.docker = self.directory / "docker"
        self.env = dict(os.environ, DOCKER=str(self.docker), TOGAVSU_RELEASE_ACCEPTANCE="1",
                        PATH=f"{self.directory}:{os.environ['PATH']}")
        self.env.pop("DOCKER_CONTEXT", None)
        self.env.pop("DOCKER_HOST", None)

    def run_script(self, script):
        return subprocess.run(["sh", f"scripts/ci/{script}"], cwd=ROOT, env=self.env,
                              capture_output=True, text=True)

    def test_mounts_the_context_socket_instead_of_the_host_override(self):
        selected = self.directory / "desktop.sock"
        listener = self.enterContext(socket.socket(socket.AF_UNIX))
        listener.bind(str(selected))
        self.env.update(DOCKER_CONTEXT="desktop-linux", DOCKER_HOST="tcp://elsewhere:2376",
                        SELECTED_SOCKET=str(selected))
        _exe(self.docker, """case "$1" in
  context) test "$5" = desktop-linux && printf 'unix://%s\\n' "$SELECTED_SOCKET";;
  info) printf 'desktop-engine\\n';;
  build) :;;
  run) shift; printf '%s\\n' "$@";;
  *) exit 2;;
esac
""")
        proc = self.run_script("test-supervisor-container.sh")
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        args = proc.stdout.splitlines()
        self.assertIn(f"type=bind,source={selected},target=/var/run/docker.sock", args)
        self.assertIn("DOCKER_HOST=unix:///var/run/docker.sock", args)
        self.assertIn("TOGAVSU_TEST_DOCKER_ID=desktop-engine", args)

    def test_rejects_a_nonlocal_socket_before_building(self):
        self.env["DOCKER_HOST"] = "tcp://elsewhere:2376"
        _exe(self.docker, 'echo "unexpected Docker invocation" >&2; exit 2\n')
        proc = self.run_script("test-supervisor-container.sh")
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("requires a reachable local Docker Unix socket", proc.stderr)
        self.assertNotIn("unexpected Docker invocation", proc.stderr)

    def test_rejects_a_different_engine_inside_the_container(self):
        self.env["TOGAVSU_TEST_DOCKER_ID"] = "desktop-engine"
        _exe(self.docker, 'test "$1" = info && printf "another-engine\\n"\n')
        proc = self.run_script("test-supervisor.sh")
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("using a different Docker engine", proc.stderr)

    def test_both_module_checks_refuse_existing_matter_clock_before_mutating_docker(self):
        selected = self.directory / "desktop.sock"
        listener = self.enterContext(socket.socket(socket.AF_UNIX))
        listener.bind(str(selected))
        self.env["DOCKER_HOST"] = f"unix://{selected}"
        _exe(self.docker, """if [ "$*" = 'ps -aq --filter label=togavsu.module=matter-clock' ]; then
  printf 'existing-container\\n'
else
  echo "unexpected Docker invocation" >&2
  exit 2
fi
""")
        for script in ("test-module-container.sh", "test-module-stack.sh"):
            with self.subTest(script=script):
                proc = self.run_script(script)
                self.assertNotEqual(proc.returncode, 0)
                self.assertIn("engine without an existing Matter Clock container", proc.stderr)
                self.assertNotIn("unexpected Docker invocation", proc.stderr)

    def test_both_module_checks_require_the_same_engine_reservation(self):
        selected = self.directory / "desktop.sock"
        listener = self.enterContext(socket.socket(socket.AF_UNIX))
        listener.bind(str(selected))
        self.env["DOCKER_HOST"] = f"unix://{selected}"
        _exe(self.docker, """case "$*" in
  'ps -aq --filter label=togavsu.module=matter-clock') exit 0;;
  'container inspect togavsu-mod-matter-clock') exit 1;;
  'create --name togavsu-release-matter-clock-lock --network none busybox:1.36 true')
    echo "container name already in use" >&2; exit 1;;
  *) echo "unexpected Docker invocation" >&2; exit 2;;
esac
""")
        for script in ("test-module-container.sh", "test-module-stack.sh"):
            with self.subTest(script=script):
                proc = self.run_script(script)
                self.assertNotEqual(proc.returncode, 0)
                self.assertIn("Could not reserve the Docker engine", proc.stderr)
                self.assertNotIn("unexpected Docker invocation", proc.stderr)

    def test_module_stack_checks_the_mounted_socket_before_starting_compose(self):
        selected = self.directory / "desktop.sock"
        listener = self.enterContext(socket.socket(socket.AF_UNIX))
        listener.bind(str(selected))
        self.env["DOCKER_HOST"] = f"unix://{selected}"
        self.env["SELECTED_SOCKET"] = str(selected)
        _exe(self.docker, """case "$*" in
  'ps -aq --filter label=togavsu.module=matter-clock') exit 0;;
  'container inspect togavsu-mod-matter-clock') exit 1;;
  'create --name togavsu-release-matter-clock-lock --network none busybox:1.36 true') echo fixture-id;;
  'info --format {{.ID}}') echo selected-engine;;
  *"source=$SELECTED_SOCKET,target=/var/run/docker.sock,readonly"*) echo other-engine;;
  'rm fixture-id') echo released-reservation >&2;;
  *) echo "unexpected Docker invocation" >&2; exit 2;;
esac
""")
        proc = self.run_script("test-module-stack.sh")
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("The mounted Docker socket does not reach the selected engine", proc.stderr)
        self.assertIn("released-reservation", proc.stderr)
        self.assertNotIn("unexpected Docker invocation", proc.stderr)


class TaggedAcceptanceTools(unittest.TestCase):
    def test_tagged_compose_uses_the_verified_core_image_and_refuses_a_different_running_id(self):
        with tempfile.TemporaryDirectory() as directory:
            docker = Path(directory, "docker")
            _exe(docker, 'case "$1" in image) echo sha256:tagged;; inspect) echo sha256:other;; esac\n')
            env = dict(os.environ, TOGAVSU_EDITOR_BASE_IMAGE="togavsu-core:acceptance-test",
                       TOGAVSU_EDITOR_BASE_IMAGE_ID="sha256:tagged")
            proc = subprocess.run(
                ["sh", "-ec", '. scripts/ci/tagged-core-compose.sh; tagged_core_compose_services "$1"; '
                 'verify_tagged_core_container "$1" running-core', "tagged-core-test", str(docker)],
                cwd=ROOT, env=env, capture_output=True, text=True,
            )
            self.assertEqual(proc.stdout.count("image: togavsu-core:acceptance-test"), 2)
            self.assertEqual(proc.stdout.count("build: !reset null"), 2)
            self.assertEqual(proc.stdout.count("pull_policy: never"), 2)
            self.assertNotEqual(proc.returncode, 0)
            self.assertIn("running Compose core does not match", proc.stderr)

    def test_certification_runs_privileged_supervisor_tests_in_the_test_container(self):
        checks = json.loads(Path(ROOT, "docs/release/acceptance-evidence.json").read_text())["checks"]
        self.assertEqual(checks["supervisor-suite"]["command"], "sh scripts/ci/test-supervisor-container.sh")
        self.assertIn("docker", checks["supervisor-suite"]["needs"])
        self.assertEqual(checks["core-suite"]["command"], "sh scripts/ci/test-core.sh release")

    def test_extracts_fresh_tools_from_tagged_image_id_and_preserves_suite_exit(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            checkout = root / "checkout"
            (checkout / "scripts/ci").mkdir(parents=True)
            (checkout / "deploy").mkdir()
            (checkout / "deploy/core.Dockerfile").write_text("tagged sources\n")
            (checkout / ".gitignore").write_text(".env\nignored-model\n")
            (checkout / "scripts/ci/full-acceptance.sh").write_text(
                'set -eu\n'
                'test -z "${TOGAVSU_ROOT+x}"\n'
                'test "$TOGAVSU_REQUIRE_WORDCRAFT_CLI" = 1\n'
                'test "$TOGAVSU_WORDCRAFT_CLI" = "$TOGAVSU_CORE_TOOLS/wordcraft-cli"\n'
                'test "$TOGAVSU_EDITOR_DIST" = "$TOGAVSU_CORE_TOOLS/editor"\n'
                'test "$(cat "$TOGAVSU_WORDCRAFT_CLI")" = tagged-cli\n'
                'test "$(cat "$TOGAVSU_EDITOR_DIST/index.html")" = tagged-editor\n'
                'test "$DOCKER_DEFAULT_PLATFORM" = linux/amd64\n'
                'test ! -e .env && test ! -e ignored-model\n'
                'case "$TOGAVSU_BACKUP_CORE_IMAGE" in togavsu-core:acceptance-*) ;; *) exit 8;; esac\n'
                'test -z "${TOGAVSU_CORE_IMAGE+x}"\n'
                'test "$TOGAVSU_BACKUP_CORE_IMAGE_ID" = sha256:tagged-image\n'
                'test "$TOGAVSU_EDITOR_BASE_IMAGE" = "$TOGAVSU_BACKUP_CORE_IMAGE"\n'
                'test "$TOGAVSU_EDITOR_BASE_IMAGE_ID" = "$TOGAVSU_BACKUP_CORE_IMAGE_ID"\n'
                'printf "%s\\n" "$TOGAVSU_BACKUP_CORE_IMAGE" >> "$TOGAVSU_FAKE_LOG"\n'
                'test "$(sed -n 1p "$TOGAVSU_TAGGED_IMAGE_RECEIPT")" = v1.0.0\n'
                'test "$(sed -n 2p "$TOGAVSU_TAGGED_IMAGE_RECEIPT")" = "$(git rev-parse HEAD)"\n'
                'test "$(sed -n 3p "$TOGAVSU_TAGGED_IMAGE_RECEIPT")" = sha256:tagged-image\n'
                'exit 7\n'
            )
            subprocess.run(GIT + ["init", "-q"], cwd=checkout, check=True)
            subprocess.run(GIT + ["add", "."], cwd=checkout, check=True)
            subprocess.run(GIT + ["commit", "-qm", "tagged source"], cwd=checkout, check=True)
            subprocess.run(GIT + ["tag", "v1.0.0-alpha.1"], cwd=checkout, check=True)
            helper = "scripts/ci/run-tagged-acceptance.sh"
            shutil.copy(Path(ROOT, helper), checkout / helper)
            subprocess.run(GIT + ["add", helper], cwd=checkout, check=True)
            subprocess.run(GIT + ["commit", "-qm", "certification tooling"], cwd=checkout, check=True)
            subprocess.run(GIT + ["tag", "v1.0.0"], cwd=checkout, check=True)
            (checkout / ".env").write_text("TOGAVSU_TLS=unexpected\n")
            (checkout / "ignored-model").write_text("must not reach the tagged suite")
            revision = subprocess.check_output(GIT + ["rev-parse", "HEAD"], cwd=checkout, text=True).strip()
            fake = root / "docker"
            fake.write_text(r"""#!/usr/bin/env python3
import io
from pathlib import Path
import os
import sys
import tarfile

command, *args = sys.argv[1:]
assert os.environ["DOCKER_DEFAULT_PLATFORM"] == "linux/amd64"
with Path(os.environ["TOGAVSU_FAKE_LOG"]).open("a") as log:
    print(command, *args, file=log)
if command == "build":
    assert args[-1] == "-"
    with tarfile.open(fileobj=io.BytesIO(sys.stdin.buffer.read())) as source:
        assert source.extractfile("deploy/core.Dockerfile").read() == b"tagged sources\n"
    Path(args[args.index("--iidfile") + 1]).write_text("sha256:tagged-image")
elif command == "create":
    assert args == ["sha256:tagged-image"]
    print("test-container")
elif command == "cp":
    target = Path(args[-1])
    if args[0].endswith("/wordcraft-cli"):
        target.write_text("tagged-cli")
        target.chmod(0o755)
    else:
        target.mkdir()
        (target / "index.html").write_text("tagged-editor")
elif command != "rm":
    sys.exit(1)
""", encoding="utf-8")
            fake.chmod(0o755)
            log = root / "docker.log"
            command = ["sh", os.path.join(ROOT, "scripts/ci/run-tagged-acceptance.sh")]
            env = dict(os.environ, DOCKER=str(fake), TOGAVSU_FAKE_LOG=str(log), TOGAVSU_RELEASE_TAG="v1.0.0",
                       TOGAVSU_ROOT="inherited", TOGAVSU_CORE_TOOLS="inherited", TOGAVSU_EDITOR_DIST="inherited",
                       TOGAVSU_WORDCRAFT_CLI="inherited", TOGAVSU_REQUIRE_WORDCRAFT_CLI="0",
                       DOCKER_DEFAULT_PLATFORM="linux/arm64", TOGAVSU_CORE_IMAGE="togavsu-core:stale")
            result = subprocess.run(command, cwd=checkout, env=env, capture_output=True, text=True)
            self.assertEqual(result.returncode, 7, result.stdout + result.stderr)
            self.assertIn(f"org.opencontainers.image.revision={revision}", log.read_text())
            self.assertIn("create sha256:tagged-image", log.read_text())
            backup_tag = next(line for line in log.read_text().splitlines() if line.startswith("togavsu-core:acceptance-"))
            self.assertIn(f"-t {backup_tag}", log.read_text())
            self.assertNotIn("-t togavsu-core:local", log.read_text())
            self.assertIn(f"image rm {backup_tag.replace('togavsu-core:', 'togavsu-core-test:')} {backup_tag}", log.read_text())
            self.assertNotIn("togavsu-core:stale", log.read_text())

            subprocess.run(GIT + ["commit", "--allow-empty", "-qm", "different revision"], cwd=checkout, check=True)
            prior_log = log.read_text()
            result = subprocess.run(command, cwd=checkout, env=env, capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("requires a clean checkout", result.stderr)
            self.assertEqual(log.read_text(), prior_log)

            subprocess.run(GIT + ["checkout", "--detach", "v1.0.0"], cwd=checkout, check=True, capture_output=True)
            git_dir = root / "fake-git-bin"
            git_dir.mkdir()
            _exe(git_dir / "git", 'if [ "$1" = status ]; then exit 128; fi\nexec "$REAL_GIT" "$@"\n')
            result = subprocess.run(command, cwd=checkout, capture_output=True, text=True,
                                    env=dict(env, PATH=f"{git_dir}:{os.environ['PATH']}", REAL_GIT=shutil.which("git")))
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("Cannot establish a clean checkout", result.stderr)
            self.assertEqual(log.read_text(), prior_log)

            old_tag = "v1.0.0-alpha.1"
            subprocess.run(GIT + ["checkout", "--detach", old_tag], cwd=checkout, check=True, capture_output=True)
            result = subprocess.run(command, cwd=checkout, env=dict(env, TOGAVSU_RELEASE_TAG=old_tag),
                                    capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("contains the certification tooling", result.stderr)
            self.assertEqual(log.read_text(), prior_log)


class TaggedEditorImage(unittest.TestCase):
    def test_editor_container_uses_the_validated_tagged_source_image(self):
        with tempfile.TemporaryDirectory() as directory:
            fake = Path(directory, "docker")
            log = Path(directory, "docker.log")
            _exe(str(fake), 'echo "$@" >> "$TEST_DOCKER_LOG"\n'
                 'if [ "$1" = image ]; then echo "$TEST_IMAGE_ID"; fi\n')
            script = str(Path(ROOT, "scripts/release/build-editor-test-image.sh"))
            env = dict(os.environ, DOCKER=str(fake), TEST_DOCKER_LOG=str(log), TEST_IMAGE_ID="sha256:archive",
                       TOGAVSU_EDITOR_BASE_IMAGE="togavsu-core:acceptance-exact",
                       TOGAVSU_EDITOR_BASE_IMAGE_ID="sha256:archive")
            proc = subprocess.run(["sh", script], env=env, capture_output=True, text=True)
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
            self.assertEqual(proc.stdout.strip(), "togavsu-core-test:acceptance-exact")
            self.assertIn("--build-arg CORE_IMAGE=togavsu-core:acceptance-exact", log.read_text())
            log.unlink()
            changed = subprocess.run(["sh", script], env=dict(env, TEST_IMAGE_ID="sha256:replacement"),
                                     capture_output=True, text=True)
            self.assertEqual(changed.returncode, 1)
            self.assertIn("does not match the tagged acceptance build", changed.stderr)
            self.assertNotIn("build -q", log.read_text())


class TaggedBackupImage(unittest.TestCase):
    def test_backup_refuses_a_replaced_image_before_creating_the_compose_project(self):
        with tempfile.TemporaryDirectory() as directory:
            fake = Path(directory, "docker")
            _exe(str(fake), 'test "$1 $2" = "image inspect" || exit 99\necho sha256:different-image\n')
            proc = subprocess.run(
                ["sh", str(Path(ROOT, "scripts/ci/test-backup-e2e.sh"))],
                env=dict(os.environ, DOCKER=str(fake), TOGAVSU_BACKUP_CORE_IMAGE="togavsu-core:acceptance-synthetic",
                         TOGAVSU_BACKUP_CORE_IMAGE_ID="sha256:tagged-image"), capture_output=True, text=True,
            )
            self.assertEqual(proc.returncode, 1, proc.stdout + proc.stderr)
            self.assertIn("does not match the tagged acceptance build", proc.stderr)


    def test_backup_never_builds_a_replacement_or_accepts_a_different_running_image(self):
        with tempfile.TemporaryDirectory() as directory:
            fake = Path(directory, "docker")
            log = Path(directory, "docker.log")
            _exe(str(fake), 'echo "$@" >> "$TEST_DOCKER_LOG"\n'
                 'case "$1" in image) echo sha256:tagged-image;; inspect) echo sha256:running-other;; '
                 'compose) case "$*" in *" ps -q core") echo core-container;; esac;; esac\n')
            proc = subprocess.run(
                ["sh", str(Path(ROOT, "scripts/ci/test-backup-e2e.sh"))],
                env=dict(os.environ, DOCKER=str(fake), TEST_DOCKER_LOG=str(log), KEEP="0",
                         TOGAVSU_BACKUP_CORE_IMAGE="togavsu-core:acceptance-synthetic",
                         TOGAVSU_BACKUP_CORE_IMAGE_ID="sha256:tagged-image"),
                capture_output=True, text=True,
            )
            self.assertEqual(proc.returncode, 1, proc.stdout + proc.stderr)
            self.assertIn("running backup core does not match", proc.stderr)
            self.assertIn(" up -d --no-build ", log.read_text())


class NonDemoHealth(unittest.TestCase):
    def test_health_checks_retry_startup_errors_with_bounded_timeouts(self):
        with tempfile.TemporaryDirectory() as directory:
            curl = Path(directory, "curl")
            docker = Path(directory, "docker")
            _exe(curl, 'test "$*" = "-skf --max-time 5 --retry 20 --retry-delay 1 --retry-max-time 90 --retry-all-errors '
                       'https://localhost/api/v1/health" || exit 2\necho \'{"demo":false}\'\n')
            _exe(docker, 'echo false\n')
            proc = subprocess.run(
                ["sh", str(Path(ROOT, "scripts/release/check-non-demo.sh")), "https://localhost", "synthetic-image"],
                env=dict(os.environ, PATH=f"{directory}:{os.environ['PATH']}", DOCKER=str(docker)),
                capture_output=True, text=True,
            )
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)

    def test_optimized_python_still_refuses_demo_health(self):
        with tempfile.TemporaryDirectory() as directory:
            curl = Path(directory, "curl")
            docker = Path(directory, "docker")
            _exe(str(curl), 'echo \'{"demo":true}\'\n')
            _exe(str(docker), 'echo false\n')
            proc = subprocess.run(
                ["sh", str(Path(ROOT, "scripts/release/check-non-demo.sh")), "https://localhost", "synthetic-image"],
                env=dict(os.environ, PATH=f"{directory}:{os.environ['PATH']}", DOCKER=str(docker), PYTHONOPTIMIZE="1"),
                capture_output=True, text=True,
            )
            self.assertEqual(proc.returncode, 1)
            self.assertIn("release health must report demo false", proc.stderr)


class UpdaterAcceptanceImages(unittest.TestCase):
    RECOMPOSE_DOCKER = """printf '%s\\n' "$*" >> "$TEST_DOCKER_LOG"
state() { if [ -f "$TEST_STATE" ]; then cat "$TEST_STATE"; elif [ "$TEST_SCENARIO" = no_core ]; then echo stopped; else echo serving; fi; }
case "$1" in
  compose)
    shift 3
    case "$1" in
      ps) if [ "$4" = caddy ]; then echo ca00; else echo ca01; fi;;
      stop) :;;
      run) test "$(state)" = stopped;;
      up)
        test "$(state)" = stopped || exit 2
        # Compose can't remove the old network while the old Laya container is on it.
        case "$TEST_SCENARIO" in *laya*) test -f "$TEST_STATE.laya-removed" || exit 3;; esac
        for last; do :; done
        if [ "$last" = postgres ]; then
          touch "$TEST_STATE.postgres"
        else
          case "$TEST_SCENARIO" in up_fails_once*) first=1;; *) first=;; esac
          if [ -n "$first" ] && [ ! -f "$TEST_STATE.up-failed" ]; then
            touch "$TEST_STATE.up-failed"
            exit 4
          fi
          echo replaced > "$TEST_STATE"
        fi;;
      exec)
        # Only the database is up: the old core is stopped and the new one not started.
        test "$(state)" = stopped && test -f "$TEST_STATE.postgres" || exit 2
        case "$*" in
          *pg_prepared_xacts*)
            case "$TEST_SCENARIO" in prepared*) test -f "$TEST_STATE.settled" || echo togavsu;; esac;;
          *datcollversion*)
            case "$TEST_SCENARIO" in stale|rebuild_fails*|prepared)
              for db in 'odd "name' postgres template1 togavsu; do
                grep -Fxqs "$db" "$TEST_STATE.refreshed" || echo "$db"
              done;;
            esac;;
          *'-e PGDATABASE='*)
            db=${4#PGDATABASE=}
            sed "s/^/sql $db: /" >> "$TEST_DOCKER_LOG"
            if [ "$db" = togavsu ]; then
              case "$TEST_SCENARIO" in
                rebuild_fails) exit 3;;
                rebuild_fails_once) if [ ! -f "$TEST_STATE.rebuild-failed" ]; then touch "$TEST_STATE.rebuild-failed"; exit 3; fi;;
              esac
            fi
            echo "$db" >> "$TEST_STATE.refreshed";;
          *) exit 2;;
        esac;;
      *) exit 2;;
    esac;;
  network)
    case "$4" in
      '{{.Id}}') test "$5" = fixture_default && echo dea0;;
      *com.docker.compose.project*) test "$5" = dea0 && echo fixture/default;;
      *Containers*)
        test "$5" = dea0 || exit 2
        case "$(state)" in
          replaced) echo ca01;;
          stopped) echo ca00; if [ "$TEST_SCENARIO" = no_core ]; then echo aaa0; fi;;
          *) echo ca00; echo aaa0; if [ "$TEST_SCENARIO" = two_cores ]; then echo aaa1; fi;;
        esac;;
      *) exit 2;;
    esac;;
  inspect)
    case "$4" in
      ca00) case "$3" in *project*) echo fixture;; esac;;
      aaa0|aaa1) case "$TEST_SCENARIO" in no_core) :;; *) echo core;; esac;;
      ca01) if [ "$3" = '{{.Id}}' ]; then echo ca01; else echo core; fi;;
      # Another firm's Laya that a loose filter matched.
      bbb0) case "$3" in *compose.service*) echo other/laya;; *) exit 2;; esac;;
      1a7a) case "$3" in *compose.service*) echo fixture/laya;; *) echo fixture_category_model;; esac;;
      1a7b) case "$3" in *compose.service*) echo fixture/laya;; *) echo fixture_decision_private;; esac;;
      *) exit 2;;
    esac;;
  ps)
    case "$*" in
      *label=com.docker.compose.project=fixture*label=com.docker.compose.service=laya*) :;;
      *) exit 2;;
    esac
    echo bbb0
    case "$TEST_SCENARIO" in *laya*)
      if [ ! -f "$TEST_STATE.laya-removed" ]; then echo 1a7a; fi
      echo 1a7b;;
    esac;;
  stop)
    case "$2" in
      aaa0) echo stopped > "$TEST_STATE";;
      1a7a) :;;
      *) exit 2;;
    esac;;
  rm) test "$2" = 1a7a && test "$#" = 2 && touch "$TEST_STATE.laya-removed";;
  *) exit 2;;
esac
"""

    def recompose(self, tools, scenario):
        log = tools / f"{scenario}.log"
        result = subprocess.run(
            ["sh", "deploy/upgrade/recompose-core.sh", "-p", "fixture"],
            cwd=ROOT, capture_output=True, text=True,
            env=dict(os.environ, DOCKER=str(tools / "docker"), TEST_DOCKER_LOG=str(log),
                     TEST_STATE=str(tools / f"{scenario}.state"), TEST_SCENARIO=scenario),
        )
        return result, log.read_text().splitlines()

    def test_recompose_stops_only_a_running_member_of_the_exact_project_network(self):
        with tempfile.TemporaryDirectory() as directory:
            tools = Path(directory)
            _exe(tools / "docker", self.RECOMPOSE_DOCKER)
            for scenario in ("active", "two_cores"):
                with self.subTest(scenario=scenario):
                    result, calls = self.recompose(tools, scenario)
                    self.assertTrue(any("dea0" in call for call in calls))
                    # Another firm's container is read, never stopped or removed.
                    self.assertNotIn("stop bbb0", calls)
                    self.assertNotIn("rm bbb0", calls)
                    if scenario == "active":
                        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                        self.assertIn("stop aaa0", calls)
                        self.assertIn("Only the Compose core is running", result.stdout)
                        self.assertFalse([call for call in calls if call.startswith("rm ")])
                    else:
                        self.assertNotEqual(result.returncode, 0)
                        self.assertIn("no changes made", result.stderr)
                        self.assertFalse([call for call in calls if "stop" in call or call.startswith("rm ")])

    def test_recompose_removes_the_first_releases_laya_container_before_the_start(self):
        with tempfile.TemporaryDirectory() as directory:
            tools = Path(directory)
            _exe(tools / "docker", self.RECOMPOSE_DOCKER)
            result, calls = self.recompose(tools, "legacy_laya")
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertIn("Only the Compose core is running", result.stdout)
            self.assertIn("Removed the old Laya container 1a7a", result.stdout)
            up = next(i for i, call in enumerate(calls) if " up " in call)
            self.assertLess(calls.index("stop aaa0"), calls.index("stop 1a7a"))
            self.assertLess(calls.index("stop 1a7a"), calls.index("rm 1a7a"))
            self.assertLess(calls.index("rm 1a7a"), up)
            # A Laya container already on the new network, and another firm's, stay.
            self.assertEqual([call for call in calls if call.startswith("rm ")], ["rm 1a7a"])
            self.assertFalse([call for call in calls if call.startswith("stop ") and call not in ("stop aaa0", "stop 1a7a")])
            # No volume and no network is removed.
            self.assertFalse([call for call in calls if "volume" in call or "-v" in call.split() or "down" in call.split()
                              or call.startswith("network rm")])

    def test_recompose_runs_again_after_stopping_partway(self):
        with tempfile.TemporaryDirectory() as directory:
            tools = Path(directory)
            _exe(tools / "docker", self.RECOMPOSE_DOCKER)
            for scenario in ("up_fails_once", "up_fails_once_with_laya"):
                with self.subTest(scenario=scenario):
                    first, calls = self.recompose(tools, scenario)
                    self.assertNotEqual(first.returncode, 0)
                    self.assertIn("stop aaa0", calls)
                    again, calls = self.recompose(tools, scenario)
                    self.assertEqual(again.returncode, 0, again.stdout + again.stderr)
                    self.assertIn("Continuing the maintenance start", again.stdout)
                    self.assertIn("Only the Compose core is running", again.stdout)
                    # The core stopped once, in the first run.
                    self.assertEqual(calls.count("stop aaa0"), 1)
                    self.assertEqual(sum(1 for call in calls if call.endswith(" up -d --wait --no-build --pull never")), 2)
            # With no core running, a member of the network that is not a core stays up.
            result, calls = self.recompose(tools, "no_core")
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertIn("Continuing the maintenance start", result.stdout)
            self.assertNotIn("stop aaa0", calls)

    FULL_UP = "compose -p fixture up -d --wait --no-build --pull never"
    STALE = ['odd "name', "postgres", "template1", "togavsu"]

    def rebuilds(self, calls):
        return [call for call in calls if "PGDATABASE=" in call]

    def test_recompose_rebuilds_a_stale_database_before_the_core_starts(self):
        with tempfile.TemporaryDirectory() as directory:
            tools = Path(directory)
            _exe(tools / "docker", self.RECOMPOSE_DOCKER)
            result, calls = self.recompose(tools, "stale")
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertIn("Only the Compose core is running", result.stdout)
            database_up = calls.index(self.FULL_UP + " postgres")
            compare = next(i for i, call in enumerate(calls) if "datcollversion" in call)
            core_up = calls.index(self.FULL_UP)
            self.assertLess(calls.index("stop aaa0"), database_up)
            self.assertLess(database_up, compare)
            self.assertIn("datallowconn", calls[compare])
            self.assertIn("pg_database_collation_actual_version(oid)", calls[compare])
            # Every stale database, the two that PostgreSQL makes included, and each once.
            self.assertEqual(self.rebuilds(calls), [
                f"compose -p fixture exec -T -e PGDATABASE={db} postgres psql -U togavsu -q --set ON_ERROR_STOP=1 --set db={db}"
                for db in self.STALE])
            for db in self.STALE:
                with self.subTest(database=db):
                    # psql quotes the name; the script never writes it into the SQL.
                    sql = [i for i, call in enumerate(calls) if call.startswith(f"sql {db}: ")]
                    self.assertEqual([calls[i].split(": ", 1)[1] for i in sql][-2:], [
                        'REINDEX DATABASE :"db";', 'ALTER DATABASE :"db" REFRESH COLLATION VERSION;'])
                    self.assertFalse([calls[i] for i in sql if "timeout" in calls[i] and not calls[i].endswith("_timeout = 0;")])
                    self.assertLess(compare, sql[0])
                    self.assertLess(sql[-1], core_up)
                    self.assertEqual(result.stdout.count(f"Rebuilt the indexes of database {db} "), 1)
            self.assertEqual(result.stdout.count("Rebuilt the indexes"), len(self.STALE))
            # The project options reach every Compose call.
            self.assertFalse([call for call in calls if call.startswith("compose ") and not call.startswith("compose -p fixture ")])

    def test_recompose_rebuilds_nothing_when_the_versions_match(self):
        with tempfile.TemporaryDirectory() as directory:
            tools = Path(directory)
            _exe(tools / "docker", self.RECOMPOSE_DOCKER)
            result, calls = self.recompose(tools, "active")
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertEqual(sum(1 for call in calls if "datcollversion" in call), 1)
            self.assertEqual(self.rebuilds(calls), [])
            self.assertFalse([call for call in calls if "REINDEX" in call or "REFRESH" in call])
            self.assertNotIn("Rebuilt", result.stdout)
            self.assertIn(self.FULL_UP, calls)

    def test_recompose_stops_before_the_core_when_a_rebuild_fails(self):
        with tempfile.TemporaryDirectory() as directory:
            tools = Path(directory)
            _exe(tools / "docker", self.RECOMPOSE_DOCKER)
            result, calls = self.recompose(tools, "rebuild_fails")
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("cannot rebuild the indexes of database togavsu", result.stderr)
            self.assertNotIn(self.FULL_UP, calls)
            self.assertNotIn("Only the Compose core is running", result.stdout)
            self.assertNotIn("database togavsu ", result.stdout)
            self.assertEqual(result.stdout.count("Rebuilt the indexes"), 3)

            # A second run rebuilds only what the first did not finish, then starts the core.
            first, calls = self.recompose(tools, "rebuild_fails_once")
            self.assertNotEqual(first.returncode, 0)
            self.assertNotIn(self.FULL_UP, calls)
            done = len(calls)
            again, calls = self.recompose(tools, "rebuild_fails_once")
            self.assertEqual(again.returncode, 0, again.stdout + again.stderr)
            self.assertEqual([call.split(" postgres ")[0] for call in self.rebuilds(calls[done:])],
                             ["compose -p fixture exec -T -e PGDATABASE=togavsu"])
            self.assertEqual(again.stdout.count("Rebuilt the indexes"), 1)
            self.assertLess(max(i for i, call in enumerate(calls) if call.startswith("sql togavsu: ")), calls.index(self.FULL_UP))
            self.assertEqual(calls.count("stop aaa0"), 1)

    def test_recompose_stops_before_any_rebuild_when_prepared_work_holds_locks(self):
        with tempfile.TemporaryDirectory() as directory:
            tools = Path(directory)
            _exe(tools / "docker", self.RECOMPOSE_DOCKER)
            result, calls = self.recompose(tools, "prepared")
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("unfinished module work is holding locks in: togavsu.", result.stderr)
            self.assertIn("run 'docker start aaa0', wait a minute, then run this script again", result.stderr)
            self.assertIn("Stopped the serving core aaa0", result.stdout)
            # Nothing is rebuilt, not even the databases with no prepared work, and no core starts.
            self.assertEqual(self.rebuilds(calls), [])
            self.assertFalse([call for call in calls if "REINDEX" in call or "REFRESH" in call])
            self.assertNotIn(self.FULL_UP, calls)
            # The script leaves the prepared work and the stopped core to the operator.
            self.assertFalse([call for call in calls if call.startswith("start ") or "PREPARED" in call])

            # Run again with no core running: there is no container ID to give.
            again, calls = self.recompose(tools, "prepared")
            self.assertNotEqual(again.returncode, 0)
            self.assertIn("start the core container the earlier run stopped", again.stderr)
            self.assertNotIn("aaa0", again.stderr)
            self.assertEqual(self.rebuilds(calls), [])
            self.assertNotIn(self.FULL_UP, calls)

            # The operator starts that core, which settles the work, and runs the script again.
            (tools / "prepared.state").unlink()
            (tools / "prepared.state.settled").touch()
            done = len(calls)
            settled, calls = self.recompose(tools, "prepared")
            self.assertEqual(settled.returncode, 0, settled.stdout + settled.stderr)
            self.assertIn("stop aaa0", calls[done:])
            self.assertEqual(settled.stdout.count("Rebuilt the indexes"), len(self.STALE))
            self.assertIn(self.FULL_UP, calls[done:])
            self.assertIn("Only the Compose core is running", settled.stdout)

    def test_recompose_ignores_prepared_work_when_no_database_is_stale(self):
        with tempfile.TemporaryDirectory() as directory:
            tools = Path(directory)
            _exe(tools / "docker", self.RECOMPOSE_DOCKER)
            result, calls = self.recompose(tools, "prepared_not_stale")
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertEqual(self.rebuilds(calls), [])
            self.assertIn(self.FULL_UP, calls)
            self.assertNotIn("unfinished module work", result.stderr)

    def test_each_project_uses_its_own_builds_in_compose_and_cleanup(self):
        with tempfile.TemporaryDirectory() as directory:
            tools = Path(directory)
            _exe(tools / "go", 'exit 0\n')
            _exe(tools / "curl", 'exit 2\n')
            _exe(tools / "cosign", 'case "$1" in generate-key-pair) touch cosign.pub;; esac\n')
            _exe(tools / "docker", """printf '%s\\n' "$*" >> "$TEST_DOCKER_LOG"
case "$1" in
  info | ps | image) :;;
  network) case "$2" in
    create) printf 'fake-%s\n' "$4";;
    rm) :;;
    *) exit 2;;
  esac;;
  build) case "$*" in *' -') cat >> "$TEST_DOCKER_LOG";; esac;;
  run) case "$*" in
    *cosign.pub) cat "$TEST_RELEASE_KEY";;
    *) echo '65532:65532 770';;
  esac;;
  compose)
    if [ "$2" = version ]; then exit 0; fi
    cat "$7" >> "$TEST_DOCKER_LOG"
    case "$*" in *' up -d '*) exit 7;; esac;;
  *) exit 2;;
esac
""")
            for project, other in (("fixtures-one", "fixtures-two"), ("fixtures-two", "fixtures-one")):
                with self.subTest(project=project):
                    log = tools / project
                    result = subprocess.run(
                        ["sh", "tests/update/load.sh"], cwd=ROOT, capture_output=True, text=True,
                        env=dict(os.environ, DOCKER=str(tools / "docker"), TOGAVSU_UPD_PROJECT=project,
                                 TOGAVSU_UPD_KEEP_IMAGES="0", PATH=f"{tools}:{os.environ['PATH']}",
                                 TEST_DOCKER_LOG=str(log), TEST_RELEASE_KEY=str(Path(ROOT, "deploy/release/cosign.pub"))),
                    )
                    self.assertEqual(result.returncode, 7, result.stdout + result.stderr)
                    calls = log.read_text()
                    self.assertIn(f"FROM {project}-core:2.0.0", calls)
                    self.assertIn(f"image: {project}-core:1.0.0", calls)
                    self.assertIn(f"image: {project}-supervisor:local", calls)
                    self.assertIn(f"image rm -f {project}-core:1.0.0", calls)
                    self.assertIn(f"network create --internal {project}_category_model", calls)
                    self.assertIn(f"network rm fake-{project}_category_model", calls)
                    self.assertNotIn(other, calls)


class VerifyRelease(unittest.TestCase):
    """The real verify-release.sh in a throwaway repository with fake cosign and docker."""

    def setUp(self):
        self.tmp = tempfile.mkdtemp()
        self.repo = os.path.join(self.tmp, "repo")
        os.makedirs(os.path.join(self.repo, "scripts", "release"))
        os.makedirs(os.path.join(self.repo, "deploy", "release"))
        for script in ("verify-release.sh", "lib-release.sh", "published-tag-revision.sh", "package-skill.sh",
                       "verify_install_package.py", "verify-public-image.sh", "render-compose.sh", "package-install.sh"):
            shutil.copy(os.path.join(ROOT, "scripts", "release", script),
                        os.path.join(self.repo, "scripts", "release"))
        # Signature-verifier plumbing here runs in a synthetic checkout.
        # Separate tests cover the integration and executable trust checks.
        Path(self.repo, "scripts/release/integrated_release.py").write_text("pass\n")
        Path(self.repo, "scripts/release/pinned_cosign.py").write_text("import sys\nprint(sys.argv[1])\n")
        self.key = os.path.join(self.repo, "deploy", "release", "cosign.pub")
        with open(self.key, "w", encoding="utf-8") as f:
            f.write("-----BEGIN PUBLIC KEY-----\nsynthetic\n-----END PUBLIC KEY-----\n")
        self.module_key = os.path.join(self.repo, "deploy", "release", "module-key.pub")
        with open(self.module_key, "w", encoding="utf-8") as f:
            f.write("synthetic module public key\n")
        module = Path(self.repo, "cmd", "togavsu-module")
        module.mkdir(parents=True)
        (module / "main.go").write_text("package main\n// tagged verifier fixture\n")
        skill = Path(self.repo, "skills", "togavsu-setup")
        skill.mkdir(parents=True)
        (skill / "SKILL.md").write_text("synthetic fixture")
        (skill / "instructions.md").write_text("synthetic instructions")
        compose = Path(ROOT, "compose.yaml").read_text()
        Path(self.repo, "compose.yaml").write_text(compose)
        for mount in re.findall(r"^\s*-\s*(\./[^:\s]+):", compose, re.M):
            mounted = Path(self.repo, mount)
            if not mounted.exists():
                mounted.parent.mkdir(parents=True, exist_ok=True)
                mounted.write_text("synthetic deploy fixture")
        subprocess.run(["git", "init", "-q", self.repo], check=True)
        subprocess.run(GIT + ["-C", self.repo, "add", "-A"], check=True)
        subprocess.run(GIT + ["-C", self.repo, "commit", "-qm", "synthetic"], check=True)
        self.bin = os.path.join(self.tmp, "bin")
        os.makedirs(self.bin)
        _exe(os.path.join(self.bin, "git"), 'if [ "$1" = ls-remote ]; then\n'
             'test "$3" = https://github.com/CharitonMedia/togavsu.git || exit 5\n'
             'test "$GIT_CONFIG_NOSYSTEM" = 1 && test "$GIT_CONFIG_GLOBAL" = /dev/null || exit 5\n'
             'test -z "${GIT_CONFIG_COUNT+x}${GIT_CONFIG_PARAMETERS+x}${GIT_SSL_NO_VERIFY+x}" || exit 5\n'
             'if "$REAL_GIT" rev-parse --is-inside-work-tree >/dev/null 2>&1; then exit 5; fi\n'
             'shift 3; '
             'if [ -n "${TEST_PUBLIC_REVISION:-}" ]; then printf "%s\\t%s\\n" "$TEST_PUBLIC_REVISION" "$1"; exit; fi; '
             'exec "$REAL_GIT" ls-remote --exit-code "$TEST_TAG_REMOTE" "$@"; fi\nexec "$REAL_GIT" "$@"\n')
        curl = Path(self.bin, "curl")
        curl.write_text("""#!/usr/bin/env python3
import json
import os
from pathlib import Path
import sys
from urllib.parse import urlsplit

args = sys.argv[1:]
assert args[0] == "--disable"
url = urlsplit(args[-1])
output = Path(args[args.index("--output") + 1]) if "--output" in args else None
if url.netloc == "github.com":
    if os.environ.get("TEST_PUBLIC_MODULE_FAILURE") == "package":
        sys.exit(22)
    assert "--header" not in args
    owner, repo, _, _, _, package = url.path.strip("/").split("/")
    output.write_bytes(Path(os.environ["TEST_ASSETS"], owner, repo, package).read_bytes())
elif url.netloc == "ghcr.io" and url.path == "/token":
    assert "--header" not in args
    print(json.dumps({"token": "anonymous-fixture"}))
elif url.netloc == "ghcr.io":
    assert "Authorization: Bearer anonymous-fixture" in args
    image = url.path.split("/")[3]
    if image in ("togavsu-core", "togavsu-supervisor", "togavsu-postgres", "togavsu-caddy", "togavsu-laya"):
        if os.environ.get("TEST_PUBLIC_MODULE_FAILURE") == "core":
            sys.exit(22)
        output.write_text(image)
    else:
        output.write_text(image.removeprefix("togavsu-") if os.environ.get("TEST_PUBLIC_MODULE_FAILURE") != "manifest" else "mismatch")
else:
    sys.exit(22)
""")
        curl.chmod(0o755)
        self.log = os.path.join(self.tmp, "cosign.log")
        self.docker_log = os.path.join(self.tmp, "docker.log")
        self.revision = subprocess.check_output(GIT + ["-C", self.repo, "rev-parse", "HEAD"], text=True).strip()
        self.cosign = os.path.join(self.bin, "fake-cosign")
        self.docker = os.path.join(self.bin, "fake-docker")
        self.fake_cosign(0)
        self.fake_docker(self.key)
        self.gh = os.path.join(self.bin, "fake-gh")
        self.module = os.path.join(self.bin, "fake-module")
        self.assets = os.path.join(self.tmp, "assets")
        os.makedirs(self.assets)
        _exe(self.module, 'test "$1" = verify\n')
        self.module_log = os.path.join(self.tmp, "module.log")
        compiled = os.path.join(self.bin, "compiled-module")
        _exe(compiled, 'test "$1" = verify && test "$2" = -pub && test -s "$3" || exit 1\n'
             'echo "$@" >> "$TEST_MODULE_LOG"\n')
        _exe(os.path.join(self.bin, "go"), 'test "$1" = build && test "$2" = -o && '
             'test "$4" = ./cmd/togavsu-module && grep -q "tagged verifier fixture" cmd/togavsu-module/main.go || exit 1\n'
             'cp "$TEST_COMPILED_MODULE" "$3"\n')
        self.compiled_module = compiled
        _exe(self.gh, 'if [ "${TOGAVSU_RELEASE_ACCEPTANCE:-}" = 1 ]; then\n'
             '  test "$GH_HOST" = github.com || exit 1\n'
             '  case "$*" in *"--repo github.com/CharitonMedia/"*) ;; *) exit 1;; esac\nfi\n'
             'if [ "$1" = release ] && [ "$2" = view ]; then printf "%s\\n" "$TEST_RELEASE"; exit; fi\n'
             'test "$1" = release && test "$2" = download || exit 1\n'
             'shift 3\nwhile [ "$#" -gt 0 ]; do\n'
             'case "$1" in --repo) repo=$2;; --pattern) asset=$2;; --dir) dest=$2;; *) exit 1;; esac\nshift 2\ndone\n'
             'cp "$TEST_ASSETS/${repo#github.com/}/$asset" "$dest/$asset"\n')
        self.make_assets()

    def make_assets(self):
        core = os.path.join(self.assets, "CharitonMedia", "togavsu")
        os.makedirs(core)
        self.core_digests = os.path.join(core, "digests.json")
        self.core_refs = {
            name: "ghcr.io/charitonmedia/" + name + "@sha256:" + hashlib.sha256(name.encode()).hexdigest()
            for name in ("togavsu-core", "togavsu-supervisor", "togavsu-postgres", "togavsu-caddy", "togavsu-laya")
        }
        with open(self.core_digests, "w", encoding="utf-8") as f:
            json.dump(dict(tag="v1.0.0", signed=False, transparency_log=False, revision=self.revision, images=[
                dict(name=name, ref=ref, digest=ref.split("@")[1]) for name, ref in self.core_refs.items()
            ]), f)
        self.setup_zip = os.path.join(core, "togavsu-setup-skill.zip")
        subprocess.run(["sh", "scripts/release/package-skill.sh", "HEAD", self.setup_zip], cwd=self.repo, check=True)
        rendered = Path(self.tmp, "compose.yaml")
        rendered.write_bytes(subprocess.check_output(
            ["sh", "scripts/release/render-compose.sh", self.core_digests], cwd=self.repo,
        ))
        self.standalone_compose = Path(core, "compose.yaml")
        shutil.copyfile(rendered, self.standalone_compose)
        self.install_zip = os.path.join(core, "togavsu-install-v1.0.0.zip")
        subprocess.run(
            ["sh", "scripts/release/package-install.sh", self.revision, str(rendered), self.install_zip],
            cwd=self.repo, check=True, stdout=subprocess.DEVNULL,
        )
        rows = []
        self.module_refs = []
        for ident in "documents email client-portal quickbooks lawpay-docuseal intake discovery phone phone-zoom phone-google workflows matter-wiki quick-notes todays-docket mileage-log pdf texting texting-telnyx".split():
            repo = "CharitonMedia/togavsu-" + ident
            image = "ghcr.io/charitonmedia/togavsu-" + ident
            digest = "sha256:" + hashlib.sha256(ident.encode()).hexdigest()
            manifest = (f"id: {ident}\nversion: 1.0.0\ncontainer:\n  image: {image}\n  digest: {digest}\n").encode()
            raw = io.BytesIO()
            with tarfile.open(fileobj=raw, mode="w") as tar:
                member = tarfile.TarInfo("togavsu-module.yaml")
                member.size = len(manifest)
                tar.addfile(member, io.BytesIO(manifest))
            package = ident + ".signed.json"
            body = json.dumps({"listing_id": ident, "version": "1.0.0", "package_base64": base64.b64encode(raw.getvalue()).decode()}).encode()
            folder = os.path.join(self.assets, repo)
            os.makedirs(folder)
            for path in (os.path.join(core, package), os.path.join(folder, package)):
                with open(path, "wb") as f:
                    f.write(body)
            ref = image + "@" + digest
            self.module_refs.append(ref)
            rows.append(dict(id=ident, repo=repo, tag="v1.0.0", version="1.0.0", image=ref, digest=digest, package=package, package_url=f"https://github.com/{repo}/releases/download/v1.0.0/{package}", package_sha256=hashlib.sha256(body).hexdigest()))
        with open(os.path.join(core, "modules.json"), "w", encoding="utf-8") as f:
            json.dump(dict(tag="v1.0.0", modules=rows), f)

    def tearDown(self):
        shutil.rmtree(self.tmp)

    def fake_cosign(self, code):
        _exe(self.cosign, 'if [ "${TOGAVSU_RELEASE_ACCEPTANCE:-}" = 1 ]; then test -z "${COSIGN_REPOSITORY+x}" || exit 2; fi\n'
             'echo "$@" >> "%s"\nexit %d\n' % (self.log, code))

    def fake_docker(self, shipped):
        _exe(self.docker, 'echo "$@" >> "$TEST_DOCKER_LOG"\n'
             'case "$1" in pull) exit 0;; image) echo "$TEST_IMAGE_REVISION";; '
             'run) cat "%s";; *) exit 1;; esac\n' % shipped)

    def tag(self, name="v1.0.0"):
        subprocess.run(GIT + ["-C", self.repo, "tag", name], check=True)

    def run_verify(self, **extra):
        env = {k: v for k, v in os.environ.items() if not k.startswith(("TOGAVSU_RELEASE_", "COSIGN_"))}
        env.update({"COSIGN_BIN": self.cosign, "DOCKER": self.docker, "REGISTRY": "ghcr.io/charitonmedia", "ORG": "CharitonMedia", "GH": self.gh, "TOGAVSU_MODULE_BIN": self.module, "RELEASE_PUBLIC_KEY": self.key, "MODULE_PUBLIC_KEY": self.module_key, "TEST_ASSETS": self.assets})
        for key in ("WORKDIR", "LOCAL_RELEASES_DIR", "TOGAVSU_DRY_RUN_SKIP_SKILL_CHECK"):
            env.pop(key, None)
        env.update(PATH=f"{self.bin}:{os.environ['PATH']}", TEST_COMPILED_MODULE=self.compiled_module,
                   TEST_MODULE_LOG=self.module_log, TEST_IMAGE_REVISION=self.revision, TEST_DOCKER_LOG=self.docker_log,
                   REAL_GIT=shutil.which("git"), TEST_TAG_REMOTE=self.repo,
                   TEST_RELEASE=json.dumps(dict(tagName="v1.0.0", isDraft=False, publishedAt="2026-12-01T00:00:00Z")))
        env.update(extra)
        return subprocess.run(["sh", os.path.join(self.repo, "scripts", "release", "verify-release.sh")],
                              env=env, capture_output=True, text=True)

    def cosign_calls(self):
        if not os.path.exists(self.log):
            return []
        return _load(self.log).splitlines()

    def test_untagged_revision_is_pending_and_never_verifies(self):
        r = self.run_verify()
        self.assertEqual(r.returncode, 3, r.stderr)
        self.assertIn("PENDING signed release", r.stdout)
        self.assertEqual(self.cosign_calls(), [])

    def test_tag_from_git_verifies_all_images_through_cosign_bin(self):
        # What fetch-tags gives the CI checkout: the tag is found from git, not from the env.
        self.tag("v1.0.0")
        r = self.run_verify(TOGAVSU_RELEASE_ACCEPTANCE="1")
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        calls = self.cosign_calls()
        refs = list(self.core_refs.values()) + self.module_refs
        self.assertEqual(len(calls), len(refs))
        for call, ref in zip(calls, refs):
            self.assertRegex(call, r"^verify --key .+/cosign[.]pub --insecure-ignore-tlog=true " + re.escape(ref) + "$")
            self.assertNotIn(self.key, call)
        self.assertIn("release v1.0.0: all 23 images and 18 packages verify", r.stdout)

        docker_calls = _load(self.docker_log)
        for ref in self.core_refs.values():
            self.assertIn("pull --platform linux/amd64 " + ref, docker_calls)
        supervisor = next(line for line in docker_calls.splitlines() if line.startswith("run "))
        self.assertIn(self.core_refs["togavsu-supervisor"], supervisor)
        self.assertNotIn(":v1.0.0", docker_calls)

    def test_acceptance_rejects_a_draft_and_mismatched_digest_revision(self):
        self.tag()
        draft = json.dumps(dict(tagName="v1.0.0", isDraft=True, publishedAt=None))
        r = self.run_verify(TOGAVSU_RELEASE_ACCEPTANCE="1", TEST_RELEASE=draft)
        self.assertEqual(r.returncode, 1)
        self.assertIn("release must be published", r.stderr)
        record = json.loads(_load(self.core_digests))
        record["revision"] = "f" * 40
        with open(self.core_digests, "w", encoding="utf-8") as f:
            json.dump(record, f)
        r = self.run_verify(TOGAVSU_RELEASE_ACCEPTANCE="1")
        self.assertEqual(r.returncode, 1)
        self.assertIn("different source revision", r.stderr)
        self.assertEqual(self.cosign_calls(), [])

    def test_acceptance_uses_tagged_keys_and_records_the_verified_artifacts(self):
        self.tag()
        proof_path = os.path.join(self.tmp, "proof.json")
        r = self.run_verify(TOGAVSU_RELEASE_ACCEPTANCE="1", TOGAVSU_RELEASE_VERIFICATION_RESULT=proof_path,
                            RELEASE_PUBLIC_KEY="/nonexistent/test-cosign.pub", MODULE_PUBLIC_KEY="/nonexistent/test-module.pub",
                            TOGAVSU_MODULE_BIN="/bin/false")
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertNotIn("test-cosign.pub", _load(self.log))
        module_checks = _load(self.module_log).splitlines()
        self.assertEqual(len(module_checks), 18)
        self.assertTrue(all(line.startswith("verify -pub ") and "test-module.pub" not in line for line in module_checks))
        proof = json.loads(_load(proof_path))
        self.assertEqual(proof["tested_revision"], self.revision)
        self.assertEqual(proof["release_tag"], "v1.0.0")
        self.assertFalse(proof["published_release"]["isDraft"])
        self.assertEqual(proof["verified_image_digests"], {name: ref.split("@")[1] for name, ref in self.core_refs.items()})
        self.assertRegex(proof["install_zip_sha256"], r"^[0-9a-f]{64}$")
        self.assertEqual(proof["setup_skill_sha256"], hashlib.sha256(Path(self.setup_zip).read_bytes()).hexdigest())
        modules_path = Path(self.assets, "CharitonMedia", "togavsu", "modules.json")
        self.assertEqual(proof["module_index_sha256"], hashlib.sha256(modules_path.read_bytes()).hexdigest())

    def test_certification_ignores_inherited_release_and_signature_repositories(self):
        self.tag()
        r = self.run_verify(TOGAVSU_RELEASE_ACCEPTANCE="1", ORG="inherited-org",
                            REGISTRY="registry.invalid/test", TOGAVSU_RELEASE_REGISTRY="registry.invalid/other",
                            COSIGN_REPOSITORY="registry.invalid/signature-test", GH_HOST="github.example.invalid")
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertEqual(len(self.cosign_calls()), 23)
        self.assertTrue(all("ghcr.io/charitonmedia/" in call for call in self.cosign_calls()))

    def test_certification_ignores_git_tag_url_rewrites(self):
        self.tag()
        r = self.run_verify(TOGAVSU_RELEASE_ACCEPTANCE="1", TMPDIR=self.repo,
                            GIT_CONFIG_COUNT="1", GIT_CONFIG_KEY_0="url.file:///stale-mirror.insteadOf",
                            GIT_CONFIG_VALUE_0="https://github.com/CharitonMedia/togavsu.git", GIT_SSL_NO_VERIFY="true")
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_acceptance_rejects_dry_run_settings(self):
        self.tag()
        result = self.run_verify(TOGAVSU_RELEASE_ACCEPTANCE="1", TOGAVSU_DRY_RUN_SKIP_SKILL_CHECK="1",
                                 LOCAL_RELEASES_DIR=self.assets)
        self.assertEqual(result.returncode, 1)
        self.assertIn("does not allow local dry-run settings", result.stderr)
        self.assertEqual(self.cosign_calls(), [])

    def test_acceptance_rejects_an_installer_with_a_replaced_release_key(self):
        self.tag()
        with zipfile.ZipFile(self.install_zip) as original:
            entries = [(info, original.read(info)) for info in original.infolist()]
        with zipfile.ZipFile(self.install_zip, "w") as archive:
            for info, data in entries:
                if info.filename == "togavsu/deploy/release/cosign.pub":
                    data = b"wrong public key"
                archive.writestr(info, data)
        proc = self.run_verify(TOGAVSU_RELEASE_ACCEPTANCE="1")
        self.assertEqual(proc.returncode, 1)
        self.assertIn("installer does not match the tagged Compose and deploy files", proc.stderr)
        self.assertEqual(self.cosign_calls(), [])

    def test_acceptance_rejects_an_altered_setup_skill_with_a_readable_skill_file(self):
        self.tag()
        with zipfile.ZipFile(self.setup_zip, "w") as archive:
            archive.writestr("togavsu-setup/SKILL.md", "synthetic fixture")
            archive.writestr("togavsu-setup/instructions.md", "altered instructions")
        r = self.run_verify(TOGAVSU_RELEASE_ACCEPTANCE="1")
        self.assertEqual(r.returncode, 1)
        self.assertIn("published setup skill differs", r.stderr)
        self.assertEqual(self.cosign_calls(), [])

    def test_acceptance_refuses_inherited_cosign_flags(self):
        self.tag()
        r = self.run_verify(TOGAVSU_RELEASE_ACCEPTANCE="1", COSIGN_REGISTRY_FLAGS="--check-claims=false")
        self.assertEqual(r.returncode, 1)
        self.assertIn("does not allow Cosign flag overrides", r.stderr)
        self.assertEqual(self.cosign_calls(), [])

    def test_acceptance_rejects_a_signed_image_from_another_revision(self):
        self.tag()
        r = self.run_verify(TOGAVSU_RELEASE_ACCEPTANCE="1", TEST_IMAGE_REVISION="f" * 40)
        self.assertEqual(r.returncode, 1)
        self.assertIn("signed image togavsu-core does not record the tested revision", r.stderr)
        self.assertFalse(any(line.startswith("run ") for line in _load(self.docker_log).splitlines()))

    def test_acceptance_refuses_a_moved_public_tag_even_when_the_local_tag_matches(self):
        self.tag()
        r = self.run_verify(TOGAVSU_RELEASE_ACCEPTANCE="1", TEST_PUBLIC_REVISION="f" * 40)
        self.assertEqual(r.returncode, 1)
        self.assertIn("public GitHub tag does not match", r.stderr)
        self.assertEqual(self.cosign_calls(), [])

    def test_acceptance_refuses_tag_from_another_revision(self):
        self.tag()
        subprocess.run(GIT + ["-C", self.repo, "commit", "--allow-empty", "-qm", "different revision"], check=True)
        r = self.run_verify(TOGAVSU_RELEASE_TAG="v1.0.0", TOGAVSU_RELEASE_ACCEPTANCE="1")
        self.assertEqual(r.returncode, 1, r.stdout + r.stderr)
        self.assertIn("release tag does not match tested revision", r.stderr)
        self.assertEqual(self.cosign_calls(), [])

    def test_an_unsigned_image_fails(self):
        self.tag()
        self.fake_cosign(1)
        r = self.run_verify()
        self.assertNotEqual(r.returncode, 0)
        self.assertNotEqual(r.returncode, 3)
        self.assertNotIn("all 23 images and 18 packages verify", r.stdout)
        self.assertEqual(len(self.cosign_calls()), 1)
        self.assertTrue(self.cosign_calls()[0].endswith(self.core_refs["togavsu-core"]))

    def test_signing_machine_refuses_an_explicit_tag_at_a_different_commit(self):
        self.tag()
        subprocess.run(GIT + ["-C", self.repo, "commit", "--allow-empty", "-qm", "move HEAD"], check=True)
        proc = self.run_verify(TOGAVSU_RELEASE_TAG="v1.0.0")
        self.assertEqual(proc.returncode, 1, proc.stdout + proc.stderr)
        self.assertIn("release tag does not match tested revision", proc.stderr)
        self.assertEqual(self.cosign_calls(), [])

    def test_signing_machine_refuses_when_the_public_tag_has_moved(self):
        self.tag()
        proc = self.run_verify(TOGAVSU_RELEASE_TAG="v1.0.0", TEST_PUBLIC_REVISION="f" * 40)
        self.assertEqual(proc.returncode, 1, proc.stdout + proc.stderr)
        self.assertIn("public GitHub tag does not match", proc.stderr)
        self.assertEqual(self.cosign_calls(), [])

    def test_valid_installer_cannot_hide_a_mismatched_standalone_compose_asset(self):
        self.tag()
        self.standalone_compose.write_text(self.standalone_compose.read_text() + "# altered asset\n")
        for certification in ("0", "1"):
            with self.subTest(certification=certification):
                proc = self.run_verify(TOGAVSU_RELEASE_ACCEPTANCE=certification)
                self.assertEqual(proc.returncode, 1, proc.stdout + proc.stderr)
                self.assertIn("standalone Compose asset does not match", proc.stderr)
                self.assertEqual(self.cosign_calls(), [])

    def test_certification_refuses_modules_without_public_immutable_assets(self):
        self.tag()
        for failure, message in (("package", "not publicly downloadable"), ("manifest", "public image manifest digest mismatch"),
                                 ("core", "core release image is not publicly pullable")):
            with self.subTest(failure=failure):
                proc = self.run_verify(TOGAVSU_RELEASE_ACCEPTANCE="1", TEST_PUBLIC_MODULE_FAILURE=failure)
                self.assertEqual(proc.returncode, 1, proc.stdout + proc.stderr)
                self.assertIn(message, proc.stderr)

    def test_supervisor_shipping_a_different_key_fails(self):
        self.tag()
        other = os.path.join(self.tmp, "other.pub")
        with open(other, "w", encoding="utf-8") as f:
            f.write("different\n")
        self.fake_docker(other)
        r = self.run_verify()
        self.assertEqual(r.returncode, 1)
        self.assertIn("ships a different cosign.pub", r.stderr)

    def test_missing_cosign_fails_rather_than_pending(self):
        # A tag is present but the cosign binary is missing (COSIGN_BIN points nowhere).
        self.tag()
        r = self.run_verify(COSIGN_BIN=os.path.join(self.bin, "absent"))
        self.assertEqual(r.returncode, 1)
        self.assertIn("required tool: " + os.path.join(self.bin, "absent"), r.stderr)

    def test_missing_release_key_fails(self):
        os.remove(self.key)
        subprocess.run(GIT + ["-C", self.repo, "commit", "-qam", "omit the tagged release key"], check=True)
        self.tag()
        r = self.run_verify()
        self.assertEqual(r.returncode, 1)
        self.assertIn("cosign.pub", r.stderr)
        self.assertEqual(self.cosign_calls(), [])

    def test_signing_machine_uses_the_tagged_core_and_module_keys(self):
        self.tag()
        r = self.run_verify(RELEASE_PUBLIC_KEY="/untrusted/core.pub", MODULE_PUBLIC_KEY="/untrusted/module.pub",
                            TOGAVSU_MODULE_BIN="/bin/false")
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertNotIn("/untrusted/", _load(self.log))
        self.assertNotIn("/untrusted/", _load(self.module_log))
        self.assertEqual(len(_load(self.module_log).splitlines()), 18)


class DockerfileFromCheck(unittest.TestCase):
    SCRIPT = os.path.join(ROOT, "scripts", "release", "check-dockerfile-from.py")
    WORKFLOW = os.path.join(ROOT, ".github", "workflows", "dockerfile-bases.yml")

    def check(self, text, name="Dockerfile"):
        """Run the real script on one temporary Dockerfile."""
        with tempfile.TemporaryDirectory() as directory:
            path = os.path.join(directory, name)
            with open(path, "w", encoding="utf-8", newline="\n") as stream:
                stream.write(text)
            return subprocess.run(
                [sys.executable, self.SCRIPT, path], capture_output=True, text=True, check=False,
            )

    def assert_refused(self, text, expected=None):
        result = self.check(text)
        self.assertEqual(result.returncode, 1, text + result.stdout + result.stderr)
        if expected:
            self.assertIn(expected, result.stdout)
        return result

    def assert_allowed(self, text):
        result = self.check(text)
        self.assertEqual(result.returncode, 0, text + result.stdout + result.stderr)
        self.assertEqual(result.stdout.strip(), "No Debian base image in 1 Dockerfile(s)")

    def test_debian_bases_are_refused(self):
        digest = "@sha256:" + "a" * 64
        for image in (
            "debian", "debian:12", "debian:bookworm-slim", "debian:trixie", "docker.io/library/debian:stable",
            "ghcr.io/example/debian:12", "example/debian/tools:1",
            "golang:1.27-bookworm", "rust:1.99.1-bookworm", "example/tool:2-trixie", "example/tool:bullseye",
            "example/tool:1-buster", "example/tool:stretch-1", "example/tool:forky", "example/tool:sid",
            "example/tool:1.2-slim", "python:3.12-slim", "node:22-bookworm-slim", "node:22-slim",
            "golang:1.27", "postgres:17", "node:22", "node", "node:latest", "node:lts", "python:3.12",
            "rust:1.99.1", "ruby:3.4", "nginx:1.29", "httpd:2.4", "redis:8", "php:8.4-fpm", "perl:5.42",
            "gcc:15", "buildpack-deps:curl", "haproxy:3.2", "memcached:1.6",
            "docker.io/library/golang:1.27", "library/golang:1.27", "docker.io/golang:1.27", "golang",
            "golang:1.27" + digest, "golang" + digest, "docker.io/library/postgres" + digest,
            "gcr.io/distroless/static-debian12:nonroot", "gcr.io/distroless/base", "gcr.io/distroless/cc" + digest,
            "example/distroless-go:1",
        ):
            with self.subTest(image=image):
                result = self.assert_refused(f"FROM {image}\n")
                self.assertRegex(result.stdout, r"Dockerfile:1: FROM \S+: \S")

    def test_other_bases_are_allowed(self):
        digest = "@sha256:" + "b" * 64
        for image in (
            "scratch", "ubuntu:26.04", "ubuntu:26.04" + digest, "ubuntu", "alpine:3.22", "registry:2",
            "postgres:17-alpine", "caddy:2.11.9-alpine" + digest, "caddy:2.10.2-alpine", "golang:1.27-alpine",
            "golang:1.27-alpine3.22", "docker.io/library/golang:1.27-alpine", "node:22-alpine", "python:3.12-alpine",
            "nginx:1.29-alpine-slim", "docker:27.5.1-cli", "togavsu-core:local", "ghcr.io/example/golang:1.27",
            "example/postgres:17", "localhost:5000/postgres:17", "example/tool:1.0",
        ):
            with self.subTest(image=image):
                self.assert_allowed(f"FROM {image}\n")

    def test_from_line_forms(self):
        self.assert_refused("from --platform=$BUILDPLATFORM golang:1.27 as build\n", "Dockerfile:1: FROM golang:1.27: ")
        self.assert_allowed("from --platform=$BUILDPLATFORM golang:1.27-alpine as build\n")
        # A continued line is reported where the instruction starts; comments and other instructions are skipped.
        result = self.assert_refused(
            "# syntax=docker/dockerfile:1\n# FROM debian:12 is only a comment\n\n"
            "FROM \\\n  # a comment inside the instruction\n  postgres:17 \\\n  AS database\n"
            "RUN echo FROM debian:12\nLABEL from=debian\n"
        )
        self.assertIn("Dockerfile:4: FROM postgres:17: ", result.stdout.splitlines()[0])
        self.assertEqual(len(result.stdout.splitlines()), 2, result.stdout)

    def test_every_offence_is_reported(self):
        result = self.assert_refused("FROM golang:1.27 AS build\nFROM alpine:3.22 AS tools\nFROM debian:bookworm-slim\n")
        lines = result.stdout.splitlines()
        self.assertIn("Dockerfile:1: FROM golang:1.27: ", lines[0])
        self.assertIn("Dockerfile:3: FROM debian:bookworm-slim: ", lines[1])
        self.assertEqual(len(lines), 3, result.stdout)

    def test_arg_defaults_resolve(self):
        self.assert_refused("ARG BASE=debian:bookworm-slim\nFROM $BASE\n", "Dockerfile:2: FROM debian:bookworm-slim: ")
        self.assert_refused("ARG GO=1.27\nFROM golang:${GO} AS build\n", "FROM golang:1.27: ")
        self.assert_refused("ARG BASE\nFROM ${BASE:-postgres:17}\n", "FROM postgres:17: ")
        self.assert_refused("FROM ${BASE:-python:3.12-slim}\n", "FROM python:3.12-slim: ")
        self.assert_allowed("ARG BASE=postgres:17-alpine\nFROM ${BASE}\n")
        self.assert_allowed("ARG CORE_IMAGE=togavsu-core:local\nFROM golang:1.27-alpine AS go\nFROM ${CORE_IMAGE}\n")
        self.assert_allowed("ARG BASE\nFROM ${BASE:-alpine:3.22}\n")
        # An empty default is still a default.
        self.assert_allowed("ARG TAGS=\nFROM alpine:3.22 AS core\nFROM core${TAGS} AS final\n")

    def test_variable_without_default_cannot_be_checked(self):
        for text in ("ARG BASE\nFROM ${BASE}\n", "FROM $BASE\n"):
            with self.subTest(text=text):
                result = self.assert_refused(text, "can't be checked: no default for BASE")
                self.assertRegex(result.stdout, r"Dockerfile:\d: FROM \$\{?BASE\}?: can't be checked")
        # An ARG declared inside a stage is not visible to a later FROM.
        self.assert_refused(
            "FROM alpine:3.22 AS first\nARG BASE=alpine:3.22\nFROM ${BASE}\n", "can't be checked: no default for BASE",
        )

    def test_stage_names_pass(self):
        self.assert_allowed(
            "FROM golang:1.27-alpine AS Build\nFROM build AS test\nFROM scratch\n"
            "COPY --from=build /out/tool /tool\nCOPY --from=0 /out/other /other\n"
            "COPY --chown=1:1 --from=test /a /a\n"
            "RUN --mount=type=bind,from=build,source=/out,target=/in --mount=type=cache,target=/c true\n"
        )
        # A stage may reuse the name of a Debian image only after it is declared.
        self.assert_allowed("FROM alpine:3.22 AS debian\nFROM debian\n")

    def test_copy_and_mount_from_an_image_are_checked(self):
        self.assert_refused(
            "FROM scratch\nCOPY --from=debian:bookworm-slim /etc/ssl /etc/ssl\n",
            "Dockerfile:2: COPY --from=debian:bookworm-slim: ",
        )
        self.assert_refused("FROM alpine:3.22\nCOPY --link --from=golang:1.27 /usr/local/go /go\n", "COPY --from=golang:1.27: ")
        self.assert_refused(
            "FROM alpine:3.22\nRUN --mount=type=bind,from=postgres:17,target=/pg \\\n    cp /pg/x /x\n",
            "Dockerfile:2: RUN --mount from=postgres:17: ",
        )
        self.assert_allowed("FROM scratch\nCOPY --from=caddy:2.10.2-alpine /usr/bin/caddy /caddy\n")
        self.assert_allowed("FROM alpine:3.22\nRUN --mount=type=bind,from=golang:1.27-alpine,target=/go true\n")

    def test_dockerfile_names(self):
        for name in ("Dockerfile", "Dockerfile.test", "core.Dockerfile"):
            with self.subTest(name=name):
                self.assertEqual(self.check("FROM debian:12\n", name).returncode, 1)
        # Other files in a pull request's list of changes are not read.
        result = self.check("FROM debian:12\n", "notes.txt")
        self.assertEqual((result.returncode, result.stdout.strip()), (0, "No Debian base image in 0 Dockerfile(s)"))

    def test_missing_file_is_skipped(self):
        with tempfile.TemporaryDirectory() as directory:
            kept = os.path.join(directory, "Dockerfile")
            with open(kept, "w", encoding="utf-8") as stream:
                stream.write("FROM scratch\n")
            result = subprocess.run(
                [sys.executable, self.SCRIPT, os.path.join(directory, "deleted.Dockerfile"), kept],
                capture_output=True, text=True, check=False,
            )
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(result.stdout.strip(), "No Debian base image in 1 Dockerfile(s)")

    def test_workflow_runs_on_every_pull_request(self):
        with open(self.WORKFLOW, encoding="utf-8") as stream:
            workflow = stream.read()
        self.assertIn("name: Dockerfile bases\n", workflow)
        self.assertRegex(workflow, r"(?m)^  pull_request:$")
        self.assertRegex(workflow, r"(?m)^  workflow_dispatch:$")
        # Draft pull requests are checked too: no event types, no draft condition, no branch filter.
        self.assertNotRegex(workflow, r"(?m)^\s*types:")
        self.assertNotIn("draft", workflow.replace("draft or not", ""))
        self.assertNotRegex(workflow, r"(?m)^\s*branches(-ignore)?:")
        for path in ("'**/Dockerfile'", "'**/Dockerfile.*'", "'**/*.Dockerfile'",
                     "scripts/release/check-dockerfile-from.py", ".github/workflows/dockerfile-bases.yml"):
            self.assertIn(f"      - {path}\n", workflow)
        self.assertIn("permissions:\n  contents: read\n", workflow)
        self.assertIn("    runs-on: ubuntu-latest\n", workflow)
        self.assertNotIn("self-hosted", workflow)
        self.assertIn("actions/checkout@11d5960a326750d5838078e36cf38b85af677262", workflow)
        self.assertIn("persist-credentials: false", workflow)
        self.assertIn("fetch-depth: 0", workflow)
        self.assertIn("cancel-in-progress:", workflow)
        self.assertIn("--diff-filter=ACMR", workflow)
        # Values from the event reach the shell through env, never inside a run block.
        for block in workflow.split("        run:")[1:]:
            self.assertNotIn("${{", block.split("\n      - ")[0])
        self.assertIn("check-dockerfile-from.py --all", workflow)


if __name__ == "__main__":
    unittest.main()


class ScanImage(unittest.TestCase):
    """The real scan-image.sh with stand-ins for Trivy, Grype and Docker: no image is pulled."""

    SCRIPT = os.path.join(ROOT, "scripts", "release", "scan-image.sh")
    REF = "ghcr.io/charitonmedia/togavsu-core@sha256:" + "a" * 64
    UBUNTU = b'PRETTY_NAME="Ubuntu 26.04 LTS"\nID=ubuntu\nID_LIKE=debian\nVERSION_ID="26.04"\n'
    DEBIAN = b'PRETTY_NAME="Debian GNU/Linux 12 (bookworm)"\nID=debian\n'
    ELF = b"\x7fELF" + b"\0" * 60

    def setUp(self):
        self.dir = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.bin = self.dir / "bin"
        self.bin.mkdir()
        self.log = self.dir / "calls.log"
        self.log.write_text("")
        tool = self.bin / "trivy"
        tool.write_text("""#!/usr/bin/env python3
import json, os, pathlib, shutil, sys
args = sys.argv[1:]
state = pathlib.Path(os.environ["FAKE_SCAN"])
name = pathlib.Path(sys.argv[0]).name
settings = None
if name == "grype":
    settings = pathlib.Path(args[args.index("--config") + 1]).read_text()
    del args[args.index("--config"):args.index("--config") + 2]
with (state / "calls.log").open("a") as log:
    log.write(json.dumps({"tool": pathlib.Path(sys.argv[0]).name, "args": args, "cwd": sorted(os.listdir(".")),
                         "settings": settings, "home": os.environ.get("HOME")}) + "\\n")
if name == "grype":
    if args[:2] == ["db", "update"]:
        sys.exit(int(os.environ.get("FAKE_SECOND_UPDATE_EXIT", "0")))
    elif args[:1] == ["version"]:
        print(json.dumps({"application": "grype", "version": "0.124.0"}))
    elif args[:2] == ["db", "status"]:
        print((state / "second-status.json").read_text())
    elif args[0].startswith("docker-archive:"):
        outputs = dict(arg.split("=", 1) for arg in args if "=" in arg)
        shutil.copyfile(state / "second-report.json", outputs["json"])
        shutil.copyfile(state / "second-packages.json", outputs["cyclonedx-json"])
        sys.exit(int(os.environ.get("FAKE_SECOND_EXIT", "0")))
    else:
        sys.exit("unexpected call: " + repr(args))
    sys.exit(0)
if args[:1] == ["version"]:
    print((state / "version.json").read_text())
elif "--download-db-only" in args:
    sys.exit(int(os.environ.get("FAKE_DB_UPDATE_EXIT", "0")))
elif args[:1] == ["image"]:
    shutil.copyfile(state / "report.json", args[args.index("--output") + 1])
    sys.exit(int((state / "exit").read_text()))
elif args[:1] == ["pull"]:
    pass
elif args[:1] == ["save"]:
    shutil.copyfile(state / "image.tar", args[args.index("--output") + 1])
else:
    sys.exit("unexpected call: " + repr(args))
""")
        tool.chmod(0o755)
        shutil.copy(tool, self.bin / "docker")
        shutil.copy(tool, self.bin / "grype")
        self.database(hours=2)
        self.second_database(hours=2)
        self.second_report()
        self.image([{"etc/os-release": self.UBUNTU, "usr/bin/tool": self.ELF}])
        self.report(family="ubuntu")

    def database(self, hours=None, stamp=None):
        if stamp is None and hours is not None:
            stamp = time.strftime("%Y-%m-%dT%H:%M:%S", time.gmtime(time.time() - hours * 3600)) + ".123456789Z"
        info = {"Version": "0.77.0", "VulnerabilityDB": {"Version": 2, "UpdatedAt": stamp}}
        if stamp is None:
            del info["VulnerabilityDB"]
        (self.dir / "version.json").write_text(json.dumps(info))

    def second_database(self, hours=None, stamp=None):
        if stamp is None and hours is not None:
            stamp = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() - hours * 3600))
        (self.dir / "second-status.json").write_text(json.dumps({"built": stamp, "valid": True} if stamp else {"valid": False}))

    def second_report(self, system="ubuntu", matches=(), ignored=(), packages=("pkg:deb/ubuntu/libc6@2.43",)):
        (self.dir / "second-report.json").write_text(json.dumps(
            {"matches": list(matches), "ignoredMatches": list(ignored), "distro": {"name": system}}))
        (self.dir / "second-packages.json").write_text(json.dumps({"components": [{"purl": purl} for purl in packages]}))

    def second_finding(self, severity, fixed=("1.2.3",)):
        return {"vulnerability": {"id": "GHSA-planted", "severity": severity, "fix": {"versions": list(fixed)}},
                "artifact": {"name": "libother", "version": "0.9", "locations": [{"path": "/usr/lib/libother.so"}]}}

    def image(self, layers):
        """Write a `docker save` archive: manifest.json and one tar per layer."""
        with tarfile.open(self.dir / "image.tar", "w") as archive:
            names = []
            for number, files in enumerate(layers):
                data = io.BytesIO()
                with tarfile.open(fileobj=data, mode="w") as layer:
                    for path, body in files.items():
                        member = tarfile.TarInfo(path)
                        if body is None:
                            member.type = tarfile.DIRTYPE
                            layer.addfile(member)
                        else:
                            member.size = len(body)
                            member.mode = 0o755
                            layer.addfile(member, io.BytesIO(body))
                names.append("layer%d/layer.tar" % number)
                member = tarfile.TarInfo(names[-1])
                member.size = len(data.getvalue())
                archive.addfile(member, io.BytesIO(data.getvalue()))
            manifest = json.dumps([{"Config": "config.json", "RepoTags": None, "Layers": names}]).encode()
            member = tarfile.TarInfo("manifest.json")
            member.size = len(manifest)
            archive.addfile(member, io.BytesIO(manifest))

    def report(self, family=None, results=None, exit_code=None):
        results = results if results is not None else [{"Target": "image (ubuntu 26.04)", "Class": "os-pkgs", "Type": family}]
        document = {"Metadata": {"OS": {"Family": family, "Name": "26.04"}} if family else {}, "Results": results}
        (self.dir / "report.json").write_text(json.dumps(document))
        found = any(result.get("Vulnerabilities") for result in results)
        (self.dir / "exit").write_text(str((1 if found else 0) if exit_code is None else exit_code))

    def scan(self, ref=None, cwd=None, **env):
        environment = {key: value for key, value in os.environ.items() if not key.startswith(("TRIVY_", "GRYPE_"))}
        environment.update(PATH=str(self.bin) + os.pathsep + os.environ["PATH"], FAKE_SCAN=str(self.dir), **env)
        return subprocess.run([shutil.which("bash") or "bash", self.SCRIPT, ref or self.REF], env=environment,
                              cwd=cwd, capture_output=True, text=True, check=False)

    def calls(self):
        return [json.loads(line) for line in self.log.read_text().splitlines()]

    def refused(self, message, **env):
        result = self.scan(**env)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("scan-image: FAIL " + self.REF, result.stderr)
        self.assertIn(message, result.stderr)
        self.assertNotIn("PASS", result.stdout)
        return result

    def finding(self, severity, fixed="1.2.3"):
        item = {"VulnerabilityID": "CVE-2026-0001", "PkgName": "libexample", "InstalledVersion": "1.0", "Severity": severity}
        if fixed:
            item["FixedVersion"] = fixed
        return [{"Target": "image (ubuntu 26.04)", "Class": "os-pkgs", "Type": "ubuntu", "Vulnerabilities": [item]}]

    def test_clean_ubuntu_image_passes_with_one_line(self):
        result = self.scan()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertRegex(result.stdout.strip(), r"^scan-image: PASS " + re.escape(self.REF) + r": no HIGH or CRITICAL findings; "
                         r"os ubuntu 26\.04; Trivy 0\.77\.0, database built \S+Z; scanned \S+Z$")
        scan = next(call for call in self.calls() if call["tool"] == "trivy" and "--input" in call["args"])
        for wanted in (["--scanners", "vuln"], ["--severity", "HIGH,CRITICAL"], ["--exit-code", "1"]):
            index = scan["args"].index(wanted[0])
            self.assertEqual(scan["args"][index:index + 2], wanted)
        # Nothing that could hide a finding, and no folder that could hold an ignore file.
        self.assertFalse([arg for arg in scan["args"] if "ignore" in arg or "vex" in arg or "status" in arg], scan)
        self.assertEqual(scan["cwd"], ["database", "image.tar", "version.json"])
        pull = next(call for call in self.calls() if call["args"][:1] == ["pull"])
        self.assertEqual(pull["args"][-1], self.REF)

    def test_tag_before_the_digest_is_dropped(self):
        result = self.scan("caddy:2.11.9-alpine@sha256:" + "c" * 64)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("PASS caddy@sha256:" + "c" * 64, result.stdout)
        result = self.scan("127.0.0.1:5000/togavsu-core:v1@sha256:" + "c" * 64)
        self.assertIn("PASS 127.0.0.1:5000/togavsu-core@sha256:" + "c" * 64, result.stdout)

    def test_image_without_a_digest_is_refused_before_any_tool_runs(self):
        for ref in ("ghcr.io/charitonmedia/togavsu-core:v1.0.0", "togavsu-core@sha256:abc", "-x@sha256:" + "a" * 64):
            with self.subTest(ref=ref):
                result = self.scan(ref)
                self.assertEqual(result.returncode, 1)
                self.assertIn("expected <image@sha256:digest>", result.stderr)
        self.assertEqual(self.calls(), [])

    def test_high_and_critical_findings_fail_fixed_or_not(self):
        for severity in ("HIGH", "CRITICAL"):
            for fixed in ("1.2.3", None):
                with self.subTest(severity=severity, fixed=fixed):
                    self.report(family="ubuntu", results=self.finding(severity, fixed))
                    result = self.refused("1 HIGH or CRITICAL finding(s)")
                    self.assertIn("CVE-2026-0001", result.stderr)
        # Trivy's own exit code counts even if its report lists nothing.
        self.report(family="ubuntu", exit_code=1)
        self.refused("Trivy reported findings")
        self.report(family="ubuntu", exit_code=2)
        self.refused("Trivy stopped with exit code 2")

    def test_debian_is_refused(self):
        self.report(family="debian")
        self.image([{"etc/os-release": self.DEBIAN}])
        result = self.refused("Trivy reads the image as Debian")
        self.assertIn("/etc/os-release says Debian in a layer", result.stderr)

    def test_debian_in_a_lower_layer_is_refused(self):
        # The top layer overwrites os-release, so Trivy reads Ubuntu; the layer underneath is still Debian.
        self.image([{"usr/lib/os-release": self.DEBIAN}, {"etc/os-release": self.UBUNTU}])
        self.refused("/usr/lib/os-release says Debian in a layer")

    def test_distroless_debian_base_is_refused(self):
        self.image([{"var/lib/dpkg/status.d/": None, "var/lib/dpkg/status.d/base-files": b"Package: base-files\n"},
                    {"etc/os-release": self.UBUNTU}])
        self.refused("distroless Debian base")

    def test_no_operating_system_passes_only_for_one_go_binary(self):
        go = {"Target": "app", "Class": "lang-pkgs", "Type": "gobinary"}
        certificates = {"etc/ssl/certs/ca-certificates.crt": b"certificate", "usr/share/zoneinfo/America/Chicago": b"TZif"}
        self.image([certificates, {"app": self.ELF}])
        self.report(results=[go])
        result = self.scan()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("no operating system, one Go binary (/app)", result.stdout)
        cases = {
            "two programs": ([certificates, {"app": self.ELF, "helper": self.ELF}], [go]),
            "a program Trivy can't read as Go": ([{"app": self.ELF}], []),
            "no program": ([certificates], []),
            "another program than the Go binary": ([{"other": self.ELF}], [go]),
            "a second language": ([{"app": self.ELF}], [go, {"Target": "lib.jar", "Class": "lang-pkgs", "Type": "jar"}]),
        }
        for name, (layers, results) in cases.items():
            with self.subTest(name):
                self.image(layers)
                self.report(results=results)
                self.refused("Trivy recognizes no operating system")

    def test_stale_or_undated_database_fails_before_the_image_is_pulled(self):
        self.second_database(hours=30)
        for hours, message in ((25, "no scanner has a database from the last 24 hours"), (-3, "is in the future")):
            with self.subTest(hours=hours):
                self.log.write_text("")
                self.database(hours=hours)
                self.refused(message)
                self.assertFalse([call for call in self.calls() if call["tool"] == "docker"])
        self.database()
        self.refused("no readable build date")
        self.database(stamp="yesterday")
        self.refused("no readable build date")
        self.database(hours=23)
        self.assertEqual(self.scan().returncode, 0)

    def test_database_update_runs_unless_turned_off_and_its_failure_stops_the_scan(self):
        self.refused("could not update the Trivy database", FAKE_DB_UPDATE_EXIT="1")
        self.log.write_text("")
        self.assertEqual(self.scan(TRIVY_SKIP_DB_UPDATE="true").returncode, 0)
        self.assertFalse([call for call in self.calls() if "--download-db-only" in call["args"]])
        # Turning the update off does not turn off the age check.
        self.database(hours=30)
        self.second_database(hours=30)
        self.refused("no scanner has a database from the last 24 hours", TRIVY_SKIP_DB_UPDATE="true")

    def test_settings_that_could_hide_a_finding_are_refused(self):
        for name in ("TRIVY_IGNOREFILE", "TRIVY_IGNORE_UNFIXED", "TRIVY_SEVERITY", "TRIVY_IGNORE_POLICY", "TRIVY_VEX",
                     "TRIVY_SKIP_DIRS", "TRIVY_IGNORE_STATUS", "TRIVY_CONFIG", "GRYPE_CONFIG", "GRYPE_ONLY_FIXED",
                     "GRYPE_EXCLUDE", "GRYPE_IGNORE_WONTFIX", "GRYPE_VEX_DOCUMENTS", "GRYPE_DB_MAX_ALLOWED_BUILT_AGE"):
            with self.subTest(name):
                self.log.write_text("")
                self.refused(name + " is set", **{name: "x"})
                self.assertEqual(self.calls(), [])
        self.assertEqual(self.scan(TRIVY_CACHE_DIR=str(self.dir / "cache")).returncode, 0)

    def test_no_workflow_that_scans_sets_a_variable_the_scan_refuses(self):
        # A step inherits its workflow's and job's env. Trivy reads TRIVY_* names as settings, so the
        # scan refuses all but a few; a tool pin named TRIVY_VERSION would stop every scan.
        scanning = [path for path in sorted(Path(ROOT, ".github/workflows").glob("*.yml"))
                    if re.search(r"scan-(?:compose-)?images?\.sh", path.read_text())]
        self.assertEqual({path.name for path in scanning}, {"release.yml", "module-release.yml", "image-scan.yml"})
        for path in scanning:
            names, depth = {}, None
            for line in path.read_text().splitlines():
                indent = len(line) - len(line.lstrip())
                if re.fullmatch(r"\s*env:\s*", line):
                    depth = indent
                elif depth is not None and line.strip() and indent <= depth:
                    depth = None
                elif depth is not None:
                    match = re.match(r"\s*([A-Za-z_][A-Za-z0-9_]*):\s*(.*)", line)
                    if match:
                        names[match[1]] = match[2]
            self.assertIn("SCAN_TOOL_VERSION", names, path.name)
            settings = {name: "x" for name in names if name.startswith(("TRIVY_", "GRYPE_"))
                        and name not in ("TRIVY_BIN", "GRYPE_BIN")}
            with self.subTest(path.name):
                result = self.scan(**settings)
                self.assertEqual(result.returncode, 0, result.stderr)
        # The check itself: the old pin name is refused.
        self.refused("TRIVY_VERSION is set", TRIVY_VERSION="v0.77.0")

    def second_calls(self):
        return [call for call in self.calls() if call["tool"] == "grype"]

    def test_the_second_scanner_runs_only_when_the_first_ones_database_is_old(self):
        self.second_report(matches=[self.second_finding("CRITICAL")])
        self.assertEqual(self.scan().returncode, 0)
        self.assertEqual(self.second_calls(), [])

    def test_an_old_database_passes_when_the_second_scanner_passes(self):
        self.database(hours=42)
        self.second_report(matches=[self.second_finding("Medium")])
        result = self.scan()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertRegex(result.stdout.strip(), r"os ubuntu 26\.04; Trivy 0\.77\.0, database built \S+Z \(more than 24 hours old\); "
                         r"Grype 0\.124\.0, database built \S+Z; scanned \S+Z$")
        # Trivy still scans with what it has.
        self.assertTrue([call for call in self.calls() if call["tool"] == "trivy" and "--input" in call["args"]])
        calls = self.second_calls()
        self.assertEqual([call["args"][:2] for call in calls[:3]], [["db", "update"], ["version", "--output"], ["db", "status"]])
        # Its own settings, which hide nothing, and no home folder or file another could come from.
        for call in calls:
            for line in ("only-fixed: false", "only-notfixed: false", 'ignore-wontfix: ""', "ignore: []", "exclude: []",
                         "vex-documents: []", "match-upstream-kernel-headers: true"):
                self.assertIn(line + "\n", call["settings"])
            self.assertNotEqual(call["home"], os.environ.get("HOME"))
        self.assertFalse([arg for arg in calls[-1]["args"] if re.search("fixed|exclude|vex|ignore|distro", arg)], calls[-1])

    def test_a_finding_of_either_scanner_fails_when_the_first_ones_database_is_old(self):
        self.database(hours=42)
        for severity in ("High", "Critical"):
            for fixed in (("1.2.3",), ()):
                with self.subTest(severity=severity, fixed=fixed):
                    self.second_report(matches=[self.second_finding(severity, fixed)])
                    result = self.refused("1 HIGH or CRITICAL finding(s)")
                    self.assertIn("GHSA-planted", result.stderr)
                    self.assertIn("/usr/lib/libother.so, by Grype", result.stderr)
        # One that a rule set aside is still a finding.
        self.second_report(ignored=[self.second_finding("High")])
        self.refused("1 HIGH or CRITICAL finding(s)")
        self.second_report()
        self.report(family="ubuntu", results=self.finding("HIGH"))
        self.refused("1 HIGH or CRITICAL finding(s)")
        self.report(family="ubuntu", exit_code=1)
        self.refused("Trivy reported findings")

    def test_both_databases_old_or_the_second_undated_stops_before_the_image_is_pulled(self):
        self.database(hours=42)
        for second, message in (({"hours": 25}, "no scanner has a database from the last 24 hours"),
                                ({"hours": -3}, "the Grype database build date"), ({}, "the Grype database has no readable build date"),
                                ({"stamp": "yesterday"}, "the Grype database has no readable build date")):
            with self.subTest(second=second):
                self.log.write_text("")
                self.second_database(**second)
                self.refused(message)
                self.assertFalse([call for call in self.calls() if call["tool"] == "docker"])

    def test_a_second_scanner_that_cannot_run_stops_the_scan(self):
        self.database(hours=42)
        self.refused("required tool: " + str(self.dir / "missing"), GRYPE_BIN=str(self.dir / "missing"))
        self.refused("the Grype database could not be updated", FAKE_SECOND_UPDATE_EXIT="1")
        self.refused("Grype stopped with exit code 1", FAKE_SECOND_EXIT="1")
        (self.dir / "second-report.json").write_text("")
        self.refused("Grype wrote no report")
        (self.dir / "second-report.json").write_text("{}")
        self.refused("could not read Grype's report")
        # Fine when it isn't needed.
        self.database(hours=2)
        self.assertEqual(self.scan(GRYPE_BIN=str(self.dir / "missing")).returncode, 0)

    def test_a_second_scanner_that_sees_less_than_the_first_stops_the_scan(self):
        self.database(hours=42)
        self.second_report(system="")
        self.refused("Grype reads the operating system as none, not ubuntu")
        self.second_report(packages=["pkg:golang/stdlib@1.27.4"])
        self.refused("Grype lists no package of the operating system")
        self.image([{"app": self.ELF}])
        self.report(results=[{"Target": "app", "Class": "lang-pkgs", "Type": "gobinary"}])
        self.second_report(system="", packages=["pkg:golang/stdlib@1.27.4"])
        result = self.scan()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.second_report(system="", packages=[])
        self.refused("Grype reads no Go program, and Trivy does")
        # The checks on the image itself stand: Debian in a layer is refused whatever both scanners say.
        self.image([{"etc/os-release": self.DEBIAN}, {"app": self.ELF}])
        self.second_report(system="", packages=["pkg:golang/stdlib@1.27.4"])
        self.refused("/etc/os-release says Debian in a layer")

    def test_an_ignore_file_where_the_scan_is_started_is_not_read(self):
        (self.dir / ".trivyignore").write_text("CVE-2026-0001\n")
        (self.dir / "trivy.yaml").write_text("severity: [CRITICAL]\n")
        self.report(family="ubuntu", results=self.finding("HIGH"))
        self.refused("1 HIGH or CRITICAL finding(s)")
        result = self.scan(cwd=self.dir)
        self.assertEqual(result.returncode, 1)
        for call in self.calls():
            self.assertNotIn(".trivyignore", call["cwd"])
            self.assertNotIn("trivy.yaml", call["cwd"])


if __name__ == "__main__":
    unittest.main()
