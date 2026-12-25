---
id: connector
title: connector Module
sidebar_label: connector
sidebar_position: 12
description: Native connectors (Gmail, Slack, Google Sheets, …) as agent tools.
---

# connector

Integrations with outside services (Gmail, Slack, Google Sheets, Notion,
GitHub…) that run as **native agent tools**, with each user's own account.

## Requirements

Connectors are served by a separate **connector service**: it holds the
integrations, each user's OAuth connections, and runs the calls. The
runtime reaches it with two environment variables:

```bash
TIDE_CONNECTORS_URL=https://connectors.example.com
TIDE_CONNECTORS_SECRET=...        # shared secret between the runtime and the service
```

TideRT does not include a connector service yet. Without these variables
the `connector` module exposes no tools, and the `/api/connectors/*`
routes have nothing to serve. Until then, reach outside services through
their MCP servers ([mcp](mcp.md)).

## Connectors or MCP

When a connector service is connected, a connector needs **no server
URL**, the user connects the account in one click, and its actions show up
as ordinary tools. Prefer `connector` over [`mcp`](mcp.md) when a
connector fits; use `mcp` for a service no connector covers.

## How it works

The `connector` module has **no configuration** and declares no connector list:
you just grant it. Which connectors are usable is resolved **per user**, from the
accounts each user has connected - not from the YAML. This is deliberate:

- **Per user.** Every user of the app connects their own accounts, so a shared
  app serves each person with their own Gmail, their own Slack.
- **No redeploy.** Connecting or disconnecting an account goes through the
  runtime's connectors API; it never edits the app or triggers a rebuild.
- **Live tools.** Each turn, the runtime injects the exact set of connected
  connectors and their tools for that user, and tells the agent it may call them
  directly. Tool names (`connector_<service>_<action>`, e.g.
  `connector_gmail_send_message`) appear dynamically once an account is
  connected - they are never a fixed list in the YAML.

To make a connector available, your interface sends the user through
`GET /api/connectors/connect` (OAuth), and the account is associated with the app. It becomes usable
immediately - no YAML change.

## Declaring required connectors

An app can declare the connectors it **needs** under `constraints.required`:

```yaml
tools:
  modules:
    connector:
      constraints:
        required: [gmail, slack]
```

This drives the **first-run setup form**: when a user opens the app, they're shown
each required connector and prompted to connect it - so a user of a published app
knows exactly what to set up. It never hard-blocks the app (a connector the user
hasn't connected simply exposes no tools until they do); it prompts. Leave it as
bare `connector: {}` only when the app works with whatever the user happens to
connect.

## A working app

Compiles as-is. The brain calls the provider directly with your key; on a runtime connected to a TideRT gateway, use a model the gateway serves instead (see [where the model runs](../../language/03-agents.md#where-the-model-runs-directly-or-through-your-gateway)).

```yaml
app:
  app_id: inbox_helper
  name: Inbox Helper
runtime:
  mode: conversation
  entry_agent: main
agents:
  - id: main
    system_prompt: |
      Help the user manage email. Use the connected Gmail connector's tools to
      read and send messages once the user has connected their account.
    brain:
      provider: openai
      backend: openai_compat
      model: gpt-4.1
      config:
        api_key: "{{secret.OPENAI_API_KEY}}"
        base_url: https://api.openai.com/v1
tools:
  modules:
    connector: {}
  capabilities:
    default_policy: auto
    grant:
      - module: connector
```

Until the user connects an account, the module loads but exposes no connector
actions - the runtime simply injects nothing for services that aren't connected.

## Related

- [mcp](mcp.md) - raw MCP servers, the fallback when no connector fits
- [channels](channels.md) - inbound connector *events* for background apps
