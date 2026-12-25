# Contributing to TideRT

## Prerequisites

- Go 1.27.5+ (the version in `go.mod`)
- Make
- SQLite (dev) or PostgreSQL (production)

## Setup

```bash
git clone https://github.com/tidert/tidert.git
cd tidert/runtime                    # the gateway is in gateway/, its dashboard in dashboard/
cp config.example.yaml config.yaml   # tune ports + database
make tidy
make build
make run
```

TideRT credits the people who contribute, not their tools. Write with any assistant you like, but no commit may name an AI tool as its author or co-author: a check of the pull request refuses it. Two settings do it for you:

- `git config core.hooksPath .githooks` removes the lines that Claude Code, Cursor, Copilot and others add to a commit message.
- Claude Code reads `.claude/settings.json` of this repository, which already turns its credit lines off.

## Find your way

[runtime/ARCHITECTURE.md](runtime/ARCHITECTURE.md) maps the code and the path of a message. Issues labelled `good first issue` are scoped for a first contribution. Questions while you work: ask on [Discord](https://tidert.com/discord).

## Before you start

For anything beyond a small fix, open an issue first and wait for it to be labelled `triage/accepted` and assigned to
you: it saves you work on a change that would not be merged, and two people never build the same thing. Changes to a stable public API or setting, a database table or how data is stored need an RFC
([GOVERNANCE.md](GOVERNANCE.md#6-how-decisions-are-made)); a new experimental feature needs only an approver of its area
([maturity levels](GOVERNANCE.md#4-maturity-levels)).

## Pull requests

1. Fork the repository and branch from `main`.
2. Keep a pull request to one change. A large change lands as several pull requests, each with green CI.
3. Title it as a [Conventional Commit](https://www.conventionalcommits.org/): `type(scope): what changes`, for example
   `fix(runtime): compaction is never stuck at cut 0`. Types: `feat`, `fix`, `perf`, `refactor`, `docs`, `test`,
   `build`, `ci`, `chore`, `revert`. Scopes: `runtime`, `engine`, `gateway`, `dashboard`, `cli`, `docs`, `release`,
   `deps`. A breaking change adds `!` after the scope and explains the migration in the body. Pull requests are
   squash-merged, so the title becomes the commit on `main` and the line in the changelog.
4. A behaviour change comes with a test that fails without it.
5. The reviewers of each area and group the change touches are requested automatically
   ([.github/CODEOWNERS](.github/CODEOWNERS)). A pull request is merged once each of them has approved it and CI is green.
6. A change to the agent engine, context building or tool calling shows its results on the evaluation suite
   ([GOVERNANCE.md](GOVERNANCE.md#5-evaluations)).

## Triage

Every issue carries one `triage/` label and one `kind/` label; pull requests get their `area/` labels automatically.

| Label | Meaning |
|---|---|
| `triage/needs-triage` | New, not looked at yet |
| `triage/accepted` | Confirmed and wanted: ready for a pull request |
| `triage/needs-info` | Waiting for the reporter; closed after 30 days without an answer |
| `triage/declined` | Will not be done; the reason is in the issue |
| `kind/bug`, `kind/feature`, `kind/docs`, `kind/cleanup` | What it is |
| `area/runtime`, `area/gateway`, `area/dashboard`, `area/cli`, `area/docs`, `area/release` | Where it is |
| `priority/critical`, `priority/high`, `priority/low` | How urgent, set by a maintainer |
| `group/ai-frontier`, `group/security`, `group/performance`, `group/developer-experience`, `group/releases` | A group whose subject it touches ([GOVERNANCE.md](GOVERNANCE.md#2-groups)) |
| `maturity/experimental`, `maturity/beta`, `maturity/stable` | For a feature: its level ([GOVERNANCE.md](GOVERNANCE.md#4-maturity-levels)) |
| `good first issue` | Small and well described: a good start |
| `help wanted` | Accepted, and no maintainer plans to do it soon |

The maintainer on triage duty gives every new issue and pull request a first answer within three working days.

## Code style

- Standard `gofmt` / `goimports` formatting.
- No comments unless the *why* is non-obvious.
- Table-driven tests preferred.
- Run `go vet ./...` and `go test ./...` before pushing.
- A change to what the API, the CLI or an agent does gets a scenario in
  `runtime/e2e/`: the suite starts the built `tided`, scripts the model, and
  goes through the public API. Run it with
  `make -C runtime build && cd runtime && TIDE_E2E_BIN=$PWD/bin go test -tags e2e ./e2e/`.

## Never break /v1

`/v1` is the API that applications in production are built on. A field renamed,
an event removed or a value that changes meaning breaks those applications the
day they upgrade, with no warning, for users who did nothing wrong. So every
change to `/v1` keeps what is there and only adds
([the promise](docs/versioning.md#the-v1-api)):

- Never remove or rename a route, a request or response field, an SSE event or
  one of its fields, an error code, or a value a field takes.
- Never change a field's type or meaning, and never make an optional request
  field required or refuse a value accepted today.
- Add instead: a new route, an optional request field, a response field, an
  event, an event field, an error code or a value.
- Document every addition in `docs/api/` in the same pull request: a
  developer who has only the docs must not have to guess.
- A change that has to break goes to `/v2`, through an RFC
  ([GOVERNANCE.md](GOVERNANCE.md#6-how-decisions-are-made)); `/v1` keeps
  working next to it.

The build holds this. In `runtime/internal/transport/server/`:

| Test | Fails when |
|---|---|
| `apiv1_surface_contract_test.go` | a route or a field of `/v1/openapi.json` listed in `testdata/v1_surface.txt` is gone, or a new one is not listed; or a message part or an approval carries a field the spec lacks |
| `apiv1_event_contract_test.go` | `/v1` sends an event or an event field that the [event reference](docs/api/api-your-interface.md#4-render-each-sse-event) does not name, or the reference names one that is no longer sent |

When one of them fails, fix the code, never the test: put back what was
removed, or document what was added and then add its line to
`testdata/v1_surface.txt`. Deleting a line of that file is a breaking change,
and a reviewer refuses it. A change to that file or to the two tests needs the
lead maintainer's approval ([.github/CODEOWNERS](.github/CODEOWNERS)).

## Adding a /v1 route

Every route under `/v1` has one rule in `v1Rights`
(`runtime/internal/transport/server/apiv1_rights.go`): who may call it (public,
any caller, server side only, the project's secret key only, or a caller allowed
to open local folders) and the scope a connected application needs, or `-` when
it can never call it. The guard applies the rule before the handler runs; a
route without a rule is refused, and a test fails until the route and the table
agree. The handler still checks that the conversation, agent or file belongs to
the caller.

## Adding a module

A module embeds `module.Base` from `runtime/pkg/module`, registers itself in an `init()` function and is compiled into the daemon by a blank import in `runtime/cmd/tided/main.go`. Follow [How to write a module](docs/howtos/write-a-module.md); `internal/infrastructure/modules/decide/` is a short reference.

## The provider library

The gateway and the runtime call providers through Bifrost, from our own fork
[tidert/bifrost](https://github.com/tidert/bifrost). Every `go.mod` that needs
it replaces `github.com/maximhq/bifrost/core` with a tag of the fork, such as
`core/v1.16.0-tidert.1`, so a new Bifrost release never reaches TideRT by
itself.

- A change to the library goes to the fork's `tidert` branch, with a test, and
  ships as a new tag: `core/vX.Y.Z-tidert.N`. Then the `replace` lines move to
  that tag in `gateway`, `runtime`, `runtime/cmd/tided` and `harness`.
- A Bifrost release is taken on purpose: merge its tag into the `tidert`
  branch, keep every TideRT change, and run the fork's tests and the gateway's
  `internal/app` tests before tagging. The gateway calls functions that exist
  only in the fork, so a merge that loses one stops the build.
- A change that helps every Bifrost user is also proposed to
  [maximhq/bifrost](https://github.com/maximhq/bifrost).

## Reporting bugs

A vulnerability is reported privately: see [SECURITY.md](SECURITY.md).

Open a [GitHub issue](https://github.com/tidert/tidert/issues) with steps to reproduce, the relevant config (sanitize secrets), and your OS + Go version.

## License and sign-off

Everything is under Apache-2.0, except enterprise features: `ee/` directories, files whose name contains `.ee.` and test files ending in `.ee_test.go` are under the TideRT Enterprise License and are written by the maintainers only. [LICENSING.md](LICENSING.md) explains what each allows.

Every contributor accepts the [Contributor License Agreement](CLA.md): you keep your copyright, and the owner of TideRT may license your contribution under any terms, now and later. Accept it once, by ticking its box in your first pull request.

Every commit carries a [Developer Certificate of Origin](https://developercertificate.org/) sign-off: you certify that you wrote the change or have the right to submit it. Add it with `git commit -s`, which appends:

```
Signed-off-by: Your Name <you@example.com>
```
