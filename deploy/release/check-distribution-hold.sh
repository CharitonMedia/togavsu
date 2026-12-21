#!/bin/sh
# Shared preflight for release builds, signing, and update channel publication.
set -eu
hold="$(dirname "$0")/LICENSE-DISTRIBUTION-HOLD"
if [ -f "$hold" ]; then
    cat "$hold" >&2
    exit 1
fi
