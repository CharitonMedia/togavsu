"""Control-only entrypoint. The cursor-cloud backend needs the existing Cursor key here. The cursor-tag,
cursor and claude-actions backends need none to launch: cursor-tag tags Cursor's GitHub app on the lane's pull
request, and lane jobs read the repository's Cursor key or Max sign-in secret; the key still loads when present so
Cloud Agents launched earlier are observed to the end."""
import json
import os
from pathlib import Path
import runpy
import sys

plan = sys.argv[sys.argv.index("--plan") + 1] if "--plan" in sys.argv[:-1] else None
backend = json.loads(Path(plan).read_text()).get("worker_backend", "cursor") if plan else "cursor"
env_file = Path(os.environ.get("TOGAVSU_CONTROLLER_ENV", Path.home() / ".env"))
if env_file.exists():
    for line in env_file.read_text().splitlines():
        key, sep, value = line.partition("=")
        key = key.strip().removeprefix("export ").strip()
        if sep and key in {"CURSOR_API_KEY", "TOGAVSU_ALERT_EMAIL"} and key not in os.environ:
            os.environ[key] = value.strip().strip("\"'")
# Alert mail uses the SMTP settings the build server's Doc Tender report already sends with, in its file order.
# Only SMTP_* keys are read; the process environment wins.
for smtp_file in (Path("/mnt/claude-workspace/.env"), Path("/mnt/claude-workspace/nolan-pms/nolan-pms-unified-prod/.env.local")):
    if smtp_file.exists():
        for line in smtp_file.read_text().splitlines():
            key, sep, value = line.partition("=")
            key = key.strip().removeprefix("export ").strip()
            if sep and key in {"SMTP_HOST", "SMTP_PORT", "SMTP_USER", "SMTP_PASS"} and key not in os.environ:
                os.environ[key] = value.strip().strip("\"'")
if backend == "cursor-cloud" and not os.environ.get("CURSOR_API_KEY"):
    raise SystemExit("Cursor control credential unavailable")
script = Path(__file__).resolve().with_name("build_controller.py")
sys.argv[0] = str(script)
runpy.run_path(str(script), run_name="__main__")
