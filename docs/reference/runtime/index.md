---
id: runtime-index
title: Runtime features in YAML
---

# Runtime features in YAML

Cross-cutting pieces you configure in the app file (hooks,
middleware, credentials, …). These pages describe the YAML you
write, not the internal process architecture.

| Page | What you configure |
|------|--------------------|
| [Credentials](credentials.md) | `security.credentials_schema`, scopes, OAuth-style refs |
| [Locked settings](locked.md) | `runtime.locked`: publisher-fixed BYOK routing, applied on every install |
| [Hooks](hooks.md) | `runtime.hooks`: events, conditions, actions |
| [Middleware](middleware.md) | `runtime.middleware` and per-module middleware |
| [Workdir / sandbox](workdir-sandbox.md) | Where files and shell run |
| [User skills](user-skills.md) | Skills and slash-style workflows |
| [Multimodal](multimodal.md) | Images in chat / agent turns |
| [Tool chaining](tool-chaining.md) | `pipe` hook action |

Related language pages: [Tool hooks](../../language/31-tool-hooks.md),
[Security](../../language/11-security.md).
