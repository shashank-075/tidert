# RFC 0004: Channels as plugins

Status: draft (2026-12-22). Implementation: eight changes, listed in section 13.

## 1. Summary

A **channel** is how a person talks to an agent outside the web: WhatsApp, Telegram, Discord, SMS, anything.
This RFC makes a channel a **plugin**: a separate program that speaks a small, versioned protocol.

- Anyone writes a channel, in any language, without changing TideRT.
- A channel lives outside the TideRT installation. Upgrading TideRT does not touch it.
- A channel only translates between its platform and the protocol. Everything else (who is writing, the
  conversation, voice notes, approvals, delivery) is done once, by the runtime, for every channel.
- A channel works with a `conversation` app: a person writes, the agent answers, the history stays.

The built-in WhatsApp, Telegram and Discord channels are rewritten as plugins on the same protocol.

## 2. Motivation

The adapters under `internal/application/background/adapter` are compiled into `tide-background`:

- adding or changing a channel means changing the core and rebuilding it;
- they work only for apps in `background` mode;
- they are thin: the WhatsApp adapter handles text, with no voice note, image, document or button;
- an approval waits in a goroutine, so a restart loses it.

The result is that products built on TideRT write their own WhatsApp and Telegram servers, each with its own
copy of account linking, message storage, voice transcription, retries and formatting.

## 3. Design goals

1. A channel is added, changed or replaced without rebuilding TideRT.
2. A channel written for protocol version N keeps working on every TideRT release that supports N.
3. A plugin author writes platform code only, typically a few hundred lines.
4. No inbound message is lost, and none is answered twice.
5. Several instances of the runtime can serve the same channels (RFC 0002).
6. A product with its own users and rules keeps them, without forking a channel.

Not goals: event sources that are not a person talking (`cron`, `rss`, `webhook`, `connector` stay as they
are), and voice calls (`tide-voice`).

## 4. Overview

```
 platform            channel plugin              channel host (tide-background)          tided
 (Meta,      HTTP    (separate process,   JSON-RPC  identity, batching, media,    /v1     conversations,
  Telegram) ───────▶  any language)      ◀───────▶  approvals, delivery, state  ───────▶  agents, tools
```

The **channel host** is new code in `tide-background`. It talks to the daemon only through the public
`/v1` API, with a token of the user who is writing, exactly like any other client. A channel therefore gets
no right that the user does not have.

## 5. The plugin

### 5.1 Package

A plugin is a directory with a manifest:

```yaml
# channel.yaml
name: whatsapp
version: 1.2.0
protocol: "1"                      # protocol major version this plugin speaks
description: WhatsApp through the Meta Cloud API
command: ["node", "dist/main.js"]  # started by the channel host; speaks on stdin and stdout
config:                            # JSON Schema of one configured instance
  type: object
  required: [phone_number_id, access_token, app_secret, verify_token]
  properties:
    phone_number_id: { type: string }
    access_token:    { type: string, secret: true }
    app_secret:      { type: string, secret: true }
    verify_token:    { type: string, secret: true }
```

### 5.2 Where plugins live

The host looks in this order and uses the first match:

1. the directory named by the `channels.dir` setting (default `~/.tide/channels/<name>/<version>/`);
2. the plugins shipped with the release.

The first directory is never written by an installer or an upgrade. To change a shipped channel, copy it
there, edit it and keep its name: yours is used. To follow the shipped one again, remove yours.

```
tide channel add ./my-channel        # or a git URL or an archive
tide channel list                    # name, version, protocol, and where it comes from
tide channel check my-channel        # runs the conformance suite (section 11)
tide channel remove my-channel
```

A plugin can also run elsewhere and be reached over HTTP (`url:` instead of `command:`), with the same
messages and a shared secret signing each request.

A plugin is code you run. Install one only if you trust it, as for an MCP server.

### 5.3 Using a channel in an app

```yaml
runtime:
  mode: conversation
tools:
  modules:
    channels:
      config:
        providers:
          support_whatsapp:          # one instance: one number, one bot
            channel: whatsapp@1      # plugin name and major version
            config:
              phone_number_id: "{{env.WA_PHONE_NUMBER_ID}}"
              access_token: "{{secret.WA_ACCESS_TOKEN}}"
              app_secret: "{{secret.WA_APP_SECRET}}"
              verify_token: "{{secret.WA_VERIFY_TOKEN}}"
            conversation:
              users: { mode: linked }   # section 7
```

The existing `adapter: telegram|whatsapp|discord` providers keep working: they resolve to the shipped
plugins, with the same `activation` behaviour.

## 6. The protocol

JSON-RPC 2.0, one JSON object per line on stdin and stdout (as MCP does). Logs go to stderr.

One plugin process serves every instance of its channel; each call names its instance. A plugin keeps **no
state of its own**: what it must remember, it asks the host to store. This is what lets the host restart it,
or run it beside several runtime instances.

### 6.1 Host to plugin

| Method | Parameters | Result |
|---|---|---|
| `initialize` | host protocol versions | plugin name, version, protocol, `capabilities` |
| `instance.open` | instance id, config, secrets, public webhook URL | ok, or a configuration error in plain words |
| `instance.close` | instance id | ok |
| `webhook` | instance, method, path, query, headers, raw body | HTTP status, headers and body to answer, and the events read from the request |
| `send` | instance, target, message, idempotency key | platform message id |
| `typing` | instance, target | ok |
| `media.fetch` | instance, media reference, size limit | the bytes, written to a file the host names |
| `health` | instance | ok, or what is wrong and whether a retry can help |
| `shutdown` | — | ok |

### 6.2 Plugin to host

| Method | Use |
|---|---|
| `events` | For platforms read by polling or a socket. The host answers once the events are stored; only then may the plugin move its offset. |
| `state.get`, `state.set` | Small per-instance values: a polling offset, a registered webhook. |

### 6.3 Webhooks

Platforms post to `/channels/{instance}`. The host passes the raw request to the plugin, which checks the
platform's signature (the host cannot know every scheme) and returns the events. **The host answers the
platform only after the events are stored.** If storing fails, it answers 500 and the platform retries.
Each event carries the platform's message id, which the host uses to drop repeats.

### 6.4 Events and messages

```json
{
  "id": "wamid.HBg...",
  "type": "message",
  "at": "2026-12-22T18:00:00Z",
  "sender": { "id": "+33600000000", "name": "Sam" },
  "chat": { "id": "+33600000000", "kind": "private" },
  "parts": [
    { "type": "text", "text": "Where do I sleep tonight?" },
    { "type": "audio", "ref": "media-123", "mime": "audio/ogg", "size": 40211 }
  ]
}
```

Event types: `message`, `choice` (a button was pressed: it carries the choice id), `command`
(`/start`, `/stop`) and `status` (delivered, read, failed).

An outbound message is one of:

- `text`: Markdown. The plugin turns it into what its platform shows.
- `file`: a path the plugin reads, with name, type and caption.
- `choices`: a text and buttons, each with an id and a label.
- `template`: a pre-approved message, by name, language and parameters.

### 6.5 Capabilities

`initialize` tells the host what the channel can do. The host never asks for more.

```json
{
  "text": { "max_length": 4096 },
  "inbound": ["text", "audio", "image", "file"],
  "files": { "max_bytes": 104857600 },
  "choices": { "max": 3 },
  "typing": true,
  "typing_seconds": 25,
  "sender_id": "phone",
  "templates": true,
  "reply_window_seconds": 86400
}
```

The host adapts: it splits a long text at paragraph breaks, without cutting a character; without `choices`
it asks "reply 1 or 2"; without `files` it sends a link.

### 6.6 Versions

- The protocol version is `major.minor`. A minor version only adds methods, fields and capabilities.
- Both sides ignore what they do not know.
- A TideRT release supports the current major version and the previous one. Removing one follows the
  deprecation rule of stable features.
- For each released version, CI keeps a frozen test plugin built against that version's messages and runs it
  against the current host. This is the test that an existing channel survives an upgrade.

## 7. Who is writing

The host owns the link between a platform sender and a TideRT user, per instance:
`(instance, sender id) → user, conversation`. Each linked sender has one conversation, kept across days, with
the app's compaction and memory.

| `users.mode` | A new sender |
|---|---|
| `linked` (default) | must send a link code, or `/start <code>`. A code is created for a user through `POST /v1/channels/{instance}/link-codes`. A product that already knows the sender links them itself, once: `PUT /v1/channels/{instance}/links/{sender}`. |
| `allowlist` | is answered if listed. |
| `open` | gets a guest user of their own, with no other right. |
| `resolver` | is decided by your server, below. |

Links are listed and removed with `GET /v1/channels/{instance}/links` and `DELETE /v1/channels/{instance}/links/{sender}`. Only the project whose key the instance acts with can do so. A removed or paused
link is no longer answered.

### 7.1 The resolver: your users, your rules

Links are enough for most products, and cost no call. A product that must decide on each message answers one HTTP
call instead:

```yaml
conversation:
  users:
    mode: resolver
    resolver: { url: "{{env.APP_URL}}/channel/resolve", secret: "{{secret.RESOLVER_SECRET}}" }
```

The host sends the sender, the user and conversation it already knows for them, the message, and an address for
each attachment, signed and valid for 15 minutes. The answer:

```json
{
  "action": "run",
  "user": "artist-42",
  "token": "<a token the runtime accepts for this user>",
  "context": { "today": "Tuesday, December 22, 2026" },
  "append": "(The PDF was filed with the show of 3 January.)"
}
```

- `action`: `run` (an agent turn), `reply` (send `replies`, no model call: an unknown number, a subscription
  to pay, a command the product handles itself), or `ignore`.
- `user` is required with `run`. Without `token`, the turn runs with the project key acting for that user. With
  it, the turn runs with the token alone, for example the one your server obtained by token exchange
  (RFC 8693). A token is never stored: the host asks for a new one, with `"type": "token"`, when a turn outlives
  it or a file is to be sent.
- `conversation` is optional: the id of a conversation of the runtime. Without it, a sender keeps one
  conversation per user and app; when either changes, a new one starts.
- `context` reaches the app as the turn's context. `append` is added to the message.
- `app` lets one number serve several apps, among those listed in `resolver.apps`.

The request is signed as the Standard Webhooks specification says (HMAC-SHA256 of the id, the timestamp and the
body). The `id` is the same each time a message is asked about, so a side effect can be done once. If the
resolver does not answer 200, the message stays stored and is retried; nobody is answered with rights that were
not granted. With batching, the resolver is asked once for the whole batch.

### 7.2 What your server hears

```yaml
conversation:
  events: { url: "{{env.APP_URL}}/channel/events", secret: "{{secret.EVENTS_SECRET}}" }
```

`message.received`, `message.sent`, `message.failed` and `link.created`. Signed, delivered at least once, in order within a conversation.

To write first (a reminder, a result of your own job): `POST /v1/channels/{instance}/messages` with a sender
or a user, and a text, files or both. The agent reads it with the person's next message. The reply window applies (section 9).

## 8. A turn

1. The event is stored.
2. **Batching** (`conversation.batch: { idle: 1500ms, max: 8s }`, off by default): messages sent in quick
   succession become one turn.
3. The sender is resolved (section 7).
4. **Media.** A voice note is transcribed with the runtime's speech service and marked as a voice note; an
   image is given to the model; a document is attached to the conversation. Size limits are settings.
5. The turn starts through `/v1/conversations/{id}/messages`. While it runs, the channel shows "typing".
   A message that arrives meanwhile is queued, as on the web. `/stop` cancels the turn and
   gives up the messages that wait behind it.
6. The answer is sent. A tool that returns a file for the user (an MCP `resource_link` or embedded resource
   whose `annotations.audience` contains `user`) has it sent as a document; files the agent writes to the
   conversation's outbox are sent too.

### 8.1 Approvals and questions

A pending approval or question becomes a message with buttons. The prompt and its button ids are stored, so
an answer given after a restart still reaches the approval. Only the sender of the conversation can answer.
An answer typed as text ("yes", "1") is accepted when the channel has no buttons.

## 9. Delivery

- Every message a person sends ends in an answer, or in a silence the agent chose. If a turn fails, the
  person receives a short message, whose text is a setting.
- Outbound messages are stored before they are sent, with an idempotency key `(turn, position)`, and retried
  with growing delays. A permanent refusal is not retried: it is logged, shown in `health` and reported as
  `message.failed`.
- When the platform allows free messages only within a window (`reply_window_seconds`), a message
  the app sends too late is held, and the `template` given with it is sent to invite the person to write. It is
  delivered when they do. One template is sent per window, whatever the number of messages held. If the platform
  cannot deliver it, the messages stay held.
- One conversation is processed in order; different conversations in parallel.

## 10. Security and operation

- A plugin process gets the secrets of its own instances only, and a minimal environment. It never receives a
  user's token: it cannot act as anyone.
- The host, not the plugin, decides which user a sender is.
- Rate limits per sender and per instance are settings, off by default.
- Secrets are filtered from outbound text, as today (`secret_filter`). Sender ids are redacted in logs.
- One trace follows a message from the webhook to the last send, with the turn's model calls.
- A plugin that crashes is restarted with backoff. Messages wait in the store meanwhile.
- State lives in the host's database, so any runtime instance can receive any webhook. Links are cached in
  memory: answering a message adds no query on the daemon's turn path.

## 11. Writing a channel

- SDKs in Go, TypeScript and Python (Apache-2.0). A plugin implements three functions: read the webhook or
  poll, send a message, fetch media.
- `tide channel check <dir>` runs the conformance suite: the plugin is started against a fake platform
  declared in its test fixtures, and every method, error and capability it announces is exercised.
- An example plugin and a guide, "Write a channel".

## 12. Alternatives

- **Go plugins** (`plugin` package): tied to the exact compiler and dependency versions of the daemon, so
  each release breaks them.
- **A Go SDK compiled into the daemon**, as modules are: a channel author must rebuild TideRT and keep a fork.
- **Channels as MCP servers**: MCP is a model asking for tools. A channel is the other direction, with
  inbound events, delivery and identity. The transport and the style are the same on purpose.
- **Each product keeps its channel code**: what happens today.

## 13. Implementation

Behind the feature gate `channel_plugins` (experimental, RFC 0003). Each change is usable and tested on its own.

1. Protocol types, plugin process supervision, the Go SDK, an echo plugin and the conformance suite.
2. The host: webhooks, stored events, links and link codes, conversation turns, delivery.
3. Media: voice notes, images, documents, outbound files.
4. Approvals, questions, stop, batching.
5. The resolver, the events webhook and the sending API.
6. The Telegram, WhatsApp and Discord plugins; the old adapter names resolve to them.
7. TypeScript and Python SDKs, `tide channel`, documentation.
8. Plugins over HTTP.

## 14. Open questions

- Group chats: this version refuses them unless the app sets `conversation.groups`. What a shared
  conversation with several people means for tool rights needs its own design.
- A registry of community channels, and how its entries are reviewed.
