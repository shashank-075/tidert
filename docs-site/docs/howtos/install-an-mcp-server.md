---
id: install-an-mcp-server
title: How to install an MCP server
---

# How to install an MCP server

TideRT ships a catalog of well-known MCP servers. You install one
once for your user, give it the credential it needs, and your agents
reference it from any `app.yaml` by its short name. For anything else,
declare the server inline in YAML.

This page covers both paths end-to-end.

## Path 1 - Install from the catalog

The right path when the server you want is in the catalog: the runtime
already knows its package, transport and credentials, and only asks for
your own token.

These calls go to a local runtime; on one that asks for a key, add
`-H "Authorization: Bearer <key>"`. List the catalog, then read what
one server needs:

```bash
curl http://127.0.0.1:8000/api/mcp/catalog
curl http://127.0.0.1:8000/api/mcp/requirements/github
```

Install it with its credentials:

```bash
curl http://127.0.0.1:8000/api/mcp/servers \
  -H "Content-Type: application/json" \
  -d '{"server_id":"github","credentials":{"token":"ghp_..."}}'
```

Servers come in three flavours:

- **No auth needed** (`fetch`, `memory`, `sequential_thinking`): nothing
  to send. `filesystem`, `git` and `sqlite` only ask for a path.
- **Personal token** (`github`, `notion`, `linear`, `clickup`, `stripe`,
  `vercel`, `cloudflare`, `apify`, ...): the requirements answer names
  the key to send.
- **OAuth** (`gmail`, `google_drive`, `google_calendar`, `slack`,
  `notion`): `POST /api/mcp/servers/{id}/connect` returns the URL that
  finishes the browser round-trip.

After the install the runtime probes the server; `POST
/api/mcp/servers/{id}/test` runs the probe again.

To serve your own catalog to every runtime of a team, point
`apps.hub.url` in the runtime config at a catalog server. It is empty by
default, and the built-in catalog is used.

## Path 2 - Inline custom server in `app.yaml`

For servers that aren't (yet) in the catalog or that have very
specific needs (private internal server, forked package, custom
flags), declare the full config under `modules.mcp.config.servers`
in your `app.yaml`.

```yaml
tools:
  modules:
    mcp:
      config:
        servers:
          my-internal-server:
            transport: stdio                  # stdio | sse | streamable_http
            command: npx
            args: ["-y", "@my-org/private-mcp"]
            env:
              MYORG_API_KEY: "{{secret.MYORG_KEY}}"
            rate_limit_rpm: 30
            middleware: []
```

The daemon installs the npm/pip package, registers the server,
and connects on first agent turn. The same `rate_limit_rpm` /
`middleware` knobs as catalog servers apply.

## Referencing installed servers from `app.yaml`

Once a server is installed via Path 1, **you don't repeat its
configuration** in your `app.yaml`. Use the short name:

```yaml
tools:
  modules:
    mcp:
      config:
        servers:
          - github                # reference daemon-managed install
          - notion
          - filesystem
```

Or as a dict (lets you tack on per-server overrides):

```yaml
tools:
  modules:
    mcp:
      config:
        servers:
          github: {}              # reference, no overrides
          notion:
            rate_limit_rpm: 30    # only override the rate limit
          my-internal-server:     # inline custom (Path 2 above)
            transport: stdio
            command: ...
```

A bare id in YAML resolves **per caller**: first against a server
*you* installed (never another user's install,
even if they used the same id), then against TideRT's built-in
catalog defaults. A teammate running the same app without having
installed `github` themselves falls through to the catalog entry
(or gets nothing, if `github` isn't a catalog id) - installing is
personal, not something one install does for the whole app. If
nothing matches for that caller, the server's tools are simply
missing from the agent (check `GET /api/mcp/servers`).

## Discovering what's referenceable

`GET /api/mcp/servers` lists the servers you installed, and
`GET /api/mcp/catalog` the catalog. Use their `server_id` values in
your app YAML.

## Reasoning models - bump `max_tokens`

If your agent uses an OpenAI reasoning model (`gpt-5*`, `o1`, `o3`), keep `max_tokens` ≥ `4096`. These models burn
part of the budget on internal reasoning **before** producing
visible output or tool calls; leave `max_tokens` unset or too low
(the daemon doesn't apply its own default - an unset value is
passed straight through, so the provider's own default applies)
and you'll often see empty assistant turns and no tool invocation.

```yaml
agents:
  - id: main
    brain:
      provider: openai
      model: gpt-5-mini
      max_tokens: 4096     # don't go below this for MCP-heavy apps
```

Non-reasoning models (Claude, GPT-4o, DeepSeek v3, Llama)
are unaffected - they spend the budget on visible output directly,
so a low or unset `max_tokens` doesn't starve them the same way.

## When the install fails

Common cases and their fixes:

| Symptom | Root cause | Fix |
|---|---|---|
| `'uvx' is not on PATH` | `uv` not installed on the host | macOS: `brew install uv` ⋅ Linux: `curl -LsSf https://astral.sh/uv/install.sh \| sh` ⋅ Windows: `powershell -c "irm https://astral.sh/uv/install.ps1 \| iex"` |
| `'npx' is not on PATH` | Node.js missing on the host | Install Node.js from [nodejs.org](https://nodejs.org/) or your package manager |
| `npm install failed: 404` | Upstream package was removed or renamed | Pick a different catalog entry or use Path 2 with the correct package name |
| `HTTP 401 Unauthorized` | Server requires auth not yet provided | Send the credentials again: `PUT /api/mcp/servers/{id}` |
| `HTTP 404 ... (SDK reports "Session terminated")` | The MCP endpoint URL is incorrect or has been retired | Verify the URL with the publisher; remove + reinstall with the correct address |
| `MCP error -32603: Invalid response format` | Transport mismatch - server speaks legacy HTTP+SSE but client opened `streamable_http` (or vice versa) | Switch `transport:` to the form the server actually speaks (`sse` ↔ `streamable_http`) |
| `Server X is already installed` | A previous install succeeded but the row is still there | `DELETE /api/mcp/servers/{id}` then install again, or keep the existing one |

For the full troubleshooting reference, see the
[mcp module reference](../reference/modules/mcp.md).
