#!/usr/bin/env bash
# The linters, over both Go modules and every shell script. Any finding
# fails: the repo started with none, so there is no baseline to ratchet
# against. A deliberate exception is suppressed at the one place, with the
# reason, in the tool's own syntax (see CONTRIBUTING.md).
#
#   tools/lint.sh
set -euo pipefail
export LC_ALL=C
# shellcheck source=SCRIPTDIR/lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

# ShellCheck is GPL-3.0, so it runs from its image and is never a
# dependency; one pin by digest covers every platform.
SHELLCHECK_IMAGE="koalaman/shellcheck:v0.11.0@sha256:61862eba1fcf09a484ebcc6feea46f1782532571a34ed51fedf90dd25f925a8d"
# Cognitive complexity above this fails; tests are left out, as a table of
# cases reads fine at any score.
GOCOGNIT_OVER=20

failed=()

check() { # check NAME COMMAND...: run one linter, recording a failure
  echo "== ${1}" >&2
  local name="$1"
  shift
  "$@" || failed+=("${name}")
}

lint_go() { # lint_go MODULE_DIR
  local mod="$1" rel files=() dirs=()
  rel="${mod#"${REPO}"}"
  rel="${rel#/}"
  rel="${rel:-.}"
  pushd "${mod}" > /dev/null
  # The module's own files and package directories: gofmt, gosec, gocognit
  # and revive given a directory walk into the nested tools/ module too.
  # shellcheck disable=SC2016 # a Go template, not a shell expansion
  mapfile -t files < <(go list -f '{{$d := .Dir}}{{range .GoFiles}}{{$d}}/{{.}}
{{end}}{{range .TestGoFiles}}{{$d}}/{{.}}
{{end}}{{range .XTestGoFiles}}{{$d}}/{{.}}
{{end}}{{range .IgnoredGoFiles}}{{$d}}/{{.}}
{{end}}' ./... | sed '/^$/d')
  mapfile -t dirs < <(go list -f '{{.Dir}}' ./...)
  check "${rel}: gofmt" gofmt_clean "${files[@]}"
  check "${rel}: staticcheck" "${TOOLS_BIN}/staticcheck" ./...
  check "${rel}: errcheck" "${TOOLS_BIN}/errcheck" -ignoregenerated ./...
  # Not the tests (gosec's default). G104, unhandled errors, is errcheck's.
  check "${rel}: gosec" "${TOOLS_BIN}/gosec" -quiet -exclude-generated -exclude=G104 "${dirs[@]}"
  check "${rel}: gocognit" "${TOOLS_BIN}/gocognit" -test=false -over "${GOCOGNIT_OVER}" "${files[@]}"
  check "${rel}: revive" "${TOOLS_BIN}/revive" -config "${TOOLS_DIR}/revive.toml" -formatter unix -set_exit_status "${files[@]}"
  popd > /dev/null
}

# gofmt -l lists the unformatted files; one it can't parse is reported on
# stderr instead. Either fails.
gofmt_clean() { # gofmt_clean FILE...
  local out err
  err="$(mktemp)"
  out="$(gofmt -l "$@" 2> "${err}")" || true
  if [[ -n "${out}" || -s "${err}" ]]; then
    [[ -z "${out}" ]] || printf 'not gofmt-ed:\n%s\n' "${out}" >&2
    cat "${err}" >&2
    rm -f "${err}"
    return 1
  fi
  rm -f "${err}"
}

shell_scripts() {
  git -C "${REPO}" ls-files -z --cached --others --exclude-standard -- '*.sh' '*.bash'
}

lint_shell() {
  local scripts=()
  mapfile -d '' -t scripts < <(shell_scripts)
  ((${#scripts[@]})) || return 0
  check "shfmt" "${TOOLS_BIN}/shfmt" -d -i 2 -ci -sr "${scripts[@]/#/${REPO}/}"
  if ! command -v docker > /dev/null; then
    echo "lint.sh: needs docker, to run shellcheck from its pinned image" >&2
    failed+=("shellcheck (did not run)")
    return
  fi
  docker image inspect "${SHELLCHECK_IMAGE}" > /dev/null 2>&1 || docker pull -q "${SHELLCHECK_IMAGE}" > /dev/null
  check "shellcheck" docker run --rm --network none -v "${REPO}:/mnt:ro" -w /mnt \
    "${SHELLCHECK_IMAGE}" -x "${scripts[@]}"
}

tools_build
export GOWORK=off
for mod in "${GO_MODULES[@]}"; do
  lint_go "${mod}"
done
lint_shell

if ((${#failed[@]})); then
  echo "lint.sh: failed: ${failed[*]}" >&2
  exit 1
fi
