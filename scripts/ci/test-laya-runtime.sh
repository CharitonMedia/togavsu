#!/usr/bin/env bash
# Hosted CI: test the published Dockerfile without downloading or using model weights.
set -euo pipefail
root=$(cd -- "$(dirname -- "$0")/../.." && pwd)
work=$(mktemp -d)
suffix=${work##*.}
name=togavsu-laya-fixture-${suffix,,}
image=$name:local
cleanup() {
  docker rm -f "$name" >/dev/null 2>&1 || :
  docker image rm "$image" >/dev/null 2>&1 || :
  rm -rf -- "$work"
}
trap cleanup EXIT

# An accidentally staged model must not get copied into the image.
cp -r "$root/deploy/laya" "$work/context"
mkdir -p "$work/context/model"
printf 'synthetic build-context sentinel\n' > "$work/context/model/model.safetensors"
docker build -t "$image" "$work/context"

# Verify embedded exact-image SBOM, notices, written source offer, and zero staged model weights.
docker run --rm -i --network none --entrypoint python "$image" - <<'PY'
import importlib.util
import json
import re
import shutil
import sys
from pathlib import Path

lic = Path("/usr/share/licenses/togavsu")
for name in ("LICENSE", "NOTICE", "THIRD-PARTY-NOTICES.md", "sbom-packages.txt", "sbom-python.json"):
    p = lic / name
    assert p.is_file() and p.stat().st_size > 0, f"missing or empty {p}"
sbom = json.loads((lic / "sbom-python.json").read_text(encoding="utf-8"))
py = sbom["python"]
assert py["implementation"] == "CPython", f"unexpected python implementation: {py}"
assert py["version"].startswith("3.14."), f"unexpected python version: {py}"
assert py["full_version"] and py["executable"] and py["license"] == "PSF-2.0", f"incomplete python runtime metadata: {py}"
pkgs = {row["name"].lower(): row["version"] for row in sbom["packages"]}
for req in ("torch", "laya", "transformers", "tokenizers", "safetensors"):
    assert pkgs.get(req), f"missing {req} in sbom-python.json"
os_pkgs = {line.split("\t", 1)[0].split(":", 1)[0] for line in (lic / "sbom-packages.txt").read_text(encoding="utf-8").splitlines() if line.strip()}
assert "libc6" in os_pkgs, "missing libc6 in sbom-packages.txt"
assert "python3.14" in os_pkgs, "missing python3.14 in sbom-packages.txt"

# Ubuntu 26.04, and nothing that installs or builds software.
release = dict(line.split("=", 1) for line in Path("/etc/os-release").read_text(encoding="utf-8").splitlines() if "=" in line)
assert release["ID"] == "ubuntu" and release["VERSION_ID"].strip('"') == "26.04", f"unexpected base: {release}"
assert sys.prefix == "/opt/venv" and sys.prefix != sys.base_prefix, f"not running from the virtual environment: {sys.prefix}"
for tool in ("pip", "setuptools", "wheel"):
    assert tool not in pkgs, f"{tool} is installed in the image"
    assert importlib.util.find_spec(tool) is None, f"{tool} can be imported in the image"
for tool in ("pip", "pip3", "gcc", "cc", "g++", "make", "cmake", "rustc", "cargo", "pebble"):
    assert shutil.which(tool) is None, f"{tool} is in the image"
assert not Path("/usr/bin/pebble").exists(), "/usr/bin/pebble is in the image"
unwanted = sorted(p for p in os_pkgs if p in {"python3-pip", "python3-setuptools", "python3-wheel", "python3-venv", "python3-dev", "build-essential", "make", "dpkg-dev"} or re.fullmatch(r"(gcc|g\+\+|cpp)(-\d+)?|python3\.\d+-(venv|dev)|lib.*-dev", p))
assert not unwanted, f"build or install tools in the image: {unwanted}"
notices = (lic / "THIRD-PARTY-NOTICES.md").read_text(encoding="utf-8")
for snippet in ("Corresponding Source Offer", "three (3) years", "GPL/LGPL", "sbom-packages.txt", "sbom-python.json", "no trained model weights"):
    assert snippet in notices, f"missing required notice/source-offer text: {snippet}"
model_dir = Path("/opt/laya/model")
assert list(model_dir.iterdir()) == [], f"unexpected files in /opt/laya/model: {list(model_dir.iterdir())}"
print(f"PASS laya provenance: Ubuntu {release['VERSION_ID']}, CPython {py['version']}, {len(pkgs)} python packages, no pip/setuptools/build tools, notices/source-offer/SBOMs present, /opt/laya/model empty")
PY

check() {
  docker exec -i "$name" python - "$1" <<'PY'
import json
import math
import sys
import time
from urllib.error import HTTPError, URLError
from urllib.request import Request, urlopen

expect_model = sys.argv[1] == "mounted"
url = "http://127.0.0.1:8000"
deadline = time.monotonic() + 30
while True:
    try:
        with urlopen(url + "/live", timeout=1) as live:
            assert json.load(live) == {"serving": True, "model_loaded": expect_model}
        break
    except URLError:
        if time.monotonic() >= deadline:
            raise
        time.sleep(0.25)

def request(path, data=None):
    try:
        with urlopen(Request(url + path, data=data, headers={"Content-Type": "application/json"}), timeout=5) as result:
            return result.status, json.load(result)
    except HTTPError as error:
        return error.code, json.load(error)

code, health = request("/health")
status, answer = request("/v1/categorize", b'{"name":"fixture.txt","text":"red or blue"}')
if expect_model:
    assert code == 200 and health == {"ok": True, "model": "synthetic-ci", "device": "cpu"}, health
    assert status == 200 and answer["category"] in {"red", "blue"}, answer
    assert math.isfinite(answer["confidence"]) and 0 <= answer["confidence"] <= 1, answer
    assert answer["model"] == "synthetic-ci" and answer["device"] == "cpu", answer
else:
    assert code == 503 and health["ok"] is False and "no model in" in health["error"], health
    assert status == 503 and "no model in" in answer["error"], answer
PY
}
start() {
  docker run -d --name "$name" --network none -e LAYA_DEVICE=cpu -e LAYA_THREADS=1 "$@" "$image" >/dev/null
}

# Test startup with no model and no network. If a check fails, print the service output.
start
check empty || { docker logs "$name"; exit 1; }
docker rm -f "$name" >/dev/null

# Make tiny deterministic BERT and Laya tensors from scratch. This exercises Laya's real
# local loader, not the predictive quality of a trained decision model.
mkdir "$work/weights"
docker run --rm -i --network none --user "$(id -u):$(id -g)" \
  --mount "type=bind,src=$work/weights,dst=/fixture" --entrypoint python "$image" - <<'PY'
import json
from pathlib import Path
import torch
from laya.common import build_model
from safetensors.torch import save_file
from transformers import BertConfig, BertTokenizerFast

folder = Path("/fixture")
vocab = folder / "vocab.txt"
words = ["[PAD]", "[UNK]", "[CLS]", "[SEP]", "[MASK]", "red", "blue", "or", "fixture"]
vocab.write_text("\n".join(words) + "\n")
BertTokenizerFast(vocab_file=str(vocab), model_max_length=1024).save_pretrained(folder / "tokenizer")
BertConfig(vocab_size=len(words), hidden_size=16, num_hidden_layers=1, num_attention_heads=2,
           intermediate_size=32, max_position_embeddings=1024).save_pretrained(folder / "encoder")
config = {"encoder": "local-synthetic-bert", "model_name": "synthetic-ci", "head_layers": 0}
(folder / "rl_agent_config.json").write_text(json.dumps(config))
(folder / "question.json").write_text(json.dumps({"category": {
    "type": "choice", "instructions": "red or blue",
    "criteria": {"red": "red", "blue": "blue"},
}}))
model = build_model(config, encoder_dir=str(folder / "encoder"), pretrained=False)
tensors = {key: torch.zeros_like(value) for key, value in model.state_dict().items()}
tensors["temperature"].fill_(1)
save_file(tensors, str(folder / "model.safetensors"))
PY
chmod -R a+rX "$work/weights"
start --mount "type=bind,src=$work/weights,dst=/var/lib/togavsu-laya/firm-model,readonly" \
  -e LAYA_MODEL_DIR=/var/lib/togavsu-laya/firm-model
check mounted || { docker logs "$name"; exit 1; }
docker rm -f "$name" >/dev/null

# Retrain the synthetic model offline with the shipped train.py, then serve what it wrote.
# This exercises the training code path, not the quality of the result.
mkdir "$work/train"
for n in $(seq 1 30); do
  printf '{"name":"red-%s.txt","text":"red red fixture","category":"red"}\n' "$n"
  printf '{"name":"blue-%s.txt","text":"blue blue fixture","category":"blue","corrected":true}\n' "$n"
done > "$work/train/category-training.jsonl"
docker run --rm --network none --user "$(id -u):$(id -g)" \
  --mount "type=bind,src=$work/weights,dst=/model,readonly" \
  --mount "type=bind,src=$work/train,dst=/work" --entrypoint python "$image" \
  /opt/laya/train.py --train /work/category-training.jsonl --out /work/model-new \
  --model-dir /model --epochs 1 --device cpu
for file in model.safetensors rl_agent_config.json question.json report.json tokenizer encoder; do
  [ -e "$work/train/model-new/$file" ] || { echo "retraining wrote no $file" >&2; exit 1; }
done
start --mount "type=bind,src=$work/train/model-new,dst=/var/lib/togavsu-laya/firm-model,readonly" \
  -e LAYA_MODEL_DIR=/var/lib/togavsu-laya/firm-model
check mounted || { docker logs "$name"; exit 1; }
echo "PASS: empty Laya runtime answers /live and /health and declines requests; explicit read-only synthetic model loads and categorizes offline; a retrained model loads and categorizes"
