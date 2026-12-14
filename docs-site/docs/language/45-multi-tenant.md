---
id: multi-tenant
---

# Install visibility: debug vs production

An `app_id` is globally unique - there is exactly one install row
per `app_id` on a daemon, never one row per user. What TideRT
actually gives you at install time is a **visibility** state
machine (`production` / `debug`) plus an **owner**, and it exists
for one purpose: letting you test a build before anyone else can
see it.

| Visibility | Set by | Who sees it | Who can run it |
|-------|-------|----------------|--------------------|
| `production` (default) | Any install that doesn't request `debug` | Everyone on the daemon | Everyone |
| `debug` | An install that requests `debug` (a test install) | Only the owner (and admins) | Only the owner (and admins) |

A test install lets its owner try an app before everyone on the daemon sees it.

## What "owner" means here

Installing sets `owner_user_id` from the caller's JWT automatically
- there's no request field to choose it. A `debug` install requires
an owner (the daemon rejects an anonymous debug install); a
`production` install can have an owner or not.

```jsonc
// POST /api/apps/install
{
  "source": "/srv/apps/my-app"
}
```

That's the whole request shape: `source`, a folder or an `app.yaml` on
the runtime's own machine. There's no `scope`
field, no `source_type`/`source_uri` split, and no CLI flag to
request a particular visibility: `tide install` always installs
at `production`. Only a test install requests `debug`.

## The debug → production lifecycle

1. **A test install** puts the app at `debug`,
   owned by the person testing it. It's invisible to everyone
   else - the default app listing hides `debug` installs
   entirely, and even an explicit lookup by ID returns "not
   found" for anyone but the owner.
2. **Publishing** promotes that same row from `debug` to
   `production` - a same-row flip, not a second install. Only the
   owner can promote it. Once promoted, everyone on the daemon can
   see and run it, and the app stays associated with that owner
   for `?mine=1` filtering afterward.

Because there's one row per `app_id`, a few conflicts are
enforced when you install again:

- You can't `debug`-install over an `app_id` that's already
  `production` (refused as a conflict).
- You can't `debug`-install an `app_id` someone else already holds
  at `debug` (refused as forbidden).
- You can't `production`-install over an `app_id` someone else
  owns, unless you're that app's publisher.

## Listing your own installs

```bash
GET /api/apps?mine=1        # only your own installs (debug + production)
GET /api/apps               # production installs, everyone's
GET /api/apps?include_debug=1   # also show debug installs (tooling)
```

## What this is not

There's no per-user private copy of a shared app: if you want
each user to get their own isolated instance of the same
template, that's a **separate install per `app_id`** you'd have
to name differently per user - the daemon has no built-in
mechanism for one `app_id` to resolve to different definitions
depending on who's asking.

Isolation *within* one shared app instance - so concurrent users
of the same production app don't see each other's data - comes
from two unrelated mechanisms:

- **Per-user credentials** - `credential.scope: per_user` stores
  a secret encrypted per `(user_id, provider)` - the only scope
  with real behavior today, see
  [credentials.md](../reference/runtime/credentials.md).
- **Per-session memory** - goals, facts, and tasks are keyed by
  session id, and a session belongs to one user, so two users'
  sessions never share state. See [Cognitive Memory](05-memory.md).

## Cross-references

- Per-user credentials (a different, unrelated per-user concept):
  [credentials.md](../reference/runtime/credentials.md)
- Per-session memory isolation:
  [Cognitive Memory](05-memory.md)
