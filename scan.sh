#!/usr/bin/env bash
# Security scans: govulncheck over both Go modules, and gitleaks over the
# repo. Report-only: findings never fail a scan, only a scanner that breaks
# does. SARIF goes to ${SCAN_REPORT_DIR:-security-reports}; CI uploads it to
# GitHub code scanning. With SCAN_BASE_REF set (CI sets it to a pull
# request's base, or a push's previous head), gitleaks covers the commits
# <base>..HEAD; otherwise the working tree.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"
# shellcheck source=SCRIPTDIR/tools/lib.sh
. tools/lib.sh

SCAN_REPORT_DIR="${SCAN_REPORT_DIR:-${REPO}/security-reports}"
mkdir -p "${SCAN_REPORT_DIR}"
tools_build
export GOWORK=off

# govulncheck's SARIF lists every vulnerability it knows of in the
# dependencies; a finding in the standard library means a Go toolchain bump.
# Its memory is bounded, as it can take several GiB on a large module.
# A run that breaks leaves no report behind, rather than an empty one that
# reads as clean.
scan_go() { # scan_go MODULE_DIR NAME
  local out="${SCAN_REPORT_DIR}/govulncheck-$2.sarif"
  (cd "$1" && GOMEMLIMIT=3GiB GOMAXPROCS=2 "${TOOLS_BIN}/govulncheck" -format sarif ./...) > "${out}.tmp" || {
    rm -f "${out}.tmp"
    echo "scan.sh: govulncheck failed in $2" >&2
    return 1
  }
  mv "${out}.tmp" "${out}"
}

# --redact: a match is never printed or written to the SARIF. gitleaks
# exits 0 when its git log fails (an unknown base, a shallow clone), with a
# report that reads as clean, so the base is checked first.
scan_secrets() {
  local args=(--redact --no-banner --log-level error --exit-code 0
    --report-format sarif --report-path "${SCAN_REPORT_DIR}/gitleaks.sarif")
  if [[ -n "${base}" ]]; then
    git rev-parse --verify --quiet "${base}^{commit}" > /dev/null || {
      echo "scan.sh: SCAN_BASE_REF ${base} is not a commit here" >&2
      return 1
    }
    "${TOOLS_BIN}/gitleaks" git "${args[@]}" --log-opts "${base}..HEAD" .
  else
    "${TOOLS_BIN}/gitleaks" dir "${args[@]}" .
  fi
}

# A push that creates a branch has an all-zero "before": there's no base.
base="${SCAN_BASE_REF:-}"
[[ ! "${base}" =~ ^0+$ ]] || base=""

scan_go "${REPO}" go-fsm
scan_go "${TOOLS_DIR}" tools
scan_secrets
echo "scan.sh: reports in ${SCAN_REPORT_DIR}" >&2
