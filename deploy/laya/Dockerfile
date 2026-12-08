# Togavsu category model service (Doc Tender). Build with the model staged first:
#   sh deploy/laya/stage-model.sh <model folder>
#   docker build -f deploy/laya/Dockerfile -t togavsu-laya:local deploy/laya
# The default build runs on the processor. For an NVIDIA graphics card, build with
#   --build-arg TORCH_INDEX=https://download.pytorch.org/whl/cu124
# (compose.gpu.yaml does this) and LAYA_DEVICE=auto uses the card when it is there.
FROM python:3.12-slim

ARG TORCH_INDEX=https://download.pytorch.org/whl/cpu
RUN pip install --no-cache-dir --index-url ${TORCH_INDEX} torch==2.5.1 \
 && pip install --no-cache-dir laya==0.3.26 "transformers>=4.48,<5" "safetensors>=0.4"

RUN useradd --uid 65532 --no-create-home --shell /usr/sbin/nologin laya \
 && mkdir -p /opt/laya/model /var/lib/togavsu-laya \
 && chown 65532:65532 /var/lib/togavsu-laya

COPY server.py train.py question.json /opt/laya/
COPY model/ /opt/laya/model/

ENV LAYA_MODEL_DIR=/opt/laya/model \
    LAYA_DEVICE=auto \
    LAYA_PORT=8000 \
    HF_HUB_OFFLINE=1 \
    TRANSFORMERS_OFFLINE=1 \
    PYTHONUNBUFFERED=1

USER 65532:65532
EXPOSE 8000
HEALTHCHECK --interval=30s --timeout=5s --start-period=120s --retries=3 \
  CMD python -c "import urllib.request,sys; sys.exit(0 if urllib.request.urlopen('http://127.0.0.1:8000/health').status == 200 else 1)"
CMD ["python", "/opt/laya/server.py"]
