#!/usr/bin/env bash
set -euo pipefail
root="$PWD"
build="$RUNNER_TEMP/sms-pr317"
mkdir -p "$build"
echo "Candidate code: 6d3c90f40db6338cfcce11643b8ba0c9d8b7aa00"
checkout() {
  git init -q "$build/$1"
  git -C "$build/$1" fetch -q --depth 1 "$2" "$3"
  git -C "$build/$1" checkout -q --detach FETCH_HEAD
  git -C "$build/$1" log -1 --oneline
}
checkout baseline https://github.com/CharitonMedia/togavsu.git 88fc32c9648b3ce21bc5af9089325073651a30ff
checkout texting https://github.com/CharitonMedia/togavsu-texting.git 5667658baade44c747ebe6df294d0ec2c9041970
checkout signing https://github.com/CharitonMedia/togavsu-lawpay-docuseal.git a6bae47ef5a76c8b8e227d7ad7bebbfa1058a6fe
go build -o "$build/candidate" ./cmd/pr317-sms-upgrade
export SMS_CANDIDATE="$build/candidate"
cd "$build/signing"
go mod edit -replace "github.com/CharitonMedia/togavsu=$build/baseline"
go mod edit -require "github.com/CharitonMedia/togavsu-texting@v0.0.0"
go mod edit -replace "github.com/CharitonMedia/togavsu-texting=$build/texting"
cp "$root/scripts/verify/pr317-live-sms.go.txt" acceptance/live_core_upgrade_pg_test.go
python3 - <<'PY'
from pathlib import Path
p=Path('acceptance/env_pg_test.go')
s=p.read_text().replace('base  string', 'base string\n upgradeURL string', 1)
key='\treturn http.DefaultTransport.RoundTrip(r)\n}\n\n// failNext'
assert key in s
s=s.replace(key, '\tif c.upgradeURL != "" {\n clone := r.Clone(r.Context())\n target, err := url.Parse(c.upgradeURL)\n if err != nil { return nil, err }\n clone.URL.Scheme, clone.URL.Host = target.Scheme, target.Host\n clone.Host = target.Host\n return http.DefaultTransport.RoundTrip(clone)\n }\n'+key, 1)
p.write_text(s)
PY
go test -mod=mod -count=1 -v ./acceptance -run '^TestLiveCoreSMSUpgrade317$'
