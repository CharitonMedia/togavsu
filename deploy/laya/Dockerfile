# Optional Doc Tender category runtime. Supply an authorized model at runtime via a bind mount.
# The default build runs on the processor. For an NVIDIA graphics card, build with
#   --build-arg TORCH_INDEX=https://download.pytorch.org/whl/cu124
# (compose.gpu.yaml does this) and LAYA_DEVICE=auto uses the card when it is there.
FROM python:3.12-slim

ARG TORCH_INDEX=https://download.pytorch.org/whl/cpu
RUN pip install --no-cache-dir --index-url ${TORCH_INDEX} torch==2.5.1 \
 && pip install --no-cache-dir laya==0.3.26 transformers==4.57.6 tokenizers==0.22.2 safetensors==0.8.0

RUN useradd --uid 65532 --no-create-home --shell /usr/sbin/nologin laya \
 && mkdir -p /opt/laya/model /var/lib/togavsu-laya \
 && chown 65532:65532 /var/lib/togavsu-laya

COPY server.py train.py question.json /opt/laya/
COPY LICENSE NOTICE THIRD-PARTY-NOTICES.md /usr/share/licenses/togavsu/
RUN dpkg-query -W -f='${binary:Package}\t${Version}\t${Architecture}\t${source:Package}\t${source:Version}\n' > /usr/share/licenses/togavsu/sbom-debian.txt \
 && python -c 'import importlib.metadata as m, json, platform, sys; payload = {"python": {"implementation": platform.python_implementation(), "version": platform.python_version(), "full_version": sys.version, "executable": sys.executable, "machine": platform.machine(), "license": "PSF-2.0"}, "packages": sorted([{"name": d.metadata.get("Name") or "", "version": d.version, "license": d.metadata.get("License") or d.metadata.get("License-Expression") or "", "home_page": d.metadata.get("Home-page") or ""} for d in m.distributions()], key=lambda r: r["name"].lower())}; open("/usr/share/licenses/togavsu/sbom-python.json", "w", encoding="utf-8").write(json.dumps(payload, indent=2) + "\n")'

ENV LAYA_MODEL_DIR=/opt/laya/model \
    LAYA_DEVICE=auto \
    LAYA_PORT=8000 \
    HF_HUB_OFFLINE=1 \
    TRANSFORMERS_OFFLINE=1 \
    PYTHONUNBUFFERED=1

USER 65532:65532
EXPOSE 8000
# Up means the service answers. /health says whether a model is loaded; without one,
# Doc Tender asks the language model for every category.
HEALTHCHECK --interval=30s --timeout=5s --start-period=120s --retries=3 \
  CMD python -c "import urllib.request,sys; sys.exit(0 if urllib.request.urlopen('http://127.0.0.1:8000/live').status == 200 else 1)"
CMD ["python", "/opt/laya/server.py"]
