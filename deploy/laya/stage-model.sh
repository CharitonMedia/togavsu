#!/bin/sh
# Copies the category model's files into deploy/laya/model for the image build.
# Only the files the model needs to answer are copied: the weights, the encoder and
# tokenizer settings, and the two model settings files. Training data, the training
# checkpoint and anything else in the folder stay out of the image.
#   sh deploy/laya/stage-model.sh /path/to/model-doc-categories-v4
set -eu
src=${1:?usage: stage-model.sh <model folder>}
here=$(CDPATH= cd -- "$(dirname "$0")" && pwd)
dst="$here/model"
for f in model.safetensors rl_agent_config.json checkpoint_meta.json encoder/config.json tokenizer/tokenizer.json tokenizer/tokenizer_config.json; do
  [ -f "$src/$f" ] || { echo "missing $src/$f" >&2; exit 1; }
done
rm -rf "$dst.new"
mkdir -p "$dst.new/encoder" "$dst.new/tokenizer"
cp "$src/model.safetensors" "$src/rl_agent_config.json" "$src/checkpoint_meta.json" "$dst.new/"
cp "$src/encoder/"*.json "$dst.new/encoder/"
cp "$src/tokenizer/"*.json "$dst.new/tokenizer/"
if [ -f "$src/question.json" ]; then cp "$src/question.json" "$dst.new/"; fi
cp "$here/model/README.md" "$dst.new/" 2>/dev/null || true
# The service runs as its own user, so every file must be readable by others.
chmod -R a+rX "$dst.new"
rm -rf "$dst"
mv "$dst.new" "$dst"
( cd "$dst" && find . -type f ! -name README.md | sort | xargs sha256sum ) > "$here/model.sha256"
echo "staged $(du -sh "$dst" | cut -f1) into $dst"
