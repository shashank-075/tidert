---
id: get-started
title: Get started with the gateway
sidebar_label: Get started
---

# Get started with the gateway

This page takes you from nothing to a first call that you can see, with its
cost, in the dashboard. It takes about ten minutes.

## 1. Run the gateway and its dashboard

The quickstart starts the runtime, the gateway and the dashboard together:

```bash
git clone https://github.com/tidert/tidert.git
cd tidert/deploy/quickstart
./up.sh
```

| Service | Address |
| --- | --- |
| Gateway API | `http://127.0.0.1:8002` |
| Dashboard | `http://127.0.0.1:8080` |
| Admin key, to sign in | `TIDE_GATEWAY_ADMIN_KEY` in `deploy/quickstart/.env` |

**Without Docker.** From the release after v0.6.2, the `tide-gateway` binary
that the installer puts in `~/.local/bin` serves the dashboard itself, at
`/dashboard/` on the gateway's own address. Generate the two keys and keep
them in a file only you can read, then start it on this machine alone:

```bash
mkdir -p ~/.tide && umask 077
printf 'TIDE_GATEWAY_ADMIN_KEY=%s\nTIDE_GATEWAY_MASTER_KEY=%s\n' \
  "$(openssl rand -hex 32)" "$(openssl rand -hex 32)" > ~/.tide/gateway.env
set -a; . ~/.tide/gateway.env; set +a
TIDE_GATEWAY_ADDR=127.0.0.1:8002 \
TIDE_GATEWAY_DATABASE_URL=sqlite:$HOME/.tide/gateway.db \
tide-gateway
```

Then open `http://127.0.0.1:8002/dashboard/`. A gateway that listens beyond
this machine serves the dashboard only with `TIDE_GATEWAY_DASHBOARD=on`
([configuration](./configuration.md#server)). To show your own name, logo
and colour, see [The dashboard](./dashboard.md#put-your-brand-on-it).

Two features are off by default. Turn them on before you go further, or
the Traces page stays empty and the API Keys page says that keys are off.
Create `deploy/quickstart/compose.override.yaml`:

```yaml
services:
  gateway:
    environment:
      TIDE_GATEWAY_TRACES: "true"
      TIDE_GATEWAY_TRACES_CONTENT: "true"
      TIDE_GATEWAY_API_KEYS_ENABLED: "1"
```

then run `docker compose up -d gateway` again. `TIDE_GATEWAY_TRACES_CONTENT`
also records the messages themselves; leave it out if your prompts must not be
stored. Traces are kept 7 days (`TIDE_GATEWAY_TRACES_RETENTION_DAYS`).

Open the dashboard and sign in with the admin key.

## 2. Add a provider

A provider is an upstream API: OpenAI, Anthropic, Mistral, a local Ollama, an
aggregator. Go to **Providers → New provider**.

![The New provider dialog](/img/gateway/dialog-provider.webp)

- **Slug** is the provider's id everywhere else (`openai`, `mistral`).
- **Auth type** decides which fields its credentials will have: one API key,
  a key in a custom header, basic auth, several fields, OAuth, cloud accounts
  (AWS Bedrock, Vertex AI, Azure OpenAI).
- **Compat dialect** is the API the provider speaks. With `openai` or
  `anthropic` the calls go to that vendor's own endpoint. For any other
  OpenAI-compatible API (Mistral, Groq, OpenRouter, vLLM, Ollama…) pick
  `openai_compat` and fill **Base URL**, which is only used by that dialect.

:::note Local providers
The gateway refuses to call loopback and private addresses, so that a stored
URL cannot be used to reach your internal network. To call a model on the same
machine (Ollama on `127.0.0.1:11434`), set `TIDE_GATEWAY_ALLOW_LOOPBACK=1`. For
a model on your private network, list its hosts, IPs or CIDR ranges in
`TIDE_GATEWAY_ALLOWED_PRIVATE_HOSTS`.
:::

## 3. Add its key

Go to **Credentials → Add credential**, pick the provider, give the key a label
and a tier, and paste it.

![The New credential dialog, with the pro tier selected](/img/gateway/dialog-credential.webp)

The key is encrypted with the gateway's master key (`TIDE_GATEWAY_MASTER_KEY`)
before it is stored. From now on the dashboard only shows a masked value.

The **tier** (`free`, `pro`, `enterprise` or your own) is a label that plans can
filter on: see [Plans and quotas](./plans-and-quotas.md). If you have no plans
yet, any tier works.

## 4. Add a model

Go to **Models → New model**. The **alias** is the name your clients send; the
**real model id** is what the gateway sends to the provider. When the provider
lists its models, the field suggests them.

![The New model alias dialog](/img/gateway/dialog-model.webp)

Prices are in dollars **per 1,000 tokens**. They are what the gateway uses to
compute the cost of each call. Leave cache prices at 0 if the provider does not
bill them.

A plain setup needs nothing more: one provider, one credential and one model
are enough to serve calls. Routes and plans come later.

## 5. Create an API key

Go to **API Keys → New key**, give it a name and keep the default scopes
(`chat:write` and `models:read`).

![The New API key dialog with its scopes](/img/gateway/dialog-apikey.webp)

The token (`sk-tide-…`) is shown once. Keep it somewhere safe, and put it in
`TIDE_KEY` for the next step: `read -rs TIDE_KEY` then paste it, so it stays
out of your shell history.

## 6. Make a call

```bash
curl http://127.0.0.1:8002/v1/chat/completions \
  -H "Authorization: Bearer $TIDE_KEY" \
  -H "Content-Type: application/json" \
  -H "X-Runtime-App-Id: support-assistant" \
  -H "X-Runtime-Session-Id: demo-1" \
  -d '{"model": "default", "messages": [{"role": "user", "content": "Hello"}]}'
```

The answer is a standard chat completion. Two response headers tell you how it
was served: `X-Runtime-Provider` (the provider that answered) and
`X-Runtime-Attempts` (how many routes were tried).

Any OpenAI SDK works the same way: set its base URL to
`http://127.0.0.1:8002/v1` and its API key to your `sk-tide-…` token.

## 7. See it in the dashboard

Open **Traces**. The call is there with its app (`support-assistant`), its
session, its user and its cost. With 42 input tokens and 19 output tokens at
$0.15 and $0.60 per 1k, the trace shows **$0.0177**.

![The Traces page](/img/gateway/traces.webp)

Next: [Monitor](./monitor.md) explains every page you can now use.
