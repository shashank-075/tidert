---
id: howtos-index
title: How-tos
---

Task-oriented recipes. Each page is structured as
**problem -> minimal YAML -> deploy + verify**, with the live test
command included. Where a recipe touches a module, the page links
to the full module reference instead of repeating it.

## Standalone how-tos

| Recipe                                           | Page                                                |
|--------------------------------------------------|-----------------------------------------------------|
| Put the runtime and the gateway in production for thousands of users | [Deploy to production](deploy-to-production.md) |
| Build a coding assistant that edits, runs and commits in your repository | [Build a coding assistant](build-a-coding-assistant.md) |
| Let installers customize a module's own settings | [Let installers customize modules](let-installers-customize-modules.md) |
| Give an agent a knowledge base of your documents | [Give an agent a knowledge base](build-a-rag-bot.md) |
| Attach files to a chat session (paperclip menu)  | [Attach files to chat](attach-files-to-chat.md)     |
| Replay a conversation on a new runtime or model | [Replay a conversation](replay-a-conversation.md) |
| Give your product an agent: your users, your tools, your page | [Connect your SaaS, end to end](connect-your-saas.md) |
| Install an MCP server (app or per user)          | [Install an MCP server](install-an-mcp-server.md)   |
| Talk to an agent on Telegram, from the installation to the first answer | [Your agent on Telegram](telegram-agent.md) |
| Put an agent on WhatsApp, from the Meta account to production | [Your agent on WhatsApp](whatsapp-agent.md) |
| Let people write to your agent from a messaging platform | [Connect a messaging channel](connect-a-channel.md) |
| Write a channel for a new platform, in any language | [Write a channel](write-a-channel.md) |
| Sign your users in with Supabase, Auth0, Clerk…  | [Use your existing users](use-your-existing-users.md) |

## Linked recipes

Topics where the canonical reference page is already exhaustive;
the howto would just be a copy. Follow the links instead.

| Recipe                                          | Where to look                                                                                    |
|-------------------------------------------------|--------------------------------------------------------------------------------------------------|
| Add a new LLM provider                          | [Agents - Provider examples](../language/03-agents.md)                         |
| Secure shell access (allowed/blocked commands)  | [bash module](../reference/modules/bash.md)           |
| Debug an app (logs, tracing)                    | [Observability](/docs/tutorial/security-07-audit)                                                |
| Use the credentials vault                       | [Credentials](../reference/runtime/credentials.md)                                               |
| Migrate from legacy v1 YAML                     | [Language - root-level aliases](/docs/language/#the-two-root-level-aliases)               |
| Deploy to production                            | [Production deployment](../language/36-production.md), [Deployment](/docs/deployment/)           |
| Build a multi-agent team                        | [Tutorial - Multi-agent team](../tutorial/04-multi-agent.md)                                     |

## When to write a howto

Write a howto when:

- The task crosses 3+ pages of the reference and you want a single
  copy-pasteable answer.
- The task has a non-obvious gotcha (an order-of-operations,
  a credential scope, a sandbox interaction).
- A user asks the same question twice on the issue tracker.

A howto is **NOT** the place for new conceptual material. If the
recipe needs a paragraph of "why", that paragraph belongs in
[Concepts](/docs/concepts/) and the howto links to it.
