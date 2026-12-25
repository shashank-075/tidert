---
id: connect-telegram
title: How to connect Telegram
---

# How to connect Telegram

The runtime ships with a Telegram channel for the Bot API. In this guide you connect a Telegram bot to an app. Read
[How to connect a messaging channel](connect-a-channel.md) first: links, context, files and events work as described
there. For a first agent, with every command from the installation to the first answer, follow
[Your agent on Telegram, from zero](telegram-agent.md).

Experimental: channels as plugins need the `channel_plugins` [feature gate](../versioning.md), and may change.

## 1. Create the bot

In Telegram, send `/newbot` to [@BotFather](https://t.me/BotFather). It gives you a token such as `123456:ABC-DEF`.

Use one bot for each environment. A bot sends its messages to one place only, so a test server with the bot of your
production would take its messages.

## 2. Add the channel to the app

There is nothing to install.

```yaml
tools:
  modules:
    channels:
      config:
        providers:
          bot:
            channel: telegram@1
            config:
              token: "{{secret.TELEGRAM_TOKEN}}"
            conversation:
              key: "{{secret.PROJECT_KEY}}"
              users: { mode: linked }
```

Set each secret with `tide secret set <app> <name> <value>`.

| Optional setting | Default | |
| --- | --- | --- |
| `mode` | `auto` | How messages arrive: `auto`, `webhook` or `polling` |
| `api_base` | `https://api.telegram.org` | Another address, for tests or your own Bot API server |

## 3. Choose how messages arrive

There is no address to give to Telegram: the channel does it.

- **Webhook.** Telegram posts each message to the runtime. `auto` uses it when `background.public_url` starts with
  `https://`. Telegram accepts the ports 443, 80, 88 and 8443. Each post carries a secret made from the token, and a
  post without it is refused.
- **Polling.** The runtime asks Telegram for messages, and needs no public address. `auto` uses it otherwise, for
  example on your computer.

Use the webhook in production. Telegram lets only one server poll a bot, so polling does not work well with several
instances of `tide-background`.

If the bot already has a webhook, `auto` does not poll: the webhook may belong to another server. The channel does not
open, and the log says why. Set `mode: polling` to remove the webhook.

## 4. Link people

Create a [link code](connect-a-channel.md#4-say-who-is-writing) and give it as a link that opens the bot:

```text
https://t.me/<your_bot>?start=<code>
```

The person presses **Start**, and their Telegram account is linked to the user of the code. They can also send the code
as a message.

The id of a sender is the number of their Telegram account. A person can change their name and their phone number: the id
stays.

## What people can send and receive

| On Telegram | For the agent |
| --- | --- |
| Text | The text |
| Voice note, audio | Its transcription, marked as a voice note |
| Photo, sticker, document, video, animation | A file, with its caption |
| Animated sticker, location, contact, poll, dice | A line of text that describes it |
| A press on a button | The choice |
| A change to a message already sent, a reaction | Nothing |

| From the agent | On Telegram |
| --- | --- |
| Markdown | Telegram's own bold, italics, links, quotes and code |
| `<blockquote expandable>…</blockquote>` | A quote the person taps to open |
| `<footer>…</footer>` | A closing note, in italics |
| A table | The same table in fixed-width text, or a list row by row when it is too wide for a phone |
| Up to 20 choices | Buttons. The one pressed is written in the message, and the buttons go away |
| JPEG and PNG up to 10 MB, MP4, MP3 and M4A up to 50 MB | A photo, a video, an audio file |
| OGG audio | A voice note |
| Other files up to 50 MB | A document |

The person sees "typing…" while the agent works. In a private chat with topics, the answer goes to the topic where the
person wrote.

## Limits

- A person must write to the bot first. Telegram does not let a bot start a chat.
- A bot can read files of 20 MB at most.
- Telegram asks for about one message a second in a chat. When it refuses one for this reason, the message waits for as
  long as Telegram says.
- Telegram has no key against duplicates. If it takes a message and the connection is lost before its answer, the
  message is sent again.
- Telegram keeps the messages it could not deliver to the runtime for 24 hours.
- Groups are not answered.

## Troubleshooting

| What you see | Why |
| --- | --- |
| "token is refused" | The token is wrong, or was replaced in @BotFather |
| "this bot already sends its messages to a webhook" | See [Choose how messages arrive](#3-choose-how-messages-arrive) |
| "Conflict: terminated by other getUpdates request" | Another server polls the same bot |
| "bot was blocked by the user" on a message you sent | The person blocked the bot |
