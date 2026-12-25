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

The install answers `201` with `server` and `requires_connect`.
`secrets` are stored sealed, never returned.

A server started with `command` (stdio) runs a program on the host, so
only a caller who may act on the host installs one: anyone when
authentication is off, an administrator when it is on. It is also refused
with `403 module_disabled` when the runtime's config turns the `bash`
module off.

For a remote server, send `url` instead of `command`. With
`"auth_type":"oauth2"` the answer also carries `connect_url`
(`/api/mcp/servers/{id}/connect`): call it with `POST`, open the
`auth_url` it returns, and the provider sends the user back to the
runtime, which stores the token.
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

## Reasoning models - keep `max_tokens` high enough

OpenAI reasoning models (`gpt-5*`, `o1`, `o3`) spend part of the output
budget on internal reasoning **before** they write text or call a tool.
With `max_tokens` set too low, you see empty assistant turns and no tool
call. Leave it unset, or keep it at `4096` or more:

```yaml
agents:
  - id: main
    brain:
      provider: openai
      model: gpt-5-mini
      max_tokens: 4096     # don't go below this for MCP-heavy apps
```

When `max_tokens` is unset, the runtime asks for up to 64,000 output
tokens, lowered to the room left in the model's context window, so the
provider's own default never cuts a turn short.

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
