---
slug: the-backend-for-ai-agents
title: "Adding an AI agent to your product shouldn't mean building a backend"
authors: [paul]
tags: [launch, agents, open-source]
description: "Every team that puts an AI agent inside its product ends up building the same backend around the framework. TideRT is that backend, finished and open source."
---

You have a product. It has users, data and actions: orders, invoices, bookings, tickets. You want an AI agent inside it, one that talks to your users and acts for them with your tools.

The model is the easy part. A framework gives you the agent loop in an afternoon. Then the real work starts, and it's the same on every project. We know, because we did it again and again for two years before deciding to build it once.

That's **TideRT**: the open-source backend for AI agents. Everything you'd build around LangGraph, in one runtime. Your models, your servers. Apache-2.0.

👉 **[Try it in five minutes](/blog/the-backend-for-ai-agents#see-it-in-five-minutes)** · **[Star it on GitHub](https://github.com/tidert/tidert)** · **[Pick a first issue](https://github.com/tidert/tidert/issues?q=is%3Aopen+label%3A%22good+first+issue%22)**

<!-- truncate -->

## What you end up building around the framework

Put an agent in front of real users, and here's the list:

- **A server** with an API your screens can call, and a live stream of the answer as it's written.
- **Your users.** Each user must talk to the agent under their own identity, see only their own conversations, and the agent must only do what *that user* is allowed to do.
- **Your tools,** called with the user's rights, not with an admin key.
- **Approvals.** "Refund this order?" must wait for a person to say yes, in your UI.
- **Conversation storage** that survives a crash or a deploy in the middle of a turn.
- **Costs per customer.** If you sell this to businesses, you need to know what each customer costs you, and set quotas.
- **Visibility.** When an agent gets it wrong, which step was it, which tool, what did it see?
- **Safe changes.** A new model or a new prompt: is it better or worse on *your* real conversations?
- **Long conversations** that don't hit the context limit and fall over.
- Then WhatsApp, Telegram, voice, a knowledge base…

That's months of work, and none of it is your product.

## TideRT: plug your product in, don't build around it

TideRT is all of that in one Go runtime that runs on a plain Linux VM. No Kubernetes, no license key in production. Your product plugs into it in a few steps:

| Step | What your product does |
|---|---|
| **1. Describe the agent** | Model, instructions, tools, and which actions need approval, in one YAML file kept in Git |
| **2. Hand over its tools** | Expose your own tools over MCP; the runtime calls them with the user's token, under the user's rights |
| **3. Keep your users** | Already using Supabase, Auth0, Clerk or Keycloak? Exchange their token, nothing else. Rules like Supabase row-level security still apply |
| **4. Talk to the agent** | Your screens open a conversation and follow the answer live over a resumable event stream |
| **5. Ask for approval** | A sensitive action waits for the user's decision, in your own UI |
| **6. Go further** | WhatsApp, Telegram or voice, a knowledge base |

No account to create for your users, no password stored, nothing to build around the engine.

And it's made to run in production:

- **Recovery after a crash.** Every conversation is an event log; a restart loses nothing.
- **Costs per customer.** The LLM and MCP gateway tracks quotas, tokens and keys per customer, agent and session: what you need to bill back.
- **Every step, traced.** Each conversation is a trace: every model call and tool call, its duration and cost, what each tool added to the context. Failures are grouped by cause, with alerts to Slack, Telegram or a webhook.
- **Prove each change on your real conversations.** Replay a past conversation on a new model, prompt or runtime version, with tools answering from the recording.
- **Long sessions that hold.** The history is summarized as it grows, and can be summarized in the background so the agent never stops to wait.
- **Model-neutral.** Anthropic, OpenAI, Ollama or any OpenAI-compatible provider.

## See it in five minutes

```bash
curl -fsSL https://get.tidert.dev | bash
```

The [quick start](https://github.com/tidert/tidert#quick-start) takes you from nothing to a conversation with your own agent. Then [Connect your product](https://github.com/tidert/tidert/tree/main/runtime/examples/connect-your-product) runs the whole path on your machine: a small shop with its own customers, its tools over MCP, a refund that waits for the customer's approval, and its own chat page.

## Honest status

TideRT is young: v0.5.0 is the first public release. There are rough edges, and we'd rather hear about them than hide them. That's exactly why now is the best time to use it and to join: what you report or build today shapes what it becomes.

## Use it, and tell us

If you're putting an agent inside a product, try TideRT on it. Whether it fits perfectly or breaks on the first day, [tell us in the Discussions](https://github.com/tidert/tidert/discussions) or on [Discord](https://tidert.com/discord). A real use case is the most valuable thing you can give a young project, and we answer every message.

## Why contribute

- **Learn how agents really run in production.** Users and permissions, tools, approvals, streaming, crash recovery, costs, long conversations: it's all in one readable Go codebase, with an [architecture map](https://github.com/tidert/tidert/blob/main/runtime/ARCHITECTURE.md) to find your way.
- **Your work ships.** What you merge goes straight into a runtime built to run real agents for real users.
- **Every pull request gets a real review** from the people who wrote the code, usually fast.
- **Get in early.** The first contributors shape the project, and they're credited for it as it grows.

## Where to start

There are **52 issues** labelled [good first issue](https://github.com/tidert/tidert/issues?q=is%3Aopen+label%3A%22good+first+issue%22), each scoped and accepted:

- **Docs and developer experience** (35 issues): clearer guides, better examples, smoother first steps. No Go required.
- **Runtime** (7) and **gateway** (6): Go issues in the core and the LLM gateway.
- **Dashboard** (2): TypeScript and React.

Comment on an issue to have it assigned, read [CONTRIBUTING.md](https://github.com/tidert/tidert/blob/main/CONTRIBUTING.md), and open your pull request. Stuck? Ask on [Discord](https://tidert.com/discord).

Not ready to code? A ⭐ on [GitHub](https://github.com/tidert/tidert) helps more than you think: it's how other developers find the project. Sharing this post with a team that's building agents helps too.
