#!/bin/sh
# Historical publishers build a checked-out tag with TOGAVSU_VERSION.
# Dev builds and isolated rehearsals leave that argument at its default.
set -eu
if [ "${1:?release version required}" != dev ] &&
   [ -f "$(dirname "$0")/LICENSE-DISTRIBUTION-HOLD" ]; then
    cat "$(dirname "$0")/LICENSE-DISTRIBUTION-HOLD" >&2
    exit 1
fi
