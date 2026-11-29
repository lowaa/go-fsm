# go-fsm

A statechart library for Go. The design is in `docs/design.md`, and the API prototype is in `prototypes/`.

- **Before pushing:** run `./test.sh`, `./quality.sh` and `./scan.sh` (`CONTRIBUTING.md`).
- **Lint:** any finding fails. Fix it, or suppress that one place with the reason, in the tool's own syntax.
- **Coverage:** don't rebaseline to get past a regression. Rebaseline only deliberately, alone in its commit, saying why. After an improvement, run `--prune`.
- **Dependencies:** none for the library at runtime beyond the standard library. Tools are pinned in `tools/go.mod`, never in the root `go.mod`.
