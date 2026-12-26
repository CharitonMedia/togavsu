# Optional Doc Tender category runtime. Supply an authorized model at runtime via a bind mount.
# The default build runs on the processor. For an NVIDIA graphics card, build with
#   --build-arg TORCH_INDEX=https://download.pytorch.org/whl/cu132
# (compose.gpu.yaml does this) and LAYA_DEVICE=auto uses the card when it is there.
ARG UBUNTU_IMAGE=ubuntu:26.04@sha256:6a06111c3b0a8600feadb270aec771dc239bf407b25625f93f44ab00e11f4d3c

# Build stage: Ubuntu's Python 3.14 and a virtual environment. pip lives only here.
FROM ${UBUNTU_IMAGE} AS python-env
ARG TORCH_INDEX=https://download.pytorch.org/whl/cpu
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update \
 && apt-get upgrade -y \
 && apt-get install -y --no-install-recommends ca-certificates python3 python3-venv \
 && rm -rf /var/lib/apt/lists/*
COPY requirements.txt /tmp/requirements.txt
# torch comes from TORCH_INDEX, which decides processor or graphics-card wheels. Everything
# else is pinned in requirements.txt and comes from PyPI. pip and setuptools are removed
# afterwards, so the environment the final image copies holds neither.
RUN python3 -m venv /opt/venv \
 && /opt/venv/bin/pip install --no-cache-dir --index-url ${TORCH_INDEX} torch==2.16.0 \
 && /opt/venv/bin/pip install --no-cache-dir -r /tmp/requirements.txt \
 && /opt/venv/bin/pip check \
 && /opt/venv/bin/pip uninstall -y setuptools pip \
 && ! /opt/venv/bin/python -c 'import pip' 2>/dev/null \
 && ! /opt/venv/bin/python -c 'import setuptools' 2>/dev/null \
 && find /opt/venv -depth -type d -name __pycache__ -exec rm -rf {} +

FROM ${UBUNTU_IMAGE}
ENV DEBIAN_FRONTEND=noninteractive
# Only the Python runtime is installed. Nothing in Togavsu uses pebble.
RUN apt-get update \
 && apt-get upgrade -y \
 && apt-get install -y --no-install-recommends python3 \
 && rm -rf /var/lib/apt/lists/* \
 && rm -f /usr/bin/pebble \
 && useradd --uid 65532 --no-create-home --shell /usr/sbin/nologin laya \
 && mkdir -p /opt/laya/model /var/lib/togavsu-laya \
 && chown 65532:65532 /var/lib/togavsu-laya

COPY --from=python-env /opt/venv /opt/venv
ENV PATH=/opt/venv/bin:$PATH

COPY server.py train.py question.json /opt/laya/
COPY LICENSE NOTICE THIRD-PARTY-NOTICES.md /usr/share/licenses/togavsu/
RUN dpkg-query -W -f='${binary:Package}\t${Version}\t${Architecture}\t${source:Package}\t${source:Version}\n' > /usr/share/licenses/togavsu/sbom-packages.txt \
 && python -B -c 'import importlib.metadata as m, json, platform, sys; payload = {"python": {"implementation": platform.python_implementation(), "version": platform.python_version(), "full_version": sys.version, "executable": sys.executable, "machine": platform.machine(), "license": "PSF-2.0"}, "packages": sorted([{"name": d.metadata.get("Name") or "", "version": d.version, "license": d.metadata.get("License") or d.metadata.get("License-Expression") or "", "home_page": d.metadata.get("Home-page") or ""} for d in m.distributions()], key=lambda r: r["name"].lower())}; open("/usr/share/licenses/togavsu/sbom-python.json", "w", encoding="utf-8").write(json.dumps(payload, indent=2) + "\n")'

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
