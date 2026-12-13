"""The signed-release gate in CI (PRD 12, release-final Codex finding P1).

scripts/release/verify-release.sh is the signed-release check that Full acceptance runs. These
tests run the real script in a throwaway git repository, with fake cosign and docker, and prove
it finds the release tag from git, verifies through COSIGN_BIN, and fails or stays PENDING
otherwise. Control PR #61 landed the release workflow and the Product CI tag run that the
release-final lane proposed; the tests below pin what that run needs in the live workflows: a
v* tag trigger, a full checkout with tags and a cosign pinned to the release workflow's.
"""

import os
import base64
import hashlib
import io
import json
import tarfile
import zipfile
import re
import shutil
import stat
import subprocess
import tempfile
import unittest

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
LIVE = os.path.join(ROOT, ".github", "workflows", "product-ci.yml")
RELEASE = os.path.join(ROOT, ".github", "workflows", "release.yml")
GIT = ["git", "-c", "user.name=test", "-c", "user.email=test@example.invalid",
       "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"]

# The lines the release-final lane asked Product CI to carry, in order (control PR #61).
RELEASE_LINES = [
    "    tags: ['v*']",
    "          fetch-depth: 0",
    "          fetch-tags: true",
    "      - name: Install cosign",
    "        if: steps.scope.outputs.applies == 'true'",
    "        env:",
    "          COSIGN_VERSION: v2.4.1",
    "          COSIGN_SHA256_AMD64: 8b24b946dd5809c6bd93de08033bcf6bc0ed7d336b7785787c080f574b89249b",
    "        run: |",
    '          curl -fsSL -o "$RUNNER_TEMP/cosign" "https://github.com/sigstore/cosign/releases/download/${COSIGN_VERSION}/cosign-linux-amd64"',
    '          echo "$COSIGN_SHA256_AMD64  $RUNNER_TEMP/cosign" | sha256sum -c -',
    '          chmod 755 "$RUNNER_TEMP/cosign"',
    "          COSIGN_BIN: ${{ runner.temp }}/cosign",
]


def _load(path):
    with open(path, encoding="utf-8") as f:
        return f.read()


class LiveProductCI(unittest.TestCase):
    # Text checks only: the QA venv has no YAML parser.

    def setUp(self):
        self.live = _load(LIVE)
        lines = self.live.splitlines()
        start = lines.index("  full-acceptance:")
        end = next((i for i in range(start + 1, len(lines)) if re.match(r"^  \S", lines[i])), len(lines))
        self.job = lines[start:end]

    def test_live_workflow_carries_every_release_line_in_order(self):
        lines = self.live.splitlines()
        at = 0
        for want in RELEASE_LINES:
            try:
                at = lines.index(want, at) + 1
            except ValueError:
                self.fail("Product CI is missing, or has out of order, the release line: %s" % want)

    def test_tag_pushes_trigger_product_ci(self):
        self.assertRegex(self.live, r"(?m)^  push:\n    branches: \[[^\]]+\]\n    tags: \['v\*'\]\n  pull_request:")

    def test_full_acceptance_job_can_find_and_verify_a_signed_tag(self):
        job = self.job
        self.assertIn("    name: Full acceptance", job)
        checkout = job.index("      - uses: actions/checkout@11d5960a326750d5838078e36cf38b85af677262")
        self.assertEqual(job[job.index("        with:", checkout):job.index("        with:", checkout) + 4], [
            "        with:",
            "          persist-credentials: false",
            "          fetch-depth: 0",
            "          fetch-tags: true",
        ])
        install = job.index("      - name: Install cosign")
        run = job.index("      - name: Full acceptance (all 52 criteria and every release gate)")
        self.assertLess(checkout, install)
        self.assertLess(install, run)
        self.assertEqual(job[install + 1], "        if: steps.scope.outputs.applies == 'true'")
        step = job[run:job.index("        run: sh scripts/ci/full-acceptance.sh", run) + 1]
        self.assertIn("          COSIGN_BIN: ${{ runner.temp }}/cosign", step)
        # Release verification runs on tags or explicit dispatch, never on code PRs.
        self.assertIn("    if: github.event_name == 'workflow_dispatch' || (github.event_name == 'push' && startsWith(github.ref, 'refs/tags/v'))", job)
        self.assertIn("          GH_TOKEN: ${{ github.token }}", step)
        self.assertIn("            push:refs/tags/v*|workflow_dispatch:*) echo \"applies=true\" >> \"$GITHUB_OUTPUT\" ;;", job)

    def test_cosign_pin_matches_the_release_workflow(self):
        release = _load(RELEASE)
        for name in ("COSIGN_VERSION", "COSIGN_SHA256_AMD64"):
            pinned = re.search(r"^  %s: (\S+)$" % name, release, re.M).group(1)
            self.assertIn("          %s: %s" % (name, pinned), self.job)

    def test_no_new_permissions_or_secrets(self):
        self.assertRegex(self.live, r"(?m)^permissions:\n  contents: read\n(?=[^ \t])")
        for line in RELEASE_LINES:
            self.assertNotIn("secrets", line)
            self.assertNotIn("permissions", line)


def _exe(path, body):
    with open(path, "w", encoding="utf-8") as f:
        f.write("#!/bin/sh\n" + body)
    os.chmod(path, os.stat(path).st_mode | stat.S_IXUSR)


class VerifyRelease(unittest.TestCase):
    """The real verify-release.sh in a throwaway repository with fake cosign and docker."""

    def setUp(self):
        self.tmp = tempfile.mkdtemp()
        self.repo = os.path.join(self.tmp, "repo")
        os.makedirs(os.path.join(self.repo, "scripts", "release"))
        os.makedirs(os.path.join(self.repo, "deploy", "release"))
        for script in ("verify-release.sh", "lib-release.sh"):
            shutil.copy(os.path.join(ROOT, "scripts", "release", script),
                        os.path.join(self.repo, "scripts", "release"))
        self.key = os.path.join(self.repo, "deploy", "release", "cosign.pub")
        with open(self.key, "w", encoding="utf-8") as f:
            f.write("-----BEGIN PUBLIC KEY-----\nsynthetic\n-----END PUBLIC KEY-----\n")
        self.module_key = os.path.join(self.repo, "deploy", "release", "module-key.pub")
        with open(self.module_key, "w", encoding="utf-8") as f:
            f.write("synthetic module public key\n")
        subprocess.run(["git", "init", "-q", self.repo], check=True)
        subprocess.run(GIT + ["-C", self.repo, "add", "-A"], check=True)
        subprocess.run(GIT + ["-C", self.repo, "commit", "-qm", "synthetic"], check=True)
        self.bin = os.path.join(self.tmp, "bin")
        os.makedirs(self.bin)
        self.log = os.path.join(self.tmp, "cosign.log")
        self.cosign = os.path.join(self.bin, "fake-cosign")
        self.docker = os.path.join(self.bin, "fake-docker")
        self.fake_cosign(0)
        self.fake_docker(self.key)
        self.gh = os.path.join(self.bin, "fake-gh")
        self.module = os.path.join(self.bin, "fake-module")
        self.assets = os.path.join(self.tmp, "assets")
        os.makedirs(self.assets)
        _exe(self.module, 'test "$1" = verify\n')
        _exe(self.gh, 'test "$1" = release && test "$2" = download || exit 1\n'
             'shift 3\nwhile [ "$#" -gt 0 ]; do\n'
             'case "$1" in --repo) repo=$2;; --pattern) asset=$2;; --dir) dest=$2;; *) exit 1;; esac\nshift 2\ndone\n'
             'cp "$TEST_ASSETS/$repo/$asset" "$dest/$asset"\n')
        self.make_assets()

    def make_assets(self):
        core = os.path.join(self.assets, "CharitonMedia", "togavsu")
        os.makedirs(core)
        with zipfile.ZipFile(os.path.join(core, "togavsu-setup-skill.zip"), "w") as z:
            z.writestr("togavsu-setup/SKILL.md", "synthetic fixture")
        with zipfile.ZipFile(os.path.join(core, "togavsu-install-v1.0.0.zip"), "w") as z:
            z.writestr("togavsu/compose.yaml", "services:\n  core:\n    volumes:\n      - ./deploy/config:/config:ro\n")
            for path in ("deploy/config", "deploy/release/cosign.pub", "deploy/release/module-key.pub"):
                z.writestr("togavsu/" + path, "synthetic fixture")
        rows = []
        self.module_refs = []
        for ident in "documents email client-portal quickbooks lawpay-docuseal intake discovery phone phone-zoom phone-google workflows matter-wiki quick-notes todays-docket mileage-log".split():
            repo = "CharitonMedia/togavsu-" + ident
            image = "registry.invalid/synthetic/togavsu-" + ident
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
        _exe(self.cosign, 'echo "$@" >> "%s"\nexit %d\n' % (self.log, code))

    def fake_docker(self, shipped):
        _exe(self.docker, 'cat "%s"\n' % shipped)

    def tag(self, name="v1.0.0"):
        subprocess.run(GIT + ["-C", self.repo, "tag", name], check=True)

    def run_verify(self, **extra):
        env = {k: v for k, v in os.environ.items() if not k.startswith(("TOGAVSU_RELEASE_", "COSIGN_"))}
        env.update({"COSIGN_BIN": self.cosign, "DOCKER": self.docker, "REGISTRY": "registry.invalid/synthetic", "ORG": "CharitonMedia", "GH": self.gh, "TOGAVSU_MODULE_BIN": self.module, "RELEASE_PUBLIC_KEY": self.key, "MODULE_PUBLIC_KEY": self.module_key, "TEST_ASSETS": self.assets})
        for key in ("WORKDIR", "LOCAL_RELEASES_DIR", "TOGAVSU_DRY_RUN_SKIP_SKILL_CHECK"):
            env.pop(key, None)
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
        r = self.run_verify()
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        calls = self.cosign_calls()
        refs = ["registry.invalid/synthetic/" + image + ":v1.0.0" for image in ("togavsu-core", "togavsu-supervisor", "togavsu-laya")] + self.module_refs
        self.assertEqual(calls, ["verify --key %s --insecure-ignore-tlog=true %s" % (self.key, ref) for ref in refs])
        self.assertIn("release v1.0.0: all 18 images and 15 packages verify", r.stdout)

    def test_acceptance_refuses_tag_from_another_revision(self):
        self.tag()
        subprocess.run(GIT + ["-C", self.repo, "commit", "--allow-empty", "-qm", "different revision"], check=True)
        r = self.run_verify(TOGAVSU_RELEASE_TAG="v1.0.0", TOGAVSU_RELEASE_ACCEPTANCE="1")
        self.assertEqual(r.returncode, 1, r.stdout + r.stderr)
        self.assertIn("release acceptance tag does not match tested revision", r.stderr)
        self.assertEqual(self.cosign_calls(), [])

    def test_an_unsigned_image_fails(self):
        self.tag()
        self.fake_cosign(1)
        r = self.run_verify()
        self.assertNotEqual(r.returncode, 0)
        self.assertNotEqual(r.returncode, 3)
        self.assertNotIn("all 18 images and 15 packages verify", r.stdout)
        self.assertEqual(len(self.cosign_calls()), 1)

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
        self.tag()
        os.remove(self.key)
        r = self.run_verify()
        self.assertEqual(r.returncode, 1)
        self.assertIn("cosign.pub", r.stderr)
        self.assertEqual(self.cosign_calls(), [])


if __name__ == "__main__":
    unittest.main()
