---
id: install-an-mcp-server
title: How to install an MCP server
---

# How to install an MCP server

An MCP server reaches your agents in one of two ways: declared in
the app's `app.yaml`, the same for every user, or installed by one
user for themselves, with their own credentials.

## Path 1 - Declare the server in `app.yaml`

The usual path. Declare the full config under
`tools.modules.mcp.config.servers`:

```yaml
tools:
  modules:
    mcp:
      config:
        servers:
          github:
            transport: stdio                  # stdio | sse | streamable_http
            command: npx
            args: ["-y", "@modelcontextprotocol/server-github"]
            env:
              GITHUB_PERSONAL_ACCESS_TOKEN: "{{secret.GITHUB_TOKEN}}"
            rate_limit_rpm: 30
          docs:
            transport: streamable_http
            url: https://mcp.example.com/mcp
  capabilities:
    grant:
      - module: mcp
```

`grant: module: mcp` lets the agent use every tool of these servers
without asking, destructive ones included. To make some tools wait for
a person, list them by their own name; see
[Choose which MCP tools run](../language/04d-mcp.md#choose-which-mcp-tools-run-wait-or-are-refused).

The runtime starts each local server (`npx` and `uvx` fetch the
package on first use) and connects on the first agent turn.

## Path 2 - Install a server for one user

When each user brings their own account, the user installs the
server once through the runtime API. These calls go to a local
runtime; on one that asks for a key, add
`-H "Authorization: Bearer <key>"`.

```bash
curl http://127.0.0.1:8000/api/mcp/servers \
  -H "Content-Type: application/json" \
  -d '{"server_id":"github","command":"npx",
       "args":["-y","@modelcontextprotocol/server-github"],
       "secrets":{"GITHUB_PERSONAL_ACCESS_TOKEN":"ghp_..."}}'
```

`secrets` are stored sealed, never returned. For a remote server,
send `url` instead of `command`; with `"auth_type":"oauth2"`, the
answer carries a `connect_url` that finishes the browser round-trip.
`POST /api/mcp/servers/{id}/test` checks that the server starts and
lists its tools.

The app then references the server by its id, without repeating its
configuration:

```yaml
tools:
  modules:
    mcp:
      config:
        servers:
          - github                # this user's own install
```

A bare id resolves **per caller**, to the server *that user*
installed, never another user's install, even with the same id. A
user who has not installed it gets no tools from it.
`GET /api/mcp/servers` lists the caller's installs.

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
| `npm install failed: 404` | Upstream package was removed or renamed | Fix the package name in `args` |
| `HTTP 401 Unauthorized` | Server requires auth not yet provided | Send the credentials again: `PUT /api/mcp/servers/{id}` |
| `HTTP 404 ... (SDK reports "Session terminated")` | The MCP endpoint URL is incorrect or has been retired | Verify the URL with the publisher; remove + reinstall with the correct address |
| `MCP error -32603: Invalid response format` | Transport mismatch - server speaks legacy HTTP+SSE but client opened `streamable_http` (or vice versa) | Switch `transport:` to the form the server actually speaks (`sse` ↔ `streamable_http`) |
| `Server X is already installed` | A previous install succeeded but the row is still there | `DELETE /api/mcp/servers/{id}` then install again, or keep the existing one |

For the full troubleshooting reference, see the
[mcp module reference](../reference/modules/mcp.md).
