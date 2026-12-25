# Governance

This document says how TideRT is organised so that many people can work on it at once without getting in each other's
way, and how the project keeps up with the state of the art in AI while staying stable for the people who run it. It
changes through a pull request approved by the lead maintainer.

The project is organised along two axes:

- **Areas** own code. Every path of the repository belongs to exactly one area, whose approvers review and merge changes
  to it.
- **Groups** own a subject that crosses the code: staying at the frontier of AI, security, performance, the developer
  experience, releases. A group owns no path; it has a mandate, produces work, and must approve the changes that touch
  its subject.

New behaviour moves through three maturity levels (section 4), so that the newest ideas ship within days without
breaking what users rely on.

## 1. Areas

| Area | Covers | Paths |
|---|---|---|
| Runtime core | HTTP API, sessions and their storage, authentication, running several instances | `runtime/` not listed below |
| Agent engine | The agent loop, context building and compaction, tool calling, sub-agents | `harness/` |
| Models and gateway | Model providers, routing, quotas, usage and costs | `gateway/`, `runtime/internal/infrastructure/llm/` |
| Tools and integrations | Modules, MCP, connectors, channels | `runtime/internal/modules/`, `runtime/internal/transport/server/channel_*`, `runtime/internal/transport/server/whatsapp*`, `telegram*`, `meta*`, `voice*` |
| Interface | The gateway's dashboard | `dashboard/` |
| CLI and SDK | The command-line client and the module SDK | `clients/`, `runtime/pkg/` |
| Documentation | Guides, reference, tutorials | `docs/`, `docs-web/`, `*.md` at the root |

[.github/CODEOWNERS](.github/CODEOWNERS) maps paths to areas, and [MAINTAINERS.md](MAINTAINERS.md) lists the people.

## 2. Groups

| Group | Mandate | Produces | Must approve |
|---|---|---|---|
| **AI frontier** | Follow, every week, new models, tool-calling and reasoning formats, context and memory techniques, agent protocols (MCP and others), and published results | A public weekly note of what changed and what it means for TideRT; RFCs; experimental features (section 4); the agent evaluation suite (section 5) | Changes to the evaluation suite |
| **Security** | Authentication, isolation of agent commands, secrets, the supply chain, vulnerability response | Threat models for new features, audits, advisories; a private response team for reports ([SECURITY.md](SECURITY.md)) | Changes to authentication, tokens, the command sandbox, secrets handling and CI permissions (paths listed in CODEOWNERS) |
| **Performance and scale** | Latency, memory and throughput of a turn; many sessions and many instances | Benchmarks run in CI, regression reports, RFCs on scaling | Changes that fail the benchmark gate |
| **Developer experience** | The first hour with TideRT: install, quick start, examples, error messages, SDK ergonomics | The new-user path tested in CI (the quick start job), examples, guides | New public APIs and settings (naming and docs) |
| **Releases and infrastructure** | CI, release automation, signed artifacts, the contribution tooling | Monthly releases, changelogs, CI health | Changes to `.github/`, `deploy/` and release configuration |

A group has at least two members and one lead, listed in MAINTAINERS.md. Anyone may join a group's discussions;
membership comes from sustained work on its subject.

**Working groups** are temporary: they exist for one goal with an end (for example "run several instances", RFC 0002),
have a lead and a written exit criterion, and close when it is met. They are listed in MAINTAINERS.md while they run.

## 3. Roles

| Role | Can | Becomes one by |
|---|---|---|
| Contributor | Open issues and pull requests, review anything | Contributing |
| Reviewer of an area | Give a review that counts toward approval in that area | Five merged pull requests in the area and regular, useful reviews there; nominated by an approver of the area |
| Approver of an area | Approve and merge pull requests in that area | Three months as a reviewer of the area; nominated by a maintainer, no objection from the others within a week |
| Group member | Represent the group's approval on changes to its subject | Sustained work on the group's subject; accepted by the group's lead |
| Maintainer | Approve and merge anywhere, triage, cut releases, run groups | Sustained work as an approver across areas; nominated by a maintainer, accepted by the lead maintainer |
| Lead maintainer | Settle a decision when consensus fails; approve changes to this document | Named in MAINTAINERS.md |

A nomination is a pull request to MAINTAINERS.md that links the work behind it. Someone inactive for six months moves to
the emeritus list and comes back by asking.

## 4. Maturity levels

Every new feature, setting or public API is created at a maturity level and moves up through written criteria.

| Level | Default | Promise | Moves up when |
|---|---|---|---|
| **Experimental** | Off, behind a feature gate | None: it may change or disappear in any release | It has an accepted RFC, tests, docs, and results on the evaluation suite that justify it |
| **Beta** | On | Behaviour may still change; each change is in the release notes | It has been in two releases without a breaking change, and has no open bug marked `priority/high` |
| **Stable** | On | No breaking change outside a major version; deprecations last at least two releases | — |

An experimental feature needs an approver of its area, not an RFC: this is how a technique published on Monday can be
tried by users on Friday. Promotion to beta needs the RFC. The rules for feature gates, their names and their settings
are set by [RFC 0003](runtime/docs/rfcs/0003-feature-gates.md).

## 5. Evaluations

Tests say that the code does what it was written to do. For an agent runtime that is not enough: a change can pass every
test and still make agents worse. The AI frontier group keeps an evaluation suite of agent tasks (its first version is defined by an RFC of the
group) (task success, correct
tool calls, recovery from errors, cost, latency) run against a fixed set of models. A change to the agent engine, the
context building or the tool calling shows its results on the suite in its pull request, and a change that lowers them
needs an explicit justification accepted by the group.

## 6. How decisions are made

- **Reserved to the lead maintainer**: the licences, the name and the logo, the direction of the project, what is public
  and what is commercial, the hosted service, who holds a role, and who owns the repository and its accounts. These are
  not put to a vote, and the lead maintainer may refuse or revert any change. The rest of this section is about the code.
- **Day-to-day changes** go through pull requests. A change is merged once an approver of every area it touches, and of
  every group whose subject it touches, has approved it, and CI is green.
- **Large changes** start as an RFC in `runtime/docs/rfcs/` (or the docs of the area). A change is large when it adds or
  removes a stable public API or setting, a database table or a dependency on an outside service, changes how data is
  stored, or promotes a feature to beta. The RFC is discussed in its pull request. When the discussion has settled, a
  maintainer announces a **final comment period of seven days**; with no new objection, the RFC is accepted and merged.
- **A weekly review** of open RFCs and of the AI frontier note is held in public, and its minutes are posted, so that no
  proposal is forgotten.
- **When consensus fails**, the lead maintainer decides and writes down why.

## 7. Working without getting in each other's way

- **One owner per path.** Every path has one area; a change that spans areas is approved by each of them.
- **Claim before you build.** Work starts from an issue labelled `triage/accepted` and assigned to the person doing it.
  An assignment without activity for two weeks is released.
- **Boundaries are checked by tests.** The layering of the runtime is enforced by an architecture test (issue #11);
  areas talk through interfaces, never through each other's internals.
- **Extension without the core.** New model providers, tools and connectors are added as modules through the SDK, so
  they do not wait on the core's reviewers.
- **Small pull requests, merged in order.** A large change lands as a series of pull requests, each with green CI.
  Pull requests go through a merge queue, so `main` is always green (the queue is turned on when the repository
  opens to the public; until then a maintainer merges once CI is green on an up-to-date branch).
- **New behaviour behind a gate.** Experimental work does not change behaviour for anyone who has not turned it on.

## 8. Response times

| Event | First answer within |
|---|---|
| Security report ([SECURITY.md](SECURITY.md)) | 5 working days |
| New issue (triaged, see [CONTRIBUTING.md](CONTRIBUTING.md#triage)) | 3 working days |
| Pull request (first review) | 3 working days |

Maintainers rotate the triage duty week by week.

## 9. Code of conduct

Everyone in the project follows the [code of conduct](CODE_OF_CONDUCT.md). Maintainers enforce it.
