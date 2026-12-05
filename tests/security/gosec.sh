#!/bin/bash
# SPDX-License-Identifier: MIT
#
# Copyright (C) 2026 gilles67.
#
# Usage: tests/security/gosec.sh [OUTPUT-DIR]
#
# Runs gosec (https://github.com/securego/gosec) the way CI does:
#
# - blocking on InterGuard's own packages (OWN below): any finding fails;
# - report-only on the packages inherited from wireguard-go (INHERITED), which
#   use unsafe and raw system calls on purpose: the findings go to
#   OUTPUT-DIR/gosec-inherited.sarif (default: the current directory), and
#   only those in InterGuard's own files there fail (files whose copyright
#   line names gilles67, not WireGuard LLC, such as device/peer_tun.go).
#
# Every package must be in one of the two lists: a new package fails until it
# is added. A finding that is not a problem gets a comment on its line:
# `// #nosec G304 -- why`, rule ID and reason required (make lint checks).
#
# Needs gosec in PATH (or GOSEC=path), python3 for the SARIF file.

set -euo pipefail

GOSEC=${GOSEC:-gosec}
OUT=${1:-.}
cd "$(dirname "$0")/../.."

OWN=(. ./buildinfo/... ./cmd/... ./config/... ./hub/... ./hubctl/... ./hubstate/... ./iglog/...)
INHERITED=(./conn/... ./device/... ./ipc/... ./ratelimiter/... ./replay/... ./rwcancel/... ./tai64n/... ./tun/...)

command -v "$GOSEC" >/dev/null || {
	echo "gosec not found: go install github.com/securego/gosec/v2/cmd/gosec@VERSION (see docs/testing.md)" >&2
	exit 1
}

all=$(go list ./... | sort)
listed=$(go list "${OWN[@]}" "${INHERITED[@]}" | sort -u)
if [[ $all != "$listed" ]]; then
	echo "Packages in neither list of $0 (add them to OWN or INHERITED):" >&2
	comm -23 <(echo "$all") <(echo "$listed") >&2
	exit 1
fi

echo "== gosec, InterGuard's packages (blocking)"
"$GOSEC" -quiet "${OWN[@]}"

echo "== gosec, packages inherited from wireguard-go (report: $OUT/gosec-inherited.sarif)"
mkdir -p "$OUT"
# One run over ./..., so that the report's paths start at the repository root
# (with several package arguments, gosec makes them relative to each
# package). The root package is in it too, already checked above.
exclude=()
for p in "${OWN[@]}"; do
	[[ $p == . ]] || exclude+=("-exclude-dir=${p#./}")
done
exclude=("${exclude[@]%/...}")
"$GOSEC" -quiet -no-fail -fmt sarif -out "$OUT/gosec-inherited.sarif" "${exclude[@]}" ./... || true
[[ -s $OUT/gosec-inherited.sarif ]] || {
	echo "gosec wrote no report" >&2
	exit 1
}

# InterGuard's files in the inherited packages.
mapfile -t ours < <(git ls-files -- conn device ipc ratelimiter replay rwcancel tai64n tun | grep '\.go$' |
	xargs grep -l 'Copyright.*gilles67' | xargs grep -L 'WireGuard LLC')
python3 -I - "$OUT/gosec-inherited.sarif" "${ours[@]}" <<'EOF'
import json, sys

sarif, ours = sys.argv[1], set(sys.argv[2:])
results = [r for run in json.load(open(sarif))["runs"] for r in run.get("results", [])]
bad = 0
for r in results:
    loc = r["locations"][0]["physicalLocation"]
    path = loc["artifactLocation"]["uri"]
    if path in ours:
        bad += 1
        print(f"{path}:{loc['region']['startLine']}: {r['ruleId']}: {r['message']['text']}")
print(f"{len(results)} findings in inherited code (report only), {bad} in InterGuard's own files there")
sys.exit(1 if bad else 0)
EOF
