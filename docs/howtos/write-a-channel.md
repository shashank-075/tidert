---
id: write-a-channel
title: How to write a channel
---

# How to write a channel

A channel lets people write to agents from one messaging platform. You can write one in any language, without changing
the runtime. In this guide you read a complete channel in Python, check it and install it. It takes about 30 minutes.

Experimental: channels as plugins need the `channel_plugins` [feature gate](../versioning.md), and the protocol may change.

## What you write, and what you get

Your program turns the platform's posts into events, and sends messages. That is all it must do.

The runtime then gives it, with no code of yours: links between senders and users, link codes, the context of each
person, one conversation per person, storage, retries, long texts cut to your limit, batching, `/stop`, and approvals
asked in the chat. [How to connect a messaging channel](connect-a-channel.md) describes them.

## 1. The directory

```text
chatbox/
  channel.yaml       what the channel is and how to start it
  chatbox.py         the program
  conformance.yaml   the cases it is checked with
```

The whole example is in `runtime/pkg/channel/examples/chatbox`. It uses only Python's standard library.

```yaml
name: chatbox
version: 1.0.0
protocol: "1"
description: An example channel in Python, with no SDK.
command: ["python3", "chatbox.py"]
config:
  type: object
  required: [api_base, webhook_token]
  properties:
    api_base: { type: string }
    webhook_token: { type: string, secret: true }
```

`command` runs in this directory. `config` lists the settings an app gives. Those marked `secret: true` reach your
program apart from the others. The runtime refuses a missing setting, or one that is not listed.

## 2. The program

The runtime starts your program and speaks [JSON-RPC 2.0](https://www.jsonrpc.org/specification) with it: one JSON
message per line, requests on stdin, answers on stdout. Print logs on stderr: they go to the runtime's log.

```json
{"jsonrpc":"2.0","id":1,"method":"send","params":{"instance":"support.chat"}}
{"jsonrpc":"2.0","id":1,"result":{"message_id":"m-1"}}
```

One program serves every app that uses the channel. Each use is an *instance*, with its own settings: one number, one
bot. Requests come at the same time, so answer each in its own thread or task.

### Say what the channel can do

`initialize` is the first request. The runtime never asks for more than what you announce:

```python
def initialize(params):
    return {
        "name": "chatbox",
        "version": "1.0.0",
        "protocol": "1",
        "capabilities": {"text": {"max_length": 1000}, "inbound": ["text"]},
    }
```

### Open an instance

`instance.open` gives the settings. Keep them by id, and refuse settings that cannot work with the code `-32001`.

### Read what the platform posts

`webhook` gives one HTTP request as it came. `body` is in base64. Check that it comes from the platform, then return
the HTTP answer and the events:

```python
def webhook(params):
    expected = account(params)["token"]
    given = (params.get("headers") or {}).get("X-Chatbox-Token", [""])[0]
    if not hmac.compare_digest(given.encode(), expected.encode()):
        return {"status": 401}
    try:
        post = json.loads(base64.b64decode(params.get("body") or ""))
        event = {
            "id": post["message_id"],
            "type": "message",
            "at": datetime.now(timezone.utc).isoformat(),
            "sender": {"id": post["user"]},
            "chat": {"id": post["user"], "kind": "private"},
            "parts": [{"type": "text", "text": post["body"]}],
        }
    except (ValueError, KeyError, TypeError):
        return {"status": 400}
    return {"status": 200, "events": [event]}
```

- `id` must be the platform's own id for the message. The runtime uses it to drop a message posted twice.
- `sender.id` is what a product links to its user. Always write a person the same way, and say in your
  documentation how: products need it to create links.
- The platform gets your `status` only after the events are stored. If they cannot be, it gets `503` and posts again.

### Send a message

`send` gives one message. `target.chat_id` is the `chat.id` of your event. `idempotency_key` is the same on each retry:
give it to the platform if it accepts one, so that a message is never shown twice.

When the platform fails, say whether to try again:

```json
{"code": -32002, "message": "the platform answered 503", "data": {"retryable": true, "retry_after_ms": 2000}}
```

A retryable error is tried again, 8 attempts in all, after `retry_after_ms` or a delay that grows. Any other is given up.

## 3. Check it

`conformance.yaml` holds a few posts of your platform and what your channel must make of them. Start from the example's
and replace its posts with real ones, without personal data. Then, in a clone of the repository:

```bash
cd runtime
go run ./pkg/channel/channelcheck pkg/channel/examples/chatbox
```

```text
ok    starts and agrees on a protocol version
ok    webhook: a forged post is refused
ok    send 1 is retryable when the platform is down
```

The check starts your program against a fake platform and calls every method it needs. It prints one line per rule and
exits with `1` if one fails.

## 4. Install it

Copy the directory to `~/.tide/channels/<name>/<version>/` and use it in an app as `channel: chatbox@1`
([How to connect a messaging channel](connect-a-channel.md)). `~/.tide` is the home of the user that runs
`tide-background`; `TIDE_DATA_DIR` replaces it, and `TIDE_BG_CHANNELS_DIR` names the channels folder itself. The
channels shipped with the runtime are in `channels/` beside the `tide-background` binary.

To release a new version, raise `version` in `channel.yaml` and in `initialize`, and install it beside the former one.
Apps on `chatbox@1` take the highest `1.x.y` when `tide-background` starts again. To change a channel that comes with the
runtime, install yours under the same name: yours is used, and an upgrade does not touch it.

## Let an app have many accounts

An app can let each of its users [connect their own account](connect-a-channel.md#when-each-of-your-users-has-their-own-account).
Say in `channel.yaml` which settings each account has of its own; the others are the app's:

```yaml
title: Chatbox                 # the name people know the platform by
accounts:
  key: webhook_token           # names the account: two accounts never share its value
  settings: [webhook_token]
```

- Your program receives one `instance.open` for each account, with `provider` set to the provider's id. `new: true` asks
  you to check with the platform that the settings own the account.
- If the platform posts for all the accounts to one address, add `shared_webhook: true`. Your program then also opens the
  provider itself, with `shared: true`, and gives the events of each account with the `events` request.
- The page where a person connects their account asks for these settings, with the `title` and `description` that `config`
  gives them. If the platform has a sign-in window, add `connect: true` and answer `account.connect` instead.

## Protocol reference

### Requests your program answers

| Method | Parameters | Result |
| --- | --- | --- |
| `initialize` | `protocols` | `name`, `version`, `protocol`, `capabilities` |
| `instance.open` | `id`, `config`, `secrets`, `webhook_url` | `{}` |
| `instance.close` | `instance` | `{}` |
| `webhook` | `instance`, `method`, `path`, `query`, `headers`, `body` (base64) | `status`, `headers`, `body` (base64), `events` |
| `send` | `instance`, `target`, `message`, `idempotency_key` | `message_id` |
| `typing` | `instance`, `target` | `{}`, if you announce `typing` |
| `media.fetch` | `instance`, `ref`, `max_bytes`, `path` | `mime`, `name`, `size`, after writing the file at `path` |
| `account.connect` | `config`, `secrets`, `answer` | Without `answer`, `page`: the `script` and `button` of the page where a person connects their account, and the `hosts` it talks to. With it, the `settings` of the account. Called only if the manifest says `accounts: { connect: true }` |
| `health` | | `{}` |
| `shutdown` | | `{}`, then your program ends |

Answer a method you do not know with the error `-32601`, and ignore a field you do not know: later versions add some.

### Requests your program can make

They are for a platform with no webhooks, which you poll or hold a socket to.

| Method | Parameters | Use |
| --- | --- | --- |
| `events` | `instance`, `events` | Hand over messages. Move your offset only once it has answered: they are then stored. |
| `state.get` | `instance`, `key` | Read a `value` you kept, such as the offset. |
| `state.set` | `instance`, `key`, `value` | Keep a JSON value. It survives a restart. |

Keep nothing on disk. Your program can be stopped at any time and started on another machine.

### Events

| Field | Meaning |
| --- | --- |
| `id` | The platform's id of the event |
| `type` | `message`, `choice` (a button was pressed), `command`, `status`, or `human` (since protocol 1.2): the owner of the account wrote to the person on the platform itself. `sender` is still the person, never the owner. Do not report the messages of `send` this way. |
| `at` | When it was written, as `2026-12-22T21:04:53Z` |
| `sender` | `id`, and `name` if you know it |
| `chat` | `id`, and `kind`: `private` or `group`. Groups are not answered. |
| `parts` | A list of `text`, `audio`, `image` or `file` parts. A text has `text`. The others have `ref`, and `mime`, `size` and `name` if you know them. |
| `choice` | For a `choice`: the id of the button, as you received it in `send` |
| `command` | For a `command`: `name` and `args`. The runtime handles `start` (a link code) and `stop`. If your platform has no commands, send plain messages: `/start <code>` and `/stop` are recognised in them too. |

`ref` is any text that lets `media.fetch` find the file later.

### Messages

`message.type` in `send` is one of these:

| Type | Fields | Sent if you announce |
| --- | --- | --- |
| `text` | `text`, in Markdown | always |
| `file` | `file`: `path`, `name`, `mime`, `caption` | `files` |
| `choices` | `text`, `choices`: a list of `id` and `label` | `choices` |
| `template` | `template`: `name`, `language`, `params` | `templates` |

### When a message is not delivered

If the platform reports later that it could not deliver a message, give an event of type `status`, with
`status: {"message_id": "<the id you returned from send>", "state": "failed", "error": "<why>"}`. The message becomes
`failed` for the app. The other states, such as delivered and read, are not used.

### Capabilities

| Field | Meaning |
| --- | --- |
| `text.max_length` | Longest text, in UTF-16 units (an emoji counts as 2). Longer ones come in several messages. |
| `inbound` | The types of parts you can give |
| `files.max_bytes` | You can send files. The largest size, for the files you send and those you fetch. |
| `choices.max` | You can send buttons, up to this number. Without it, the runtime asks by number. |
| `templates` | You can send messages that the platform approved before |
| `reply_window_seconds` | How long the platform takes free messages after the person last wrote. After it, the runtime sends the app's template and keeps the message until the person writes |
| `typing` | You can show that an answer is being written. `target.reply_to` is the message being answered |
| `typing_seconds` | How long the platform shows it after one call. The host calls again before the end. By default, every 5 seconds |
| `sender_id: "phone"` | Senders are phone numbers, as digits with the country code: `33612345678`. The host then writes the numbers an app gives the same way |

### Errors

| Code | Meaning |
| --- | --- |
| `-32601` | Unknown method |
| `-32602` | Wrong parameters |
| `-32603` | Your program failed |
| `-32001` | The instance cannot work with these settings |
| `-32002` | The platform refused or failed |
| `-32003` | The channel cannot do this |
| `-32004` | Too large |
| `-32005` | The platform takes no free message now |

### What your program receives

It gets a few environment variables, such as `PATH`, `HOME` and the proxy settings, and none of the runtime's. Its secrets come only in
`instance.open`. It cannot reach the instances of another channel, and it never gets a user's rights. If it stops, it is started again.
