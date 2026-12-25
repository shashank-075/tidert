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
| Config | `servers` map |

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

A user can also install a server once for themselves and apps then
reference it by its id; see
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

## Files for the user

A tool gives the user a file by returning a resource whose `annotations.audience`
contains `user`: an embedded resource, a `resource_link` over `https`, or a
`resource_link` the server answers to with `resources/read`.

```json
{
  "content": [
    { "type": "text", "text": "The invoice is ready." },
    {
      "type": "resource_link",
      "uri": "https://files.example.com/invoice-42.pdf",
      "name": "invoice-42.pdf",
      "mimeType": "application/pdf",
      "annotations": { "audience": ["user"] }
    }
  ]
}
```

The file is stored with the conversation and listed in `files`, on the
`tool.result` event and on the answer of a request that waits for the turn. The
agent is told that the file was given and does not read it; add `assistant` to
the audience when it must. One result carries up to 32 MB of files, and a link
to a private network address is refused.

## Related

- [MCP language page](../../language/04d-mcp.md)
- [Howto: install an MCP server](../../howtos/install-an-mcp-server.md)
