---
id: let-installers-customize-modules
title: Let installers customize a module
sidebar_label: Let installers customize modules
description: Decide, module by module, whether the people who install your app can see and change its settings for their own copy.
---

Every module your app uses (a database connection, a knowledge base, an
MCP server, a channel...) runs with the config you gave it under
`tools.modules`. By default that is all: the people who use the app cannot
read or change it.

Sometimes each user should bring their own value: the folder a knowledge
base reads, the connection a database module uses. You can open one module
for that, and keep the others closed.

## Open one module

Set `editable: true` on the module's block:

```yaml
tools:
  modules:
    database:
      editable: true
      config:
        databases:
          - name: main
            kind: postgres
            dsn: "{{secret.DB_DSN}}"
```

It is off by default, and it is a choice per module: opening `database`
leaves every other module closed. The change takes effect once the app is
installed again or reloaded (`tide app-reload <app>`).

## What a user's interface does

Two routes of the runtime's API read and write a user's own settings:

| Route | What it does |
| --- | --- |
| `GET /api/apps/{app}/module-settings` | Lists the open modules that declare a config schema: `modules: [{module_id, description, schema, value}]`. `value` is your config with this user's changes on top; a field the schema marks `format: password` reads `••• set`. |
| `PUT /api/apps/{app}/modules/{module}/config` | Saves the user's settings for this module, sent as the whole config object. Only the fields that differ from yours are stored. A secret sent back as `••• set` keeps its value. |

A closed module answers `403 module_locked`; a module that the app does
not declare, `404`. The settings belong to the user who sent them: another
user of the same app keeps your values.

## When the changes are used

A user's settings replace yours in their calls only while BYOK is on for
the app (`PUT /api/apps/{app}/byok` with `{"enabled": true}`; the app's
`byok` field says whether it is). With BYOK off they are kept but not used,
and every call runs with your config. The `channels` module is the
exception: its per-user settings, such as a schedule, are used either way.

## Going further

- [App Configuration → tools.modules](../language/02-app-config.md#toolsmodulesid-moduleblock) -
  the full field reference for a module block, including `editable`
- [Locked settings reference](../reference/runtime/locked.md) - the related
  lock for how your app talks to its AI model, not its other modules
