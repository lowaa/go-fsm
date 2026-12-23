# go-statechart

A statechart library for Go: package `statechart` at the module root, test helpers in `charttest/`, and three worked examples in `examples/`. The design is in `docs/design.md`, and the code follows it: change the design first when the behaviour changes.

- **Before pushing:** run `./test.sh`, `./quality.sh` and `./scan.sh` (`CONTRIBUTING.md`). They run go-quality's scripts, at the version `tools/go.mod` pins. `./mutation.sh` isn't one of them: it runs weekly.
- **Lint:** any finding fails. Fix it, or suppress that one place with the reason, in the tool's own syntax (go-quality's README).
- **Coverage:** don't rebaseline to get past a regression. Rebaseline only deliberately, alone in its commit, saying why. After an improvement, run `--prune`.
- **Dependencies:** none for the library at runtime beyond the standard library. Tools come from the go-quality pin in `tools/go.mod`, never the root `go.mod`.
- **Public repo:** no personal information, hostnames, IP addresses or secrets in code, tests, docs or commit messages.
- **Changing go-quality too:** `GOQUALITY_DIR=../go-quality ./test.sh` runs a local checkout instead of the pin.
