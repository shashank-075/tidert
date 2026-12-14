---
id: advanced-19-slash-commands
title: "Advanced 19 - Slash command templates"
sidebar_label: "Advanced 19: Slash commands"
---

An app can offer its users `/`-commands: short words that expand into a
full instruction for the agent. They are declared under
`ui.slash_commands`, and your interface expands them: the runtime does not
read them, and `tide chat` does not either.

## How a template command works

| Declared with | Expanded by | LLM cost | Kept in history |
|---|---|---|---|
| `command` / `description` / `template` under `ui.slash_commands:` | Your interface: it fills `{{var}}` and sends the result as a normal message | 1 normal turn | Yes, as the user's message and the reply |

Your interface reads the commands from `GET /api/apps/{app_id}/manifest`.
`tide chat` has its own fixed commands, the same for every app:
`/sessions`, `/apps`, `/new`, `/theme`, `/help` and `/quit`.

Skills (`dev.skills`) are a different thing: the agent opens one itself
with the `use_skill` tool. See
[Bundle and skills](advanced-02-bundle-skills.md).

## The YAML - app-declared templates

```yaml title="app.yaml"
app:
  app_id: tuto-slash-commands
  name: Tuto - Slash Commands
  version: "1.0"

runtime:
  mode: conversation
  workdir_mode: none
  max_turns: 4
  timeout: 60
  tool_injection: direct

agents:
  - id: main
    role: assistant
    brain:
      provider: openai
      backend: openai_compat
      model: gpt-5-mini
      config:
        api_key: placeholder
        base_url: https://api.openai.com/v1
      temperature: 0.5
      max_tokens: 1024
    system_prompt: |
      You are a friendly assistant. When asked to greet
      someone, respond with brief greetings in multiple
      languages. When asked to summarise a text, produce a
      one-paragraph summary.

tools:
  modules: {}
  capabilities:
    default_policy: auto
    max_risk_level: low

# Variables referenced by ``{{name}}`` / ``{{text}}`` in
# template slash commands MUST be declared here, otherwise
# the compiler rejects the YAML with
# "placeholder references undefined variable".
dev:
  variables:
    name: "there"
    text: ""

ui:
  slash_commands:
    - command: /greet
      description: Greet someone in 3 languages.
      template: |
        Reply with a short greeting for {{name}} in three
        different languages. One line per language, format:
        `<language>: <greeting>`.

    - command: /summarise
      description: One-paragraph summary of a piece of text.
      template: |
        Summarise the following text in one paragraph
        (5-8 sentences max), keeping the most important
        facts:

        {{text}}
```

Three things to know:

- **Path matters.** `slash_commands:` lives under `ui:`,
  not under `runtime:` or `app:`. Putting it elsewhere
  silently registers nothing.
- **Variables must be declared.** Any `{{var}}` in a
  template must have a matching key in `dev.variables`. The
  declared value is the default; your interface supplies
  the real value. Without the
  declaration the compiler rejects the YAML with
  `placeholder '{{var}}' references undefined variable`.
- **Variable values are strings.** `dev.variables.name: "there"`
  works; `name: {description: ..., default: ...}` fails with
  *"schema error at 'dev.variables.name': Input should be a
  valid string"*.

## What your interface sends

When the user types `/greet Alex`, your interface looks up the template,
fills `{{name}}` with `Alex`, and sends the rendered text as a regular
message:

```text
Reply with a short greeting for Alex in three
different languages. One line per language, format:
`<language>: <greeting>`.
```

The runtime receives a normal message and never sees the `/greet` form.

## When to reach for a template command

Use a `ui.slash_commands` template when the LLM does the work but
the prompt follows a stable pattern: `/commit <msg>`,
`/translate <lang> <text>`, `/code-review <file>`,
`/explain <symbol>`. Your interface fills the variables before
sending; the agent gets a clean instruction without the user
typing the boilerplate.

A command that must not cost a model turn belongs in your interface:
it calls the API itself instead of sending a message.

## Going further

- Skills: declare one under `dev.skills` and the agent opens it with
  `use_skill` when it fits ([Advanced 2](advanced-02-bundle-skills.md)).
