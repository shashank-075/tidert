---
id: examples-index
title: Examples
---

# Examples

Working YAMLs, each written against the real compiler and module
behavior. The full collection, with deeper context, is in
[Language examples](../language/15-examples.md); this
section is the curated subset that backs the doc's recipes.

## Smallest possible app

The minimum that compiles and runs:

```yaml title="app.yaml"
app:
  app_id: smallest
  name: Smallest

agents:
  - id: a
    role: assistant
    brain:
      provider: ollama
      model: qwen2.5:7b-16k
      backend: openai_compat
      config:
        base_url: http://localhost:11434/v1
        api_key: ollama
    system_prompt: "Reply with exactly one word: pong."
```

`qwen2.5:7b-16k` is `qwen2.5:7b` with a 16384-token window;
[Getting started](../language/01-getting-started.md) shows how to make
it. Ollama's default 4096-token window is too small for the runtime's
instructions.

Deploy + chat (`tide` reaches the daemon at the `server.host` and
`server.port` of `~/.tide/config.yaml`, or `http://127.0.0.1:8000` without
that file; set `TIDE_URL` to point elsewhere):

```bash
tide install smallest.yaml
tide chat smallest
```

## Canonical 8-block reference

The example documented in
[Language - Minimal example](../language/02-app-config.md#minimal-valid-sketch)
exercises every top-level block. Use it as a template when
authoring a new YAML.

## Real-world examples

For production-shape apps (multi-agent, knowledge bases, channels, sandboxed
MCP, credentialed brains), see
[Language examples](../language/15-examples.md). Each example
there names the modules it requires, the credentials it expects,
and the deploy command.

## Verifying an example yourself

The most reliable check for any YAML in these docs:

1. Save it to a file.
2. `tide install <file>` - the daemon compiles it server-side;
   a failure here means the YAML is structurally wrong.
3. `tide chat <app-id>` and send the prompt shown in the
   example - the TUI streams the reply the same way a real
   session would.
