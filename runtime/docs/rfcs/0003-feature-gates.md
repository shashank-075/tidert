# RFC 0003: Feature gates

Status: draft (2026-12-08). Implementation: the `feature` package and the `features` setting, in the same pull request
as this RFC (section 8).

## 1. Summary

GOVERNANCE.md gives every new feature a maturity level: experimental, beta or stable. This RFC sets how a level is
carried in the code and in the configuration:

- a feature that is not stable sits behind a **gate**, declared once in Go with its level, the release that added it,
  the team that owns it and one sentence on what it does;
- an operator turns gates on or off with `features:` in the configuration file or `TIDE_FEATURES__<NAME>`;
- the level sets the default, and the configuration is checked at start: a misspelt gate stops the daemon.

## 2. Motivation

Agent techniques change every week. The project wants a technique published on Monday in users' hands on Friday,
without putting stable deployments at risk. That needs one way to ship code that is off unless asked for, and one way
to know, on any running daemon, what is on.

Today there is none. New behaviour is either always on or hidden behind a setting invented for it, with its own name,
its own default and no stated promise. Nothing says when such a setting may be removed.

## 3. Model

```go
var ParallelPlanning = feature.Register("parallel_planning", feature.Spec{
	Stage:       feature.Experimental,
	Since:       "0.3.0",
	Owner:       "ai-frontier",
	Description: "The planner asks for independent steps in one model call.",
})

if ParallelPlanning.Enabled() {
	...
}
```

| Level | Default | Setting it to `false` | Setting it to `true` |
|---|---|---|---|
| Experimental | off | allowed | allowed |
| Beta | on | allowed | allowed |
| Stable | on | refused at start: the gate is about to go away | allowed, with a warning to remove it |
| Deprecated | off | allowed | allowed, with a warning that it will be removed |

Rules checked by `Register`, which panics at start so a mistake never reaches a release:

- the name is `lower_snake_case`, so the environment variable maps to it without ambiguity;
- `Since`, `Owner` and `Description` are set; `Owner` is a team of MAINTAINERS.md;
- a name is registered once.

Rules checked by `Configure`, which `tided` calls before anything else is built:

- a name the binary does not know is an error that lists the known gates, and nothing of that configuration is applied;
- turning off a stable gate is an error.

`Enabled` reads an atomic boolean: under half a nanosecond, no lock, no I/O. A gate can be checked on the hot path of a
turn.

## 4. Configuration

```yaml
features:
  parallel_planning: true
  streamed_tool_results: false
```

```
TIDE_FEATURES__PARALLEL_PLANNING=true
```

The environment wins over the file, as for every other setting. At start the daemon logs every gate that is on and not
stable, so a support request starts with the list of what is experimental on that server.

Gates are per daemon. A gate per app, or per request, is left out until a feature needs it: it would put a lookup on
the hot path and make "what is on" depend on the caller.

## 5. Life of a gate

1. **Experimental.** Added with the code, approved by an approver of the area. Tests cover both positions of the gate.
2. **Beta.** Needs an accepted RFC, documentation and evaluation results (GOVERNANCE.md, section 5). The default
   turns on.
3. **Stable.** After two releases in beta without a breaking change. The gate can no longer be turned off.
4. **Removed.** One release after stable, the gate and the branch for `false` are deleted. A configuration that still
   names it fails at start with the list of known gates, which is why section 3 warns one release earlier.

An experimental gate that has not moved to beta after three releases is either promoted or removed with its code. The
releases group lists such gates when it prepares a release.

A feature that fails in beta can go back to experimental or to deprecated. Deprecated gates are removed one release
later.

## 6. Alternatives considered

- **One setting per feature, as today.** No common default rule, no check of misspelt names, no list of what is on.
- **Gates read from the database or a remote service**, as in hosted flag products. That adds a network or disk read
  to a turn, and a daemon would behave differently from what its configuration file says. Products built on TideRT can
  still flip gates per deployment through their own configuration.
- **Build tags.** They need a separate binary per combination, and an operator cannot try a feature without
  rebuilding.
- **Kubernetes `component-base/featuregate`.** Close to this design, but it brings a large dependency tree and
  `CamelCase` names that do not map to our `snake_case` settings. The model here is the same, in about 160 lines.

## 7. Documentation

`docs/versioning.md` has a section on feature gates that lists every gate with its level. A test fails if a
registered gate is missing from that list.

## 8. Delivery

One pull request: `runtime/pkg/feature`, the `features` setting, the check at start, the documentation and this RFC.
It registers no gate. The first feature behind a gate comes with its own pull request.
