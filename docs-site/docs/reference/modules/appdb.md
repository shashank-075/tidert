---
id: appdb
title: appdb Module
sidebar_label: appdb
description: "SQL on a SQLite database the runtime keeps in the session's folder."
---

# appdb

Gives the agent a SQLite database with nothing to connect: no account, no
URL. The file is created on first use in the session's working folder, so
sessions that share a working folder share the database (see
`runtime.workdir_mode` in [App config](../../language/02-app-config.md)).

## Enable

```yaml
tools:
  modules:
    appdb: {}
  capabilities:
    grant:
      - module: appdb
```

## Actions

| Action | Risk | Parameters | Returns |
|---|---|---|---|
| `run_sql` | high | `sql` (string, required): the SQL to run. Several statements separated by `;` are allowed for schema work. | The rows of a `SELECT`. |

Full SQLite: `CREATE`/`ALTER`/`DROP TABLE`, indexes, joins, transactions,
JSON functions and full-text search.

The action is `high` risk: with the default policy it needs a grant, and
an approval if your `max_risk_level` is lower. To let the agent read but not
write, keep the grant and ask for approval on writes with a
[tool hook](../../language/31-tool-hooks.md).

For a database you already run (Postgres, MySQL), use
[database](database.md).
