#!/usr/bin/env bash
# Mutation testing with gremlins: it changes the code one way at a time
# (`<` to `<=`, `+` to `-`, ...) and runs the package's tests, which should
# fail. A mutant they don't notice is a survivor: a line the tests run but
# don't check. Scores are ratcheted against mutation_baseline/score.txt: a
# package may not fall more than 2 points below its baseline, and a new one
# needs 80%. It's slow, so CI runs it weekly, not on pull requests.
#
#   ./mutation.sh [--prune|--rebaseline] [--packages=./a,./b]
#
# The packages come from mutation_baseline/packages.txt unless --packages
# names them. Each is a package directory relative to the module root
# (./fsm), not a pattern: gremlins mutates the whole directory tree, but with
# --coverpkg limited to the package, a subpackage's mutants would all be
# "not covered" and silently drop out. With MUTATION_REPORT_DIR set, the
# raw gremlins JSON and the output are kept there.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"
# shellcheck source=SCRIPTDIR/tools/lib.sh
. tools/lib.sh

usage() {
  echo "usage: mutation.sh [--prune|--rebaseline] [--packages=./a,./b]" >&2
  exit 2
}

mode=check packages=()
for arg in "$@"; do
  case "${arg}" in
    --prune | --rebaseline) mode="${arg#--}" ;;
    --packages=?*) IFS=, read -r -a packages <<< "${arg#--packages=}" ;;
    *) usage ;;
  esac
done
if ((${#packages[@]} == 0)); then
  mapfile -t packages < <(grep -v -e '^#' -e '^[[:space:]]*$' mutation_baseline/packages.txt || true)
fi
if ((${#packages[@]} == 0)); then
  echo "mutation.sh: no packages to mutate (mutation_baseline/packages.txt)" >&2
  exit 0
fi
for pkg in "${packages[@]}"; do
  [[ -d "${pkg}" && "${pkg}" != *...* ]] || {
    echo "mutation.sh: ${pkg} is not a package directory" >&2
    exit 2
  }
done

tools_build
out="${MUTATION_REPORT_DIR:-}"
if [[ -z "${out}" ]]; then
  out="$(mktemp -d)"
  trap 'rm -rf "${out}"' EXIT
fi
mkdir -p "${out}"

# Each mutant's tests time out at this many times the package's own test
# time. gremlins' default of 3 times out mutants on a busy machine whose
# tests would pass, and a timeout counts as caught, inflating the score.
timeout_coefficient="${MUTATION_TIMEOUT_COEFFICIENT:-10}"
workers="${MUTATION_WORKERS:-$(($(nproc) < 4 ? $(nproc) : 4))}"

reports=() n=0
for pkg in "${packages[@]}"; do
  # Numbered, as ./a.b and ./a/b would otherwise share a name.
  n=$((n + 1))
  json="${out}/${n}-$(tr '/.' '__' <<< "${pkg}").json"
  echo "== mutation: ${pkg}" >&2
  # -count=1: a cached run replays in milliseconds, which would make every
  # mutant's timeout so short that survivors time out and count as caught.
  GOWORK=off GOFLAGS=-count=1 timeout "${MUTATION_PACKAGE_TIMEOUT:-1500}" \
    "${TOOLS_BIN}/gremlins" unleash --workers "${workers}" \
    --timeout-coefficient "${timeout_coefficient}" \
    --coverpkg "${pkg}" -o "${json}" "${pkg}" > "${json%.json}.log" 2>&1 || {
    cat "${json%.json}.log" >&2
    echo "mutation.sh: gremlins failed or timed out on ${pkg}" >&2
    exit 2
  }
  # gremlins writes no report for a package it found nothing to mutate in.
  [[ -f "${json}" ]] || {
    echo "mutation.sh: gremlins found nothing to mutate in ${pkg}; take it out of packages.txt" >&2
    exit 2
  }
  reports+=(--report "${pkg}=${json}")
done

"${TOOLS_BIN}/ratchet" mutation --module "${REPO}" --baseline mutation_baseline/score.txt \
  --mode "${mode}" "${reports[@]}"
