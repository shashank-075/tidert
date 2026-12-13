---
id: mcp
title: mcp Module
sidebar_label: mcp
description: Connect MCP servers; their tools become virtual agent tools.
---

# mcp

Module available in app YAML. Connects to external MCP servers (stdio / SSE /
HTTP). Remote tools appear as virtual TideRT tools
(`mcp_<server>__<tool>` naming).

| Property | Value |
|----------|-------|
| Module id | `mcp` |
| Fixed RegisterTool list | none (dynamic virtual tools) |
| Config | `servers` map (+ optional `auto_install`) |

## Enable

```yaml
tools:
  modules:
    mcp:
      config:
        servers:
          example:
            transport: stdio
            command: npx
            args: ["-y", "some-mcp-server"]
  capabilities:
    grant:
      - module: mcp
```

Servers in the runtime's catalog, OAuth ones included, can be
installed once per user and referenced by short name; see
[Install an MCP server](../../howtos/install-an-mcp-server.md).

## Remote servers

`stdio` spawns a local process (`command`/`args`/`env`). `sse` and
`streamable_http` instead connect to a server already running somewhere
else, over `url` + `headers`:

```yaml
tools:
  modules:
    mcp:
      config:
        servers:
          hosted:
            transport: streamable_http
            url: "https://example.com/mcp"
            headers:
              Authorization: "Bearer {{secret.HOSTED_MCP_TOKEN}}"
```

Full field-by-field coverage, including the inline OAuth `auth:` block,
is on the [MCP language page](../../language/04d-mcp.md#remote-servers-sse--streamable-http).

## Related

- [MCP language page](../../language/04d-mcp.md)
- [Howto: install an MCP server](../../howtos/install-an-mcp-server.md)
