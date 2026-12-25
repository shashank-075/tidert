---
id: llm_provider
title: LLM providers (brain config)
sidebar_label: llm_provider
description: Brain / LLM stack configuration.
---

# LLM providers

LLM access is configured per agent via `brain:`.

Typical brain fields: `provider`, `model`, `backend`, `config`
(`base_url`, `api_key`, ...), and temperature / token limits.

Supported paths include OpenAI-compatible HTTP APIs and Anthropic
(and related backends the daemon ships). Prefer working examples in
the repo over outdated provider shortcut tables.

## Related

- [Agents](../../language/03-agents.md)
- [App config](../../language/02-app-config.md)
