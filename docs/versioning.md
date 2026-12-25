---
id: versioning
title: Versioning and stability
---

# Versioning and stability

TideRT ships under semantic versioning at the release level
and an explicit YAML language version (`schema_version`).

## Manifest version

A manifest names the version of its format at the top:

```yaml
schema_version: 1
```

This runtime compiles version 1. A manifest without the field is read as
version 1. A higher number stops the compiler with
`schema_version N is newer than this runtime`: the manifest was written for
a later TideRT. `schema_version: 2`, the number this format carried before
TideRT's first release, still compiles with a warning; write `1`.

### What "frozen" means

For the lifetime of `schema_version: 1`:

- **No required field is added.** Every existing YAML keeps
  parsing without modification.
- **No required field is removed.** Every field documented under
  [Language](language/) keeps doing what it did.
- **No field type is narrowed.** A field that accepts a string
  today won't reject the same string after an upgrade.
- **Default values are stable.** If a field's default changed, the
  daemon would emit a deprecation warning and honour the previous
  default for at least one minor release.

### What CAN change

- **New optional fields.** A new YAML key under any block, with a
  safe default, can land in any release.
- **New modules.** New entries are added to `tools.modules.<id>`.
  Existing modules don't go away without deprecation.
- **New `runtime.mode` values.** Adding modes is backward-compat;
  removing is not.
- **New CLI sub-commands.** `tide ...` grows over time.
- **Internal implementation.** Everything inside the daemon -
  the SQL schema, the IPC protocol between worker and child
  processes, the cache file layout - is internal and may change
  in any release.

### Deprecation policy

A field deprecated in `1.X.0` continues to work and emit a
warning. It is removed no sooner than `1.(X+2).0`. Deprecations
are listed in the release notes published with each minor.

## Daemon version

The daemon's own version follows SemVer (`MAJOR.MINOR.PATCH`).
The public HTTP API (`/v1`) is described in [the API](api/api-index.md);
other routes of the runtime are internal and may change between
releases.

## The `/v1` API

Applications are built on `/v1`, so it does not break under them. For the
lifetime of `/v1`:

- **Nothing is removed or renamed.** A route, a request field, a response
  field, an SSE event, an event field, an error code or a value a field
  takes today stays, with the same name.
- **Nothing changes type or meaning.** A field that holds a string keeps
  holding a string, and a status that means "the turn ended" keeps meaning
  it.
- **A request that works keeps working.** No optional request field becomes
  required, and no value accepted today is refused after an upgrade.

### What can be added

- New routes, new optional request fields and new response fields.
- New SSE events, and new fields on existing events.
- New error codes, and new values of a field that lists its values (a
  `status`, a `kind`, a `code`).

A client therefore ignores an event, a field or a value it does not know,
and shows an unknown error code through its `message`. A client written
this way keeps working across every `/v1` release.

### When something has to break

A change that would break a client goes into a new version, `/v2`, served
next to `/v1`. `/v1` keeps working for at least 12 months after `/v2` is
released, and the release notes announce its end date.

What sits behind an experimental [feature gate](#feature-gates) is outside
this promise; its page in the API says so.

The build holds this promise. A test fails when a route or a field
published in `/v1/openapi.json` is removed or renamed, and another when `/v1`
sends an event or an event field that the
[event reference](api/api-your-interface.md#4-render-each-sse-event) does
not name.

## Root-level aliases

Two flat root keys are still accepted directly - `modules:` and
`capabilities:`, folded into `tools.modules` / `tools.capabilities`
at compile time. Nothing else at the root is aliased: any other
flat top-level key (an old `execution:`, `channels:`, ...) is an unknown-key compile error, not a silent reshape. See
[App Configuration → Top-level blocks](language/02-app-config.md#top-level-blocks-appdefinition)
for the two real aliases in full.

## Feature gates

A feature that is not stable yet sits behind a gate. Its level sets the default:

| Level | Default | Promise |
|---|---|---|
| Experimental | off | None: it may change or disappear in any release |
| Beta | on | Behaviour may still change; each change is in the release notes |
| Stable | on, cannot be turned off | No breaking change outside a major version |
| Deprecated | off | Removed in the next release |

Turn a gate on or off in the daemon's configuration file:

```yaml
features:
  parallel_planning: true
```

or with an environment variable, which wins over the file:

```
TIDE_FEATURES__PARALLEL_PLANNING=true
```

A name the daemon does not know stops it at start, with the list of the gates it has. At start the daemon logs every
gate that is on and not stable.

### Gates in this release

| Gate | Level | Since | Owner | What it does |
|---|---|---|---|---|
| `channel_plugins` | experimental | 0.1.0 | runtime | Channels that run as separate plugin processes, hosted by `tide-background` |

## Module API

Each module exposes a name, a description, and a set of actions
(each with its own param schema and risk level) that becomes part
of the `schema_version: 1` contract once published. Anything a
module doesn't expose as an action is free to change between
releases.
