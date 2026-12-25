---
id: client-manifest
---

# Client Manifest (`ui:`)

TideRT does not draw your screens: your product does, through the
[API](../api/api-your-interface.md). The `ui:` block is where an app tells
that interface how it wants to be shown, and where a few settings change
what the runtime itself does.

The runtime checks `ui:` when it compiles the app (an unknown key is an
error). The whole block, as written, comes back from
`GET /api/apps/{app_id}/manifest` to the app's owner and to an
administrator. `GET /v1/agents/{agent}` returns only part of it, under
`interface`: `client_tools`, `quick_prompts`, `slash_commands` and a few
`features`. Apart from the fields in the next table, the runtime does
nothing with `ui:`: each field is a setting your interface may read.

## What the runtime does with it

| Field | Effect in the runtime |
|---|---|
| `client_tools` | Tools the agent calls and your interface runs. See [A tool your interface runs](../api/api-your-interface.md#a-tool-your-interface-runs). |
| `tool_calls.inject_intent` | Adds an `intent` parameter to every tool, in which the model says why it makes the call. The runtime removes it before the tool runs; your interface can show it. |
| `features.show_work: false` | The conversation's events no longer carry the agent's text and reasoning as they stream: only the finished messages. |
| `features.choices: false` | For a WhatsApp number or a Telegram bot connected from an account, not for a [channel](../howtos/connect-a-channel.md): the agent's answers never carry tap-to-answer options. On by default. |
| `features.emoji: false` | For the same numbers and bots, and Messenger pages: the agent's answers are sent without emoji. On by default. |
| `activity` | Copied to the app's metadata, for an interface that shows the agent's activity. |

## `client_tools`

```yaml
ui:
  client_tools:
    - name: open_cart
      description: Open the customer's cart in the shop's page.
      parameters:              # JSON Schema of what the agent sends
        type: object
        properties:
          item: {type: string}
      timeout: 60              # seconds the agent waits for your answer (default 60)
    - name: show_products
      description: Show a list of products to the customer.
      display: true            # shown only: the agent does not wait for an answer
```

## Hints for your interface

The other fields change nothing in the runtime. They carry the app
author's intent to the interface that reads the manifest:

| Field | Meant for |
|---|---|
| `greeting` | The text shown before the first message. |
| `quick_prompts` | Suggestions shown on an empty conversation (`label`, `message`, `icon`). |
| `slash_commands` | `/`-commands for the composer (`command`, `description`, `template`). |
| `theme`, `visual`, `density` | Colours, font scale and spacing. |
| `features` (other keys) | Which controls to show: `voice`, `attachments`, `snippets`, `skills`, `slash_commands`… |
| `composer`, `thinking`, `tool_calls`, `context_ring`, `agent_rendering` | How to show the input, the reasoning, the tool calls and the context gauge. |
| `widgets`, `slots`, `tool_renderers`, `message_actions` | Declarative pieces of interface and the actions offered on a message. |
| `workspace` | A pane next to the conversation that shows the session's files. |

Every boolean in these blocks defaults to `false`: an interface that
follows the manifest shows only what the author turned on.

## Related

- [Plug in your interface](../api/api-your-interface.md)
- [App config](02-app-config.md)
- [YAML building blocks](../concepts/yaml-surface.md)
