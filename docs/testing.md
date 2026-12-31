# Testing strategy

Code is checked on the computer that pushes it, and again on GitHub, with the same command:

```
go run ./tools/check
```

It finds every Go module in the repo and checks formatting, `go vet`, the build and the tests. It needs Go and nothing else, so it works the same on Windows, macOS and Linux. It fails if a module has no tests.

## Three gates

| Gate | When | What runs | What it catches |
|---|---|---|---|
| 1. While working | Before each commit, by hand | `go run ./tools/check`, or `go test` on one package | Mistakes in the change itself |
| 2. Before a push | Automatically, once the hook is on | The same command, on a clean copy of the commit being pushed | Files someone forgot to commit |
| 3. On GitHub | Every push and pull request | The same command with `-ci -noskip` on Ubuntu with Postgres, and with `-ci` on Windows | Anything that only worked on one computer, races, skipped tests |

Turn on gate 2 once in each copy of the repo:

```
git config core.hooksPath .githooks
```

The hook stops the push if a check fails or if Go isn't installed. `git push --no-verify` skips it. Use that only when a person says so, because gate 3 will still fail.

Gate 3 only protects `main` if GitHub is told to require it. That is a repository setting the product owner controls: require the check to pass before merging into `main`.

## Kinds of test

Use the cheapest kind that can show the bug.

| Kind | Proves | Where | Runs | Needs |
|---|---|---|---|---|
| Unit | One function or rule is right, including its failure cases | Beside the code, `*_test.go` | Every gate | Nothing |
| Property | No sequence of commands, retries and timers reaches an illegal job state | `internal/jobs` | Every gate | Nothing |
| Replay and concurrency | Running a task twice, or two at once, changes nothing extra | `internal/jobs` | Every gate | Postgres |
| End to end | A whole job runs from draft to closed with a fake driver | `test/e2e` | Every gate | Postgres |
| Hostile artifact | Every dangerous path, link, name and size is refused | `test/artifact` | Every gate | Nothing |
| Cut-off | The connection is closed and outbound traffic blocked within 10 seconds, and nothing is exported before the machine is stopped, even with the gateway, endpoint or proxy stalled | `test/cutoff` | GitHub, and any Linux computer that allows it | Root, and a local SSH server |
| Isolation | A job's machine has no way out except the proxy | `test/isolation` | Image, network or proxy changes, and nightly | A real AWS machine |

The thresholds for the last three are the KPPs in [MEASURES.md](../agent-team/MEASURES.md). A pass with stand-ins counts as "shown locally", not "proven".

## What exists today

| Area | State |
|---|---|
| `tools/check` | Has unit tests |
| `tools/doccheck` | Has unit tests. One of them checks our own documents for broken links, word limits and full local paths, so every gate does too |
| `watercooler/` | Has unit tests |
| Core job flow: `internal/jobs`, `internal/db`, `internal/driver` | Has unit, property, replay and concurrency tests |
| `test/e2e` | Runs whole jobs with a fake driver and stand-ins for the gateway, export and checks. One test uses the real cut-off code with a frozen endpoint |
| GitHub workflow, `.github/workflows/ci.yml` | Checks on Ubuntu and Windows, and linting of the root module |
| Access cut-off: `internal/access`, `test/cutoff` | Has unit tests, and a suite with real processes: a gateway, an endpoint, a stand-in proxy and a stand-in machine. Shown locally, not on AWS |
| Hostile artifact and isolation suites | Not written |
| Web app, Python and TypeScript libraries | No code yet. Whoever adds the first one adds its checks to `tools/check` in the same change |

Update this table in the change that makes it untrue.

## Rules for tests

1. **The author writes the tests, in the same change as the code.** The reviewer checks that they would fail without the change.
2. **A bug fix starts with a test that fails.** Then fix the bug.
3. **Test the refusal as well as the success.** For access, isolation, artifacts and job states, the refusals matter more.
4. **Test behaviour, not internals.** A test that breaks when code is only rearranged is testing the wrong thing.
5. **No sleeping and no real clock** in unit tests. Pass the time in. Only suites that measure time, such as cut-off, wait for real.
6. **No internet and no paid services** in gates 1 to 3. Use a fake at the interface: the sandbox driver, `FundingGate` and `SettlementHook`.
7. **Each test makes its own data** and passes in any order. The checks shuffle the order to prove it.
8. **Check the fake too.** Every sandbox driver, fake or real, runs the same shared set of driver tests, so the fake can't drift from the real one.

## Tests that need Postgres

They read `TEST_DATABASE_URL`, and each makes its own throwaway database.

| `TEST_DATABASE_URL` | On your computer | On GitHub |
|---|---|---|
| A database address | Runs them | Runs them |
| Not set | Skips them and lists each one | Fails |
| `none` | Skips them and lists each one | Skips them. For the Windows job only |

With Docker, this starts a database for them that keeps nothing:

```
docker compose -f compose.test.yaml up -d --wait
```

Its address is `postgres://postgres:postgres@localhost:5432/postgres`.

A run that skipped tests is not a full pass, so say so when you report it.

## The cut-off suite

It freezes, crashes and restarts real programs, and needs Linux, root and an OpenSSH server (`sshd`). One test also needs Docker Engine. Without them it skips, and says why.

```
CUTOFF_SUDO=1 go test ./test/cutoff -v
```

`CUTOFF_SUDO=1` lets the suite start itself again through `sudo`, without asking for a password. Leave it out if you are root already. With `-v` it prints how long each cut-off took. The cases and their numbers come from [REVIEW.md](../test/cutoff/REVIEW.md).

The stand-in machine is an SSH server in its own process namespace. It stops at once, so the suite says nothing about how long AWS takes to stop a machine.

## Flaky and failing tests

- **A red `main` comes first.** Fix or revert the change that broke it before starting new work.
- **Never skip, delete or loosen a test to get a pass.** If the test is wrong, say why in the commit.
- **A test that fails now and then is a bug.** Don't re-run it until it passes. Find the cause, or take it to `help` in the team chat with the failing output.

## Coverage

There is no coverage target. A number is easy to reach with tests that check nothing. Use `go test -cover ./...` to find code that no test reaches, and ask whether a failure there would hurt a user. Every rule under "Rules that must hold" in [AGENTS.md](../AGENTS.md) needs at least one test that fails when the rule is broken.

## What these checks can't show

- **They don't prove the design works in AWS.** Until the isolation suite exists and the cut-off suite runs on real machines, those promises are unproven.
- **They don't replace review.** Tests written by the author share the author's blind spots, so another agent reviews changes to access, approvals, isolation and artifacts.
- **They don't replace the outside security test** that the design requires before outside users arrive.

## Who does what

| Part | Owner |
|---|---|
| This document, `tools/check`, `.githooks/`, looking for gaps in the tests | Quill |
| `.github/workflows/` | Rivet |
| Tests for a piece of code | Whoever writes that code |
