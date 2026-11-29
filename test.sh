#!/usr/bin/env bash
# The lint and tests CI runs, run the same way locally. Arguments go to the
# library's `go test`, e.g. ./test.sh -run TestFire.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"

tools/lint.sh

# Each module is tested against its own go.mod, as its users build it.
export GOWORK=off
go vet ./...
go test -race ./... "$@"
(
  cd tools
  go vet ./...
  go test -race ./...
)
