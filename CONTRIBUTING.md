# Contributing

## Before pushing

```sh
./test.sh       # lint, then go vet and go test -race over both modules
./quality.sh    # the coverage ratchet
./scan.sh       # govulncheck and gitleaks, SARIF to security-reports/ (report-only)
```

CI (`.github/workflows/ci.yml`) runs the same three scripts, so a local run and a CI run are the same command. `./mutation.sh` is slow, and runs weekly in CI (`mutation.yml`) or by hand.

The first run builds the pinned tools into `~/.cache/go-fsm/`, which takes a few minutes. Later runs reuse them until `tools/go.mod`, `tools/go.sum` or the ratchet CLI changes. The scripts need bash and GNU coreutils, as on Linux and in CI, and lint needs docker, for shellcheck.

## Layout

| Path | |
|---|---|
| `tools/` | A Go module of its own. It pins every tool through `tool` directives, so none of them become dependencies of the library. It also holds the `ratchet` CLI, `lint.sh` and `lib.sh`. |
| `quality_baseline/coverage.txt`, `tools/quality_baseline/coverage.txt` | Each module's coverage baseline. |
| `mutation_baseline/packages.txt`, `score.txt` | The packages mutated by default, and their scores. |

## Lint

`tools/lint.sh` runs over both modules and every shell script. **Any finding fails.** The repo started with none, so there's no baseline of old findings.

| Tool | Version | License | Checks |
|---|---|---|---|
| gofmt | the toolchain's | BSD-3-Clause | formatting |
| staticcheck | 0.8.2 | MIT | every check, the style ones included (`staticcheck.conf`) |
| errcheck | 1.30.0 | MIT | an error dropped any way but `_ =` |
| gosec | 2.30.0 | Apache-2.0 | security rules, not in tests; not G104 (errcheck's) |
| gocognit | 1.3.0 | MIT | cognitive complexity over 20, not in tests |
| revive | 1.17.1 | MIT | `tools/revive.toml`: at most 60 statements or 100 lines per function (not tests), 4 levels of nesting, 6 parameters, `context.Context` first |
| shfmt | 3.14.1 | BSD-3-Clause | shell formatting, `-i 2 -ci -sr` |
| shellcheck | 0.11.0 | GPL-3.0 | every check, following `source`. It's a dev-only tool, run from its image pinned by digest, and never a dependency. |

**Why gocognit 20, not SonarQube's 15:** Go's `if err != nil { return }` after most calls scores a point each, and more when nested. At 20, a function with ordinary error handling and one real decision passes, and one that nests loops and branches three deep doesn't.

**A deliberate exception** is suppressed at that one place, with the reason, in the tool's own syntax:

| Tool | Suppression |
|---|---|
| staticcheck | `//lint:ignore SA1019 <reason>` above the line |
| errcheck | none: write `_ = f()`, or `defer func() { _ = f() }()` |
| gosec | `// #nosec G304 -- <reason>` on the line |
| gocognit | `//gocognit:ignore` on its own line above the function, exactly so (no space, nothing after it), with the reason on the line above |
| revive | `//revive:disable-next-line:<rule> <reason>` |
| shellcheck | `# shellcheck disable=SC2086 # <reason>` above the line |
| shfmt | none: format the script with `shfmt -w -i 2 -ci -sr` |

## Coverage: `quality.sh`

This runs each module's tests once, with `-coverpkg` set to all of the module's packages, so a package's coverage counts what any test reaches. `ratchet coverage` then compares the result with the module's `quality_baseline/coverage.txt`.

- **Regresses when** a package or the total is more than 0.1 points below its baseline, or a package that isn't in the baseline is under **80%**. Generated files (`// Code generated ... DO NOT EDIT.`) are left out. So are `prototypes/`: they're compile-only stubs, so their coverage means nothing.
- **After an improvement,** run `./quality.sh --prune`. It raises entries that improved, adds new packages that reach 80%, and drops packages whose source is gone. It never lowers anything.
- **`./quality.sh --rebaseline`** accepts the current numbers, whatever they are. Only do it deliberately, alone in its commit, with the commit message saying why.

## Mutation testing: `mutation.sh`

gremlins changes the code one way at a time (`<` to `<=`, `+` to `-`, ...) and runs the package's tests. A mutant the tests don't notice is a **survivor**: a line the tests run but don't check. The run lists each survivor as `file:line:column TYPE`.

- **Score:** (killed + timed out) / (killed + survived + timed out). A mutant in uncovered code is left out, since coverage already gates that.
- **Regresses when** a package is more than 2 points below its baseline, a new package is under 80%, or a package that was run, and is in the baseline, has no mutants the tests decided (all of them in code no test covers). `--prune` and `--rebaseline` work as in `quality.sh`. A baseline package left out of a run (`--packages`) is left alone, unless its source is gone, when `--prune` drops it.
- **Packages are directories,** relative to the module root (`./fsm`), not patterns: gremlins mutates a whole directory tree, so a subpackage's mutants would come out "not covered" and silently drop out of its parent's score.
- **Adding a package:** add it to `mutation_baseline/packages.txt` with its first tests, then run `./mutation.sh --rebaseline --packages=<it>`.
- **Tuning:** `MUTATION_TIMEOUT_COEFFICIENT` (default 10), `MUTATION_WORKERS` (default up to 4) and `MUTATION_PACKAGE_TIMEOUT` (seconds, default 1500).

## Security scans: `scan.sh`

`scan.sh` is report-only: a finding never fails it; only a scanner that breaks does. In CI the SARIF is uploaded to GitHub code scanning, beside CodeQL's (`codeql.yml`).

| Tool | Version | License | Scans |
|---|---|---|---|
| govulncheck | 1.7.0 | BSD-3-Clause | known vulnerabilities in the code paths both modules use. A finding in the standard library means a Go toolchain bump. |
| gitleaks | 8.30.1 | MIT | secrets, with matches redacted: a pull request's commits in CI, the working tree locally |

## Tests

- Use testify.
- Do a negative run of every non-trivial test: break the code, and watch the test fail.
- Synchronise on events, locks or channels, never on timing.

## Dependencies

The library itself takes no runtime dependencies beyond the standard library. Dependabot proposes weekly grouped updates, with a two-week cooldown. A tool bump that reports new findings is fixed in the same pull request.
