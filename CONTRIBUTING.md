# Contributing

## Before pushing

```sh
./test.sh       # lint, then go vet and go test -race
./quality.sh    # the coverage ratchet
./scan.sh       # govulncheck and gitleaks, SARIF to security-reports/ (report-only)
```

CI runs the same scripts. `./mutation.sh` is slow, so CI runs it weekly on `main`, never for a pull request. That run reports a fallen score on its own, and it is fixed in its own change. Run it by hand only for work on mutation testing itself. `./health.sh` writes a report-only health report (hotspots, dead code, duplicates, weakly tested code) to `health-report/`, for audits. The scripts need bash, GNU coreutils, util-linux, procps and Docker (shellcheck runs from its image).

The scripts, the linters and their rules are [go-quality](https://github.com/lowaa/go-quality)'s, at the version `tools/go.mod` pins. Its README covers what each check does, how to suppress a finding, and how the coverage and mutation ratchets work. Dependabot moves the pin.

## Tests

- Use testify.
- Do a negative run of every non-trivial test: break the code, and watch the test fail.
- Synchronise on events, locks or channels, never on timing.
- **Golden files** (`testdata/`) are generated: `go test -run TestGolden -update` for the diagram and listing, `go test -run TestTrace -update` for the engine's trace. A trace that changes means the engine's behaviour changed: regenerate it only when that's the point of the change, in its own commit, saying why. A refactor or a speed-up must leave it as it is.

## Dependencies

The library itself takes no runtime dependencies beyond the standard library. Dependabot proposes weekly grouped updates, with a two-week cooldown for third-party ones; go-quality comes straight away. A go-quality bump that reports new findings is fixed in the same pull request.

## Releases

- **Every change a user can see** goes under `## Unreleased` in `CHANGELOG.md`, in the same pull request: Added, Changed, Fixed, Breaking. A breaking change says how to move to it.
- **A release** renames that heading to its version, then tags it. The tag message is the release's summary.
