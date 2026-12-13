---
id: mcp
---

# MCP - Model Context Protocol

The `mcp` module connects external MCP servers. Their tools become
**virtual** TideRT tools (naming like `mcp_<server>__<tool>`),
not a fixed catalog of `mcp.connect` / `mcp.call_tool` agent
actions.

| Property | Value |
|----------|-------|
| Module id | `mcp` |
| Fixed agent tools | none (dynamic) |
| Transports | stdio / SSE / HTTP (Go client) |

## Configure servers

```yaml
tools:
  modules:
    mcp:
      config:
        auto_install: false
        servers:
          filesystem:
            transport: stdio
            command: npx
            args: ["-y", "@modelcontextprotocol/server-filesystem", "/tmp"]
  capabilities:
    grant:
      - module: mcp
```

Servers in the runtime's catalog can be installed once per user and
referenced by short name; see
[Install an MCP server](../howtos/install-an-mcp-server.md).

## Remote servers (SSE / streamable HTTP)

A server that already runs somewhere else - not something TideRT spawns
as a local process - connects over the network instead of `stdio`:

```yaml
tools:
  modules:
    mcp:
      config:
        servers:
          hosted:
            transport: streamable_http   # or: sse
            url: "https://example.com/mcp"
            headers:
              Authorization: "Bearer {{secret.HOSTED_MCP_TOKEN}}"
            timeout: 30                  # seconds, default 30
```

`command`/`args`/`env` only apply to `stdio` (they spawn the process);
`url`/`headers` only apply to `sse`/`streamable_http` (there's nothing to
spawn). Pick `streamable_http` unless the server specifically documents
itself as SSE-only - it's the newer of the two wire formats. `headers` is
a plain map, most often used for a bearer token the same way any other
secret is referenced (`{{secret.X}}`).

For a server that needs a real OAuth exchange rather than a static bearer
token, an inline `auth:` block (`type`, `client_id`, `client_secret`,
`scopes`, `authorize_url`, `token_url`, `pkce`, ...) exists for advanced
cases, but prefer the catalog's managed OAuth install flow first - it's what
the [install howto](../howtos/install-an-mcp-server.md) covers, and it
avoids hand-rolling a token refresh cycle in your own app.

## Tools of a host application

An application that embeds the daemon exposes its own tools over MCP and has
them called with its signed-in user's token:

```yaml
          myapp:
            transport: streamable_http
            url: "https://myapp.example.com/api/mcp"
            auth:
              type: host_token
```

Its backend deposits the user's token, and again before it expires:
`POST /api/apps/{app}/mcp/{server}/oauth-token` with
`{"access_token": "…", "expires_in": 3600}`. The token is kept for that user,
app and server only. Each user has their own connection, and without a valid
token the tools are not available.

## How agents call MCP tools

Once connected, tools appear in the tool index like any other
module action (subject to injection mode and grants). Use
`search_tools` / `get_tool` / direct call / `execute_tool`.

Resources and prompts may be exposed as additional virtual tools
when the server advertises them.

## Related

- [mcp module](../reference/modules/mcp.md)
- [Install an MCP server](../howtos/install-an-mcp-server.md)
- [YAML building blocks](../concepts/yaml-surface.md)
