"""Validate setup metadata, never product acceptance."""
import json
from pathlib import Path

root = Path(__file__).resolve().parents[1]
plan = json.loads((root / "docs/build/tasks.json").read_text())
acceptance = json.loads((root / "docs/build/acceptance.json").read_text())
ids = {x["id"] for x in acceptance}
assert len(ids) == len(acceptance) == 52
prd = (root / "togavsu-core-prd.md").read_text()
MODULES = ("documents", "email", "client-portal", "lawpay-docuseal", "quickbooks")
rows = [s[2:] for s in prd.split("## 12. Acceptance criteria")[1].splitlines() if s.startswith("- ")]
assert rows == [x["requirement"] for x in acceptance], "Acceptance index drift"
# Batch 2 criteria (CU2, IMP, MKT) come from the approved copy in docs/modules/CORE-CHANGES-2.md.
import re
changes2 = (root / "docs/modules/CORE-CHANGES-2.md").read_text()
acceptance2 = json.loads((root / "docs/build/acceptance-batch2.json").read_text())
rows2 = [{"id": i, "requirement": r} for i, r in re.findall(r"^((?:CU2|IMP|MKT)-\d\d) (.+)$", changes2, re.M)]
assert rows2 == acceptance2 and len(rows2) == 31, "Batch 2 acceptance index drift"
ids = ids | {x["id"] for x in acceptance2}
# LawPay criteria come from their own block in core PRD section 8.23.
lawpay = prd.split("### 8.23 LawPay card payments", 1)[1].split("## 9. Module interface", 1)[0]
acceptance_lawpay = json.loads((root / "docs/build/acceptance-lawpay.json").read_text())
rows_lawpay = [{"id": i, "requirement": r} for i, r in re.findall(r"^(LAW-\d\d) (.+)$", lawpay, re.M)]
assert rows_lawpay == acceptance_lawpay and rows_lawpay, "LawPay acceptance index drift"
assert len({x["id"] for x in acceptance_lawpay}) == len(acceptance_lawpay), "Duplicate LawPay acceptance ids"
ids = ids | {x["id"] for x in acceptance_lawpay}
# Alpha release criteria come from core PRD section 11.1.
release = prd.split("### 11.1 Alpha release pipeline", 1)[1].split("## 12. Acceptance criteria", 1)[0]
acceptance_release = json.loads((root / "docs/build/acceptance-release.json").read_text())
rows_release = [{"id": i, "requirement": r} for i, r in re.findall(r"^(REL-\d\d) (.+)$", release, re.M)]
assert rows_release == acceptance_release and rows_release, "Release acceptance index drift"
assert len({x["id"] for x in acceptance_release}) == len(acceptance_release), "Duplicate release acceptance ids"
ids = ids | {x["id"] for x in acceptance_release}
# Batch 3 core criteria (CU3, PLN, CAL, TRC, B3-ALL, B3-INT) come from the approved batch 3 PRD. Its module
# criteria (MOD-*) are measured in the module repositories and are not indexed here.
prd3 = (root / "togavsu-features-batch3-prd.md").read_text()
acceptance3 = json.loads((root / "docs/build/acceptance-batch3.json").read_text())
rows3 = [{"id": i, "requirement": r} for i, r in re.findall(r"^- \*\*((?:CU3|PLN|CAL|TRC|B3-ALL|B3-INT)-\d\d)\*\* (.+)$", prd3, re.M)]
assert rows3 == acceptance3 and len(rows3) == 54, "Batch 3 acceptance index drift"
assert len({x["id"] for x in acceptance3}) == len(acceptance3), "Duplicate batch 3 acceptance ids"
ids = ids | {x["id"] for x in acceptance3}
# File record criteria (REC) come from Patrick's Dec 9 decision record; the batch 3 PRD has no section for them.
records = (root / "docs/decisions/2026-12-09-filed-text-records.md").read_text()
acceptance_records = json.loads((root / "docs/build/acceptance-records.json").read_text())
rows_records = [{"id": i, "requirement": r} for i, r in re.findall(r"^(REC-\d\d) (.+)$", records, re.M)]
assert rows_records == acceptance_records and len(rows_records) == 4, "File record acceptance index drift"
ids = ids | {x["id"] for x in acceptance_records}
# Batch 3 module assignments are reviewed by the Module checkpoint workflow; each must name the module repository,
# real batch 3 PRD sections and real module criteria.
module3 = json.loads((root / "docs/build/module-tasks-batch3.json").read_text())["tasks"]
heads3 = set(re.findall(r"^### (\d+\.\d+) ", prd3, re.M))
mod_ids3 = set(re.findall(r"^- \*\*(MOD-[A-Z]+-\d\d)\*\* ", prd3, re.M))
assert len({t["id"] for t in module3}) == len(module3), "Duplicate batch 3 module assignment ids"
for t in module3:
    assert re.fullmatch(r"b3-[a-z0-9-]+", t["id"]) and t["id"] not in {x["id"] for x in plan["tasks"]}, t["id"]
    assert re.fullmatch(r"CharitonMedia/togavsu-[a-z0-9-]+", t["repo"]), t["id"]
    if t.get("module_prd"):
        # A module rebuilt under its own approved PRD (Discovery 2) names that file in the module repository
        # and that PRD's criteria instead of batch 3 sections.
        assert re.fullmatch(r"docs/[A-Za-z0-9._/-]+\.md", t["module_prd"]) and ".." not in t["module_prd"] and not t["batch3_sections"], t["id"]
        assert t["acceptance_ids"] and all(re.fullmatch(r"MOD-[A-Z]+-\d\d", a) for a in t["acceptance_ids"]), t["id"]
        continue
    assert t["batch3_sections"] and set(t["batch3_sections"]) <= heads3, t["id"]
    assert t["acceptance_ids"] and set(t["acceptance_ids"]) <= mod_ids3, t["id"]
# Layout module assignments are reviewed by the same Module checkpoint workflow; each names the module
# repository, real core PRD sections and real core criteria, and no id is shared with batch 3 or the plan.
module_layouts = json.loads((root / "docs/build/module-tasks-layouts.json").read_text())["tasks"]
core_heads = set(re.findall(r"^### (\d+\.\d+) ", prd, re.M))
assert len({t["id"] for t in module_layouts}) == len(module_layouts), "Duplicate layout module assignment ids"
for t in module_layouts:
    assert re.fullmatch(r"lay-[a-z0-9-]+", t["id"]) and t["id"] not in {x["id"] for x in plan["tasks"]} | {x["id"] for x in module3}, t["id"]
    assert re.fullmatch(r"CharitonMedia/togavsu-[a-z0-9-]+", t["repo"]), t["id"]
    assert t["core_sections"] and set(t["core_sections"]) <= core_heads, t["id"]
    assert t["acceptance_ids"] and set(t["acceptance_ids"]) <= {x["id"] for x in acceptance}, t["id"]
tasks = {t["id"]: t for t in plan["tasks"]}
assert len(tasks) == len(plan["tasks"])
for t in tasks.values():
    assert set(t["depends_on"]) <= tasks.keys()
    assert set(t["acceptance_ids"]) <= ids
    assert t["owned_paths"] and t["prompt"] and t["prd_sections"]
    visiting = set()
    def walk(key):
        assert key not in visiting, "Task dependency cycle"
        visiting.add(key)
        for dep in tasks[key]["depends_on"]:
            walk(dep)
        visiting.remove(key)
    walk(t["id"])
initial = [t for t in tasks.values() if t["wave"] == "bootstrap"]
assert len(initial) == plan["max_implementation_agents"] == 4
for i, a in enumerate(initial):
    for b in initial[i+1:]:
        for x in a["owned_paths"]:
            for y in b["owned_paths"]:
                assert x != y and not x.startswith(y.rstrip("/") + "/") and not y.startswith(x.rstrip("/") + "/"), (a["id"],b["id"],x,y)
assert set.union(*(set(t["acceptance_ids"]) for t in tasks.values())) == ids
# The controller plan and tasks.json are the same assignments; agents and reviewers read tasks.json.
controller = json.loads((root / "docs/build/controller-plan.json").read_text())
assert controller["tasks"] == plan["tasks"], "controller-plan.json and tasks.json assignments differ"
assert controller["max_implementation_agents"] <= 4, "At most four implementation agents"
# Implementation lanes that can run at once own disjoint paths. A broader path may give up a
# narrower one through excluded_paths; the excluded file then belongs to the other lane only.
from fnmatch import fnmatch
def overlaps(a, b):
    for x in a["owned_paths"]:
        for y in b["owned_paths"]:
            if x == y:
                return (x, y)
            for wide, narrow, owner in ((x, y, a), (y, x, b)):
                if narrow.startswith(wide.rstrip("/") + "/"):
                    if not any(fnmatch(narrow, g) for g in owner.get("excluded_paths", [])):
                        return (x, y)
    return None
lanes = [t for t in tasks.values() if t["wave"] not in ("bootstrap", "integration", "release")]
for i, a in enumerate(lanes):
    for b in lanes[i+1:]:
        if a["wave"] == b["wave"]:
            hit = overlaps(a, b)
            assert not hit, (a["id"], b["id"]) + hit
# Module tasks name sections of the approved initial modules PRD, and those sections exist.
mprd = (root / "togavsu-initial-modules-prd.md").read_text()
headings = set(re.findall(r"^#{2,3} (\d+(?:\.\d+)?)\. ", mprd, re.M)) | set(re.findall(r"^### (\d+\.\d+) ", mprd, re.M))
for t in tasks.values():
    for s in t.get("module_prd_sections", []):
        assert s in headings, (t["id"], "unknown modules PRD section", s)
headings2 = set(re.findall(r"^#{2,3} (\d+(?:\.\d+)?)\.? ", changes2, re.M))
for t in tasks.values():
    for s in t.get("batch2_sections", []):
        assert s in headings2, (t["id"], "unknown CORE-CHANGES-2.md section", s)
headings3 = set(re.findall(r"^#{2,3} (\d+(?:\.\d+)?)\.? ", prd3, re.M))
for t in tasks.values():
    for s in t.get("batch3_sections", []):
        assert s in headings3, (t["id"], "unknown batch 3 PRD section", s)
# The batch2 controller instance drives a subset of these assignments on the batch2 branch.
batch2 = json.loads((root / "docs/build/batch2-plan.json").read_text())
assert batch2["base_branch"] == "batch2"
assert {k: v for k, v in batch2.items() if k not in ("tasks", "base_branch", "held_tasks")} == {k: v for k, v in controller.items() if k not in ("tasks", "held_tasks")}, "batch2 plan settings differ"
b2 = {t["id"]: t for t in batch2["tasks"]}
assert b2 and all(tasks.get(k) == t for k, t in b2.items()), "batch2 plan assignments differ from tasks.json"
assert all(set(t["depends_on"]) <= b2.keys() for t in b2.values()), "batch2 plan depends outside itself"
assert set(batch2["held_tasks"]) <= b2.keys()
for p in ["AGENTS.md","docs/build/AGENTS.md","docs/build/WORKFLOW.md","docs/build/review.schema.json","docs/build/prompts/codex-review.md","PONYTAIL-DEBT.md",
          "togavsu-initial-modules-prd.md","docs/modules/CORE-CHANGES.md", "docs/modules/CORE-CHANGES-2.md", "togavsu-features-batch3-prd.md",
          "docs/build/acceptance-batch2.json", "docs/build/acceptance-lawpay.json", "docs/build/acceptance-release.json", "docs/build/acceptance-batch3.json",
          "docs/build/prompts/module-review.md", "docs/build/module-tasks-batch3.json", "docs/build/module-tasks-layouts.json", ".github/workflows/module-checkpoint.yml", "scripts/module_review_docs.py",
          "docs/decisions/2026-12-04-alpha-release-pipeline.md", "docs/decisions/2026-12-06-marketplace-safety.md", "docs/decisions/2026-12-08-doc-tender-rebuild.md", "docs/build/batch2-plan.json",
          "docs/decisions/2026-12-09-filed-text-records.md", "docs/build/acceptance-records.json",
          "docs/decisions/2026-12-11-failed-update-after-start.md"] + ["docs/modules/" + m + "/SPEC.md" for m in MODULES]:
    assert (root / p).is_file(), p
print(f"PASS: 52 core, 31 batch 2, 54 batch 3, {len(acceptance_records)} file record, {len(acceptance_lawpay)} LawPay and {len(acceptance_release)} release criteria indexed, batch2 plan matches, dependency graph valid, four disjoint bootstrap assignments, controller plan matches tasks.json, parallel lanes disjoint, module and batch 3 PRD sections exist. Product acceptance pending.")
