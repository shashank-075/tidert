---
id: filesystem
title: filesystem Module
sidebar_label: filesystem
description: Read, write, edit, list and search files under the session workdir.
---

# filesystem

Read, write, edit and search files in the agent's own workdir. This is the
module an app uses to work on a project: source files, config, generated
output. Git-backed change tracking is the separate [workspace](workspace.md)
module; shell file ops like `mv`/`cp` live in [bash](bash.md).

:::tip Exact tools and parameters
Ask the running system, never a list on this page: **`catalog.describe_module filesystem`**
returns the real tools, every parameter (type, required, allowed values, default)
and a copy-ready example, straight from the registry the compiler validates
against. This page is the *why and when*; the catalog is the *what*, and it can
never be out of date.
:::

Tools, at a glance: `read`, `write`, `edit`, `multi_edit`, `glob`, `grep`,
`delete`. (Names only - for their parameters use `catalog.describe_module`.)

## Editing structured files (YAML / JSON)

`edit` matches exactly first, with a whitespace-tolerant fallback for prose. On
`.yaml`/`.yml`/`.json` that fuzzy fallback is **off**: indentation is structure,
so a near-match is refused with a re-read hint rather than silently reindented
into the wrong nesting. If an edit on a config file fails, re-read the lines and
copy the exact text - don't rewrite the whole file.

For large JSON, prefer `edit` with a `patch` (RFC 6902) over re-emitting the
document.

## Mounts: a second, read-only reference folder

`config.mounts` gives every agent a second root it can read but never write -
reference material that ships with the app (docs, examples, a knowledge folder),
kept separate from the workdir the app is actually building in.

```yaml
tools:
  modules:
    filesystem:
      config:
        mounts:
          - name: knowledge
            path: knowledge   # a folder in the app's own bundle
```

Once declared, a plain workdir `grep`/`glob` (no `mount` param) **automatically
also searches every mount**, and any hit inside a mount comes back with a
`mount:<name>/...` prefix in its path - so you can tell a reference hit from a
workdir hit and read it back by that exact path. Pass the `mount` param only to
restrict a search to one mount. `write`/`edit`/`delete` inside a mount are always
rejected. Full sandboxing rules: [Workdir Sandbox](../runtime/workdir-sandbox.md#mounts-a-second-read-only-folder-independent-of-the-workdir).

## A working app

A minimal app that grants the whole filesystem surface and tells the agent how
to use it. Compiles as-is. The brain calls the provider directly with your key; on a runtime connected to a TideRT gateway, use a model the gateway serves instead (see [where the model runs](../../language/03-agents.md#where-the-model-runs-directly-or-through-your-gateway)).

```yaml
app:
  app_id: file_assistant
  name: File Assistant
runtime:
  mode: conversation
  entry_agent: main
agents:
  - id: main
    system_prompt: |
      You manage files in the workspace. Explore with glob and grep, read before
      you change, edit for small changes, write for new files, multi_edit for
      several spots at once, delete to remove a path.
    brain:
      provider: openai
      backend: openai_compat
      model: gpt-4.1
      config:
        api_key: "{{secret.OPENAI_API_KEY}}"
        base_url: https://api.openai.com/v1
tools:
  modules:
    filesystem: {}
  capabilities:
    grant:
      - module: filesystem
        tools: [read, write, edit, multi_edit, glob, grep, delete]
```

## Related

- [Built-in tools](../../language/04b-builtin-tools.md)
- [bash](bash.md) - shell file ops (`mv`, `cp`, ...)
- [workspace](workspace.md) - git-backed change tracking
- [Workdir Sandbox](../runtime/workdir-sandbox.md) - `allowed_paths` and `mounts`
