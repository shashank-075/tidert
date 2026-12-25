---
id: mcp
---

# MCP - Model Context Protocol

The `mcp` module connects external MCP servers. Their tools become
**virtual** TideRT tools, not a fixed catalog of `mcp.connect` /
`mcp.call_tool` agent actions. A tool `refund_order` of the server
`shop` is offered to the model as `mcp_shop__refund_order`, and the API
and the event log name it `mcp_shop.refund_order`.

| Property | Value |
|----------|-------|
| Module id | `mcp` |
| Fixed agent tools | none (dynamic) |
| Transports | stdio / SSE / HTTP (Go client) |

## Protocol versions

The runtime speaks MCP `2026-07-28` and every revision before it. There is
nothing to configure: each connection uses the newest revision both sides
know.

- **`2026-07-28`**: no session and no handshake. Each tool call is one
  request that stands on its own, so your server can run as several
  instances behind a load balancer.
- **Older revisions**: the runtime asks a server once which revision it
  speaks. For the next hour, new connections to a server that needs the
  handshake open with it at once.

## Tools that ask, report and change

There is nothing to configure. These work when your server speaks MCP
`2026-07-28`.

- **A tool asks the user a question.** Your tool answers with an
  elicitation request instead of a result. The user sees it in the
  conversation as a form, or as a yes or a no. The runtime then calls the
  tool again with the answer. The time the user takes does not count
  against the tool's time limit. If they refuse, your tool receives
  `decline`. If they do not answer, the tool is not called again and the
  agent is told. With an older server, or when no user can be asked, the
  runtime does not offer questions or the call ends with an error that
  says so.
- **A tool shows how far it has gone.** Send progress notifications with
  the token of the call. The conversation receives them as
  [`tool.progress`](../api/api-your-interface.md) events, two a second at
  most for each call. Older servers can send them too.
- **A server adds or removes a tool.** Declare `listChanged` for your
  tools. The runtime reads the list again as soon as the server announces
  a change. If the announcement cannot reach it, for example because a
  proxy cut the stream, the runtime still reads the list every two
  minutes.

## Tools that show a screen

A tool can show the user a page of its own, such as a board, a map or a
form. This is the MCP Apps extension (`2026-01-26`). Turn it on for each
server, when your interface can display the pages:

```yaml
          shop:
            transport: streamable_http
            url: "https://shop.example.com/mcp"
            screens: true
```

It is off by default because a server may shorten its answer when it
believes that a page is shown. Leave it off for an agent that answers on
Telegram or WhatsApp.

With it on, a call to a tool that names a page has a `screen` in its
[`tool.result`](../api/api-your-interface.md) event and in the
conversation's messages: the page's `uri`, and the tool's `result` as
the server wrote it. See
[Show the screen of a tool](../api/api-your-interface.md#show-the-screen-of-a-tool).

A server can also say who may call a tool, with `_meta.ui.visibility`. A
tool that is only for `app` is never offered to the agent, whether
`screens` is on or not. A tool that is only for `model` cannot be called
by a page.

## Configure servers

```yaml
tools:
  modules:
    mcp:
      config:
        servers:
          filesystem:
            transport: stdio
            command: npx
            args: ["-y", "@modelcontextprotocol/server-filesystem", "/tmp"]
  capabilities:
    grant:
      - module: mcp
```

A user can also install a server once for themselves and apps then
reference it by its id; see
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
cases, but prefer a per-user install with its OAuth connect flow - it's what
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

## Choose which MCP tools run, wait or are refused

A rule names an MCP tool under `module: mcp`, by the tool's own name,
as its server lists it:

```yaml
tools:
  capabilities:
    default_policy: auto
    grant:
      - module: mcp
        tools: [get_order]
    approve:
      - module: mcp
        tools: [refund_order]
        reason: "Refunds need a person's OK."
    deny:
      - module: mcp
        tools: [delete_customer]
```

- A name matches that tool on **every** server of the app.
- The full name, `mcp_shop__refund_order` or `mcp_shop.refund_order`,
  never matches: `tide install` warns with `TRT-W0016` and the name to
  write.
- `module: mcp` without `tools` matches every tool of every server.
  As a `grant`, it also lets the agent use tools above
  `max_risk_level`: a tool named `delete_…` then runs without asking.
  List the tools you grant, and put the ones that change data under
  `approve` or `deny`.

The runtime reads a tool's risk from its server: a tool marked
destructive, or named `delete_`, `drop_`, `remove_`… is high risk; one
marked read-only, or named `get_`, `list_`, `search_`… is low risk;
any other is medium.

## How agents call MCP tools

Once connected, tools appear in the tool index like any other
module action (subject to injection mode and grants). Use
`search_tools` / `get_tool` / direct call / `execute_tool`.

A server's list is read to its last page, and read again every two
minutes. A parameter that points to a shared definition
(`"$ref": "#/$defs/Address"`) reaches the model with that definition
written in place.

Resources and prompts may be exposed as additional virtual tools
when the server advertises them.

## Related

- [mcp module](../reference/modules/mcp.md)
- [Install an MCP server](../howtos/install-an-mcp-server.md)
- [YAML building blocks](../concepts/yaml-surface.md)
