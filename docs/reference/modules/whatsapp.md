---
id: whatsapp
title: whatsapp Module
sidebar_label: whatsapp
description: "Send a WhatsApp message from the account's connected number."
---

# whatsapp

Lets the agent write on WhatsApp from the account's connected number: a
follow-up, a confirmation, the answer it promised.

## Requirements

A WhatsApp number is connected to the account through the WhatsApp channel
(see [channels](channels.md)). WhatsApp only lets a business write to a
contact who wrote to it in the last 24 hours.

## Enable

```yaml
tools:
  modules:
    whatsapp: {}
  capabilities:
    grant:
      - module: whatsapp
```

## Actions

| Action | Risk | Parameters |
|---|---|---|
| `send` | medium | `to` (string, required): the number, international format (`+33612345678`). `text` (string, required): the message, plain text. |

To answer the person who is writing in a WhatsApp conversation, the agent
just replies: the channel sends the answer. `send` is for writing to
someone else, or later.
