#!/bin/sh
# Resolve the public GitHub tag, peeling an annotated tag to the commit it identifies.
set -eu
tag=${1:?release tag required}
ref=refs/tags/$tag
refs=$(git ls-remote --exit-code https://github.com/CharitonMedia/togavsu.git "$ref" "$ref^{}")
printf '%s\n' "$refs" | awk -v ref="$ref" '
    $2 == ref { direct = $1 }
    $2 == ref "^{}" { peeled = $1 }
    END { if (peeled) print peeled; else if (direct) print direct; else exit 1 }
'
