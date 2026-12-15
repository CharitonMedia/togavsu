#!/bin/sh
# Resolve the public GitHub tag, peeling an annotated tag to the commit it identifies.
set -eu
tag=${1:?release tag required}
ref=refs/tags/$tag
# Avoid URL rewrites and TLS overrides from the checkout or the operator's Git config.
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
refs=$(
    cd "$scratch"
    unset GIT_DIR GIT_COMMON_DIR GIT_WORK_TREE GIT_CONFIG GIT_CONFIG_COUNT GIT_CONFIG_PARAMETERS GIT_SSL_NO_VERIFY
    export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0
    export GIT_CEILING_DIRECTORIES="$(dirname "$(pwd -P)")"
    git ls-remote --exit-code https://github.com/CharitonMedia/togavsu.git "$ref" "$ref^{}"
)
printf '%s\n' "$refs" | awk -v ref="$ref" '
    $2 == ref { direct = $1 }
    $2 == ref "^{}" { peeled = $1 }
    END { if (peeled) print peeled; else if (direct) print direct; else exit 1 }
'
