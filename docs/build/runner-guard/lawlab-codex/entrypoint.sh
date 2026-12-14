#!/bin/bash
set -euo pipefail
sudo chown runner:runner /work /codex-home
sudo chmod 700 /codex-home
sudo ln -sf /run/dind/docker.sock /var/run/docker.sock
cd /home/runner
if [ ! -f .runner ]; then
  token_file=/run/register/token
  [ -s "$token_file" ] || { echo "runner is not registered and no registration token was given"; exit 1; }
  ./config.sh --unattended --url https://github.com/CharitonMedia/togavsu \
    --token "$(cat "$token_file")" --name "$RUNNER_NAME" \
    --labels togavsu-codex-build --no-default-labels --work /work --replace
fi
exec ./run.sh
