---
id: decide
title: decide Module
sidebar_label: decide
description: "Fast, calibrated decisions with probabilities, from a small decision model."
---

# decide

Answers typed questions about a text or a record with a small, fast
decision model, and returns probabilities instead of prose. Use it to
triage, route or check before heavier work: is this e-mail urgent, which
team does it go to, how complete is this form.

## Requirements

`decide` calls `POST /v1/decisions` on a TideRT gateway:

- the runtime's `workers.llm.gateway_url` points at the gateway;
- the gateway runs its media service (`gateway-modal`), reached through
  `TIDE_GATEWAY_MODAL_PROXY_URL`;
- a decision model is registered on the gateway: the Cloudflare Workers AI
  provider serves them, and so does any System One service (TypeSafe's Jev or
  compatible) declared as a provider with `compat: systemone`.

Without them, the action fails with `decisions are not available on this
server: no gateway configured`. The Docker quick start leaves the media
service off.

## Enable

```yaml
tools:
  modules:
    decide:
      config:
        model: ""        # decision model alias on the gateway; empty uses the default
  capabilities:
    grant:
      - module: decide
```

## Actions

| Action | Risk | Parameters |
|---|---|---|
| `evaluate` | low | `state` (string, required): the text, or a JSON object as a string. `questions` (object, required): named typed questions. `model` (string): a decision model alias; empty uses the default. |

Each question has a `type`, `instructions`, and for some types `criteria`:

| Type | Answers | `criteria` |
|---|---|---|
| `noul` | yes or no, with a probability | none |
| `choice` | one option id | maps each option id to its meaning |
| `score` | a number | describes the scale |

```json
{
  "kind": {"type": "choice", "instructions": "What is this e-mail?",
           "criteria": {"client": "a customer request", "invoice": "an invoice or payment",
                        "newsletter": "marketing or automatic notification"}},
  "urgent": {"type": "noul", "instructions": "Is it urgent?"}
}
```
