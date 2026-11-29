#!/usr/bin/env bash
# Sourced by the repo's scripts. It builds the pinned tools (tools/go.mod's
# tool directives) and the ratchet CLI into a cache directory, and sets
# TOOLS_BIN to it.
# shellcheck disable=SC2034 # TOOLS_BIN and GO_MODULES are for the scripts that source it

TOOLS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="$(cd "${TOOLS_DIR}/.." && pwd)"

# The cache key covers everything a build reads, the toolchain included, so
# a version bump or a change to the ratchet CLI rebuilds, and nothing else
# does.
tools_key() {
  {
    (cd "${TOOLS_DIR}" && GOWORK=off GOTOOLCHAIN=auto go env GOVERSION)
    cat "${TOOLS_DIR}/go.mod" "${TOOLS_DIR}/go.sum"
    find "${TOOLS_DIR}/cmd" "${TOOLS_DIR}/internal" -name '*.go' -not -name '*_test.go' -print0 2> /dev/null |
      sort -z | xargs -0 -r cat
  } | sha256sum | cut -c1-16
}

# The tools type-check with the go/types they were built with, so they must
# be built by the module's own toolchain, or they reject newer language
# features: GOTOOLCHAIN=auto fetches it where the installed Go is older.
tools_build() {
  local dir tmp
  dir="${GO_FSM_TOOLS_DIR:-${XDG_CACHE_HOME:-${HOME}/.cache}/go-fsm/tools-$(tools_key)}"
  if [[ ! -f "${dir}/.built" ]]; then
    echo "tools: building the pinned tools into ${dir}" >&2
    mkdir -p "$(dirname "${dir}")"
    tmp="$(mktemp -d "${dir}.XXXXXX")"
    (
      cd "${TOOLS_DIR}"
      GOWORK=off GOTOOLCHAIN=auto go build -o "${tmp}/" tool ./cmd/ratchet
    ) || {
      rm -rf "${tmp}"
      return 1
    }
    touch "${tmp}/.built"
    # A concurrent run may have won the race; its directory is as good.
    mv -T "${tmp}" "${dir}" 2> /dev/null || rm -rf "${tmp}"
  fi
  TOOLS_BIN="${dir}"
}

# The Go modules the scripts check: the library, and the tools themselves.
GO_MODULES=("${REPO}" "${TOOLS_DIR}")
