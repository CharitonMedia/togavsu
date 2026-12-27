"""Release documentation drift checks (repair B05).

The setup skill, the install guide, the release record and the release scripts must
agree with the packaged module manifest, the release tooling and the pinned cosign:
module counts and names, release tag examples, the five signed release images, and
the image lists the scripts' headers and defaults describe. These checks fail when
the docs drift, so a new module, a new release line, or a new cosign pin cannot land
without the documentation moving with them. The offline signer suite
(scripts/ci/test-sign-release.sh) covers the same counts on the tooling side.
"""
from pathlib import Path
import re
import unittest

ROOT = Path(__file__).resolve().parents[1]
MODULES_TXT = ROOT / "deploy" / "release" / "modules.txt"
LIB_RELEASE = ROOT / "scripts" / "release" / "lib-release.sh"
FIXTURES = ROOT / "scripts" / "ci" / "testdata" / "release-modules"
RECORDER = ROOT / "scripts" / "release" / "record_desktop_install.py"
PINNED_COSIGN = ROOT / "scripts" / "release" / "pinned_cosign.py"
RELEASE_WORKFLOW = ROOT / ".github" / "workflows" / "release.yml"
ACCEPTANCE_WORKFLOW = ROOT / ".github" / "workflows" / "release-acceptance.yml"
MODULE_RELEASE_WORKFLOW = ROOT / ".github" / "workflows" / "module-release.yml"
SKILL = ROOT / "skills" / "togavsu-setup" / "SKILL.md"
INSTALL = ROOT / "docs" / "release" / "INSTALL.md"
RELEASE_DOC = ROOT / "docs" / "release" / "README.md"

# The published alpha line: CharitonMedia/togavsu v1.1.0-alpha.1, published 2026-12-26.
# When a new line publishes, bump this together with the tag examples in the setup
# skill; catching that is exactly what test_setup_skill_tag_examples_use_the_current_release_line is for.
CURRENT_RELEASE_LINE = "v1.1.0-alpha.1"

# The release modules in deploy/release/modules.txt order, under the names the setup
# skill offers them. A module added to the manifest must be added to the skill's
# question and to this list together, or the count and name checks below fail.
SKILL_MODULE_NAMES = [
    "Documents", "Email", "Client portal", "LawPay and DocuSeal", "QuickBooks",
    "Discovery", "Intake", "Matter wiki", "Workflows", "Phone", "Phone: Google",
    "Phone: Zoom", "Quick Notes", "Today's Docket", "Mileage Log", "PDF",
    "Texting", "Telnyx texting",
]


def module_ids():
    return [line.strip() for line in MODULES_TXT.read_text(encoding="utf-8").splitlines() if line.strip()]


def core_images():
    found = re.search(r"CORE_IMAGES = \[([^\]]+)\]", LIB_RELEASE.read_text(encoding="utf-8"))
    return re.findall(r"'(togavsu-[a-z-]+)'", found.group(1))


def embedded_ids():
    found = re.search(r"IDS = '([^']+)'", LIB_RELEASE.read_text(encoding="utf-8"))
    return found.group(1).split()


class ModuleInventoryDrift(unittest.TestCase):
    def test_manifest_tooling_and_fixtures_name_the_same_modules(self):
        ids = module_ids()
        self.assertEqual(len(ids), len(SKILL_MODULE_NAMES), MODULES_TXT)
        self.assertEqual(len(set(ids)), len(ids), MODULES_TXT)
        for ident in ("texting", "texting-telnyx"):
            self.assertIn(ident, ids, f"{MODULES_TXT} is missing {ident}")
        self.assertEqual(ids, embedded_ids(), "lib-release.sh IDS drifted from deploy/release/modules.txt")
        fixtures = sorted(path.name for path in FIXTURES.iterdir() if path.is_dir())
        self.assertEqual(sorted(ids), fixtures, "the synthetic release-module fixtures drifted from the manifest")
        for ident in ids:
            manifest = (FIXTURES / ident / "package" / "togavsu-module.yaml").read_text(encoding="utf-8")
            self.assertRegex(manifest, r"(?m)^id: " + re.escape(ident) + r"$", ident)

    def test_setup_skill_offers_every_release_module(self):
        ids = module_ids()
        skill = SKILL.read_text(encoding="utf-8")
        match = re.search(r"The (\d+) modules are (.+?)\. ", skill)
        self.assertIsNotNone(match, "the setup skill no longer asks which modules to install with a count")
        self.assertEqual(int(match.group(1)), len(ids), "the setup skill states the wrong module count")
        listed = [part.strip() for part in re.split(r", ", match.group(2))]
        listed[-1] = re.sub(r"^and\s+", "", listed[-1])
        self.assertEqual(listed, SKILL_MODULE_NAMES, "the setup skill's module list drifted from the manifest")
        self.assertIn("Texting", listed)
        self.assertIn("Telnyx texting", listed)


class TagExampleDrift(unittest.TestCase):
    def test_setup_skill_tag_examples_use_the_current_release_line(self):
        skill = SKILL.read_text(encoding="utf-8")
        tags = re.findall(r"`(v[0-9][0-9A-Za-z.-]*)`", skill)
        self.assertTrue(tags, "the setup skill no longer gives a release tag example")
        for tag in tags:
            self.assertTrue(
                tag == CURRENT_RELEASE_LINE or tag.startswith(CURRENT_RELEASE_LINE + "."),
                f"stale release tag example {tag} in {SKILL}; the current line is {CURRENT_RELEASE_LINE}",
            )
        self.assertIn(CURRENT_RELEASE_LINE, tags, "the setup skill no longer exemplifies the current release line")


class SigningMetadataDrift(unittest.TestCase):
    def test_release_workflow_builds_pushes_and_records_five_images(self):
        core = core_images()
        self.assertEqual(len(core), 5, core)
        workflow = RELEASE_WORKFLOW.read_text(encoding="utf-8")
        built = re.findall(r"(?m)^\s*build (togavsu-[a-z-]+) ", workflow)
        self.assertEqual(sorted(built), sorted(core), "release.yml builds drifted from the release tooling")
        recorded = re.findall(r'\{name: "(togavsu-[a-z-]+)"', workflow)
        self.assertEqual(recorded, core, "the digests.json record in release.yml drifted from CORE_IMAGES")
        # digests.json is written as built, before signing; the verifier's digests mode
        # refuses anything else, so both sides must keep saying signed: false.
        self.assertIn("signed: false", workflow)
        self.assertIn("doc['signed'] is False", LIB_RELEASE.read_text(encoding="utf-8"))

    def test_release_scripts_default_to_and_describe_the_five_images(self):
        attach = (ROOT / "scripts" / "release" / "attach-signature.sh").read_text(encoding="utf-8")
        verify = (ROOT / "scripts" / "release" / "verify-release.sh").read_text(encoding="utf-8")
        found = re.search(r"\$\{ALLOWED_IMAGES-([^}]+)\}", attach)
        self.assertIsNotNone(found, attach)
        self.assertEqual(found.group(1).split(), core_images(),
                         "attach-signature.sh's ALLOWED_IMAGES default drifted from CORE_IMAGES")
        self.assertIn("default core, supervisor, postgres, caddy and laya", attach,
                      "attach-signature.sh's header no longer names all five allowed images")
        self.assertIn("core, supervisor, Postgres, Caddy and optional", verify,
                      "verify-release.sh's header no longer names all five verified images")
        self.assertIn("Laya runtime (togavsu-laya)", verify,
                      "verify-release.sh's header no longer names the optional runtime")

    def test_recorder_verifies_five_images_and_says_five(self):
        source = RECORDER.read_text(encoding="utf-8")
        block = re.search(r"SERVICES = \{([^}]+)\}", source, re.S)
        services = re.findall(r'"([a-z-]+)":\s*"(togavsu-[a-z-]+)"', block.group(1))
        self.assertEqual({image for _, image in services}, set(core_images()),
                         "the recorder's service map drifted from CORE_IMAGES")
        self.assertIn("the five images", source)
        self.assertNotIn("three images", source)

    def test_install_guide_runs_five_verify_commands_and_says_five(self):
        text = INSTALL.read_text(encoding="utf-8")
        commands = [line for line in text.splitlines() if "cosign verify --key deploy/release/cosign.pub" in line]
        self.assertEqual(len(commands), 5, INSTALL)
        covered = {image for line in commands for image in core_images() if image in line}
        self.assertEqual(covered, set(core_images()), "the install guide's verify commands drifted from CORE_IMAGES")
        self.assertIn("all five checks pass", text)
        self.assertNotIn("all three checks", text)

    def test_release_record_describes_five_images_not_three(self):
        text = RELEASE_DOC.read_text(encoding="utf-8")
        for current in ("all five signatures", "five verified digests", "all five digests",
                        "all 23 release images", "all 23 image digests", "23 image references"):
            self.assertIn(current, text)
        for stale in ("all three signatures", "three verified digests", "all three digests",
                      "21 image references"):
            self.assertNotIn(stale, text)
        total = len(core_images()) + len(module_ids())
        self.assertEqual(total, 23)
        self.assertIn(f"all {total} release images", text)
        self.assertIn(f"{total} image references", text)
        for image in ("togavsu-postgres:<tag>", "togavsu-caddy:<tag>"):
            self.assertIn(image, text, "the release record no longer names every pushed image")

    def test_setup_skill_checks_five_images(self):
        skill = SKILL.read_text(encoding="utf-8")
        self.assertIn('[ "$n" -eq 5 ]', skill)
        self.assertIn("EXPECTED 5 SIGNED IMAGES", skill)
        checked = re.search(r"togavsu-\(([^)]+)\)", skill)
        self.assertEqual(sorted(checked.group(1).split("|")),
                         sorted(image.removeprefix("togavsu-") for image in core_images()))
        self.assertIn("core, supervisor, Postgres, Caddy, and Laya", skill)
        self.assertGreaterEqual(skill.count("core, supervisor, Postgres, Caddy, and optional Laya runtime"), 2)


class CosignVersionDrift(unittest.TestCase):
    def test_everything_pins_the_same_cosign_version(self):
        pinned = None
        for workflow in (ACCEPTANCE_WORKFLOW, MODULE_RELEASE_WORKFLOW):
            found = re.search(r"COSIGN_VERSION: (v[0-9]+\.[0-9]+\.[0-9]+)", workflow.read_text(encoding="utf-8"))
            self.assertIsNotNone(found, workflow)
            if pinned is None:
                pinned = found.group(1)
            self.assertEqual(found.group(1), pinned, f"{workflow} pins a different cosign")
        self.assertIsNotNone(pinned)
        self.assertEqual(set(re.findall(r"v[0-9]+\.[0-9]+\.[0-9]+", PINNED_COSIGN.read_text(encoding="utf-8"))),
                         {pinned}, "pinned_cosign.py no longer matches the workflow pin")
        for path in (RELEASE_DOC, SKILL, INSTALL):
            cited = re.findall(r"[Cc]osign (v[0-9]+\.[0-9]+\.[0-9]+)", path.read_text(encoding="utf-8"))
            for version in cited:
                self.assertEqual(version, pinned, f"{path} cites a stale cosign version")
        self.assertTrue(re.findall(r"[Cc]osign " + re.escape(pinned), RELEASE_DOC.read_text(encoding="utf-8")))
        skill_images = re.findall(r"cosign/cosign:(v[0-9]+\.[0-9]+\.[0-9]+)@", SKILL.read_text(encoding="utf-8"))
        self.assertEqual(skill_images, [pinned], "the setup skill's cosign image drifted from the pin")


if __name__ == "__main__":
    unittest.main()
