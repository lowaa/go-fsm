#!/usr/bin/env bash
# Coverage of both Go modules, ratcheted against each module's
# quality_baseline/coverage.txt: a package or the total may not fall more
# than 0.1 points below its baseline, and a new package needs 80%.
#
#   ./quality.sh                 check: fails on any regression
#   ./quality.sh --prune         after an improvement: tighten the baselines
#   ./quality.sh --rebaseline    rewrite them; deliberate, so its commit says why
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"
# shellcheck source=SCRIPTDIR/tools/lib.sh
. tools/lib.sh

mode=check
case "${1:-}" in
  "") ;;
  --prune | --rebaseline) mode="${1#--}" ;;
  *)
    echo "usage: quality.sh [--prune|--rebaseline]" >&2
    exit 2
    ;;
esac

tools_build
export GOWORK=off
tmp="$(mktemp -d)"
trap 'rm -rf "${tmp}"' EXIT

failed=()
for mod in "${GO_MODULES[@]}"; do
  name="$(basename "${mod}")"
  echo "== ${name}: coverage" >&2
  # -coverpkg credits every package with what any package's tests reach, so
  # a package without tests of its own still counts. -count=1, as a cached
  # result replays without coverage of the code it ran.
  #
  # The prototypes are compile-only stubs, whose coverage means nothing.
  mapfile -t pkgs < <(cd "${mod}" && go list ./... | grep -v '/prototypes\(/\|$\)' || true)
  if ((${#pkgs[@]} == 0)); then
    echo "quality.sh: ${name}: no packages to measure yet" >&2
    continue
  fi
  printf -v coverpkg '%s,' "${pkgs[@]}"
  coverpkg="${coverpkg%,}"
  (cd "${mod}" && go test -race -count=1 -coverpkg="${coverpkg}" -coverprofile="${tmp}/${name}.out" "${pkgs[@]}" > "${tmp}/${name}.log") || {
    cat "${tmp}/${name}.log" >&2
    echo "quality.sh: ${name}: the tests failed, so coverage means nothing" >&2
    exit 1
  }
  rc=0
  "${TOOLS_BIN}/ratchet" coverage --module "${mod}" --baseline "${mod}/quality_baseline/coverage.txt" \
    --mode "${mode}" --profile "${tmp}/${name}.out" || rc=$?
  case "${rc}" in
    0) ;;
    1) failed+=("${name}") ;;
    *) exit "${rc}" ;;
  esac
done

if ((${#failed[@]})); then
  echo "quality.sh: coverage regressed in: ${failed[*]}" >&2
  exit 1
fi
