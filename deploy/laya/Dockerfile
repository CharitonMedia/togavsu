# Togavsu category model service (Doc Tender). Build with the model staged first:
#   sh deploy/laya/stage-model.sh <model folder>
#   docker build -f deploy/laya/Dockerfile -t togavsu-laya:local deploy/laya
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

# model.sha256 is written by stage-model.sh; when it is there the build checks every
# staged file against it, so a damaged or swapped weight file stops the build.
COPY server.py train.py question.json model.sha256* /opt/laya/
COPY LICENSE NOTICE /usr/share/licenses/togavsu/
COPY model/ /opt/laya/model/
RUN if [ -f /opt/laya/model.sha256 ]; then cd /opt/laya/model && sha256sum -c --quiet /opt/laya/model.sha256; fi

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
