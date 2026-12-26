---
id: connect-a-channel
title: How to connect a messaging channel
---

# How to connect a messaging channel

People can write to your agent from a messaging platform. In this guide you connect a channel to an app, say who
each person is, and give the agent what your product knows about them. It takes about 15 minutes.

Starting from nothing? [Your agent on WhatsApp](whatsapp-agent.md) and [your agent on Telegram](telegram-agent.md) go from
the installation to the first answer.

Experimental: channels as plugins need the `channel_plugins` [feature gate](../versioning.md), and may change.

## How it works

A channel is a small program that knows one platform. It reads the platform's messages and sends answers. The
runtime does everything else, the same way for every channel:

| The channel | The runtime |
| --- | --- |
| Checks and reads what the platform posts | Knows which of your users is writing |
| Sends a message, a file, buttons | Gives the agent the context of that person |
| Downloads a file | Keeps one conversation per person, in order |
| | Stores each message before it confirms it to the platform |
| | Retries, drops duplicates, splits long texts |
| | Asks for approvals and questions in the chat |

So links, link codes and context work with every channel: the ones you install and the ones
[you write](write-a-channel.md). The channel has nothing to do for them.

## 1. Turn channels on

In the runtime's configuration file:

```yaml
features:
  channel_plugins: true
background:
  manage: true
  public_url: https://agents.example.com
```

`public_url` is the address the platform can reach: the runtime's own public address. The runtime passes `/channels/` on to
`tide-background`, whose own port stays private. The platform's posts and the files your server fetches go through it.

## 2. Install a channel

WhatsApp and Telegram are shipped with the runtime: see [How to connect WhatsApp](connect-whatsapp.md) and
[How to connect Telegram](connect-telegram.md). Any other channel is a
directory. Copy it to `~/.tide/channels/<name>/<version>/`:

```bash
mkdir -p ~/.tide/channels/chatbox
git clone --depth 1 https://github.com/tidert/tidert.git
cp -r tidert/runtime/pkg/channel/examples/chatbox ~/.tide/channels/chatbox/1.0.0
```

`chatbox` is an example channel in Python, for a platform that posts JSON. An upgrade of the runtime never writes in
this directory. A channel is code that you run: install one only if you trust it.

## 3. Add it to the app

```yaml
tools:
  modules:
    channels:
      config:
        providers:
          chat:
            channel: chatbox@1
            config:
              api_base: https://platform.example.com
              webhook_token: "{{secret.CHATBOX_TOKEN}}"
            conversation:
              key: "{{secret.PROJECT_KEY}}"
              users: { mode: linked }
```

Then set the secrets, for an app named `support`. Each command asks for its value, so that it does not stay in the history of
your terminal:

```bash
tide secret set support CHATBOX_TOKEN
tide secret set support PROJECT_KEY
```

- `channel` is the name and the version: `chatbox@1` takes the highest installed `1.x.y`, read when `tide-background` starts.
- `config` is what the channel asks for. Its `channel.yaml` lists the settings.
- `conversation.key` is a [secret project key](../api/api-index.md#1-project-secret-key-sk_). The people who write are users of its project. The channel stays closed
  until the key is set.

The id of this channel is `support.chat`: the app, a dot, the provider's name. Give the platform this webhook address:

```text
https://agents.example.com/channels/support.chat
```

## 4. Say who is writing

A platform names a person by its own id, such as a phone number. Your server tells the runtime, once, which user that
is. The runtime keeps it: no request goes to your server when the person writes.

**You know the sender's id**, and your product has proof that it is theirs, such as a code sent to their number. Link it:

```bash
curl -X PUT "https://agents.example.com/v1/channels/support.chat/links/33612345678" \
  -H "Authorization: Bearer $SECRET_KEY" \
  -H "Content-Type: application/json" \
  -d '{ "user": "u_123", "context": { "city": "Lyon", "language": "fr" } }'
```

**You do not know it.** Create a code and show it to the person. They send it on the channel, once, and are linked:

```bash
curl -X POST "https://agents.example.com/v1/channels/support.chat/link-codes" \
  -H "Authorization: Bearer $SECRET_KEY" \
  -H "Content-Type: application/json" \
  -d '{ "user": "u_123", "context": { "city": "Lyon" }, "ttl": 900 }'
```

The code works when it is the whole message, or after `/start`.

Write the sender as the channel receives it. A channel that knows people by phone number, such as WhatsApp, takes any
writing of the number with its country code: `+33 6 12 34 56 78` and `33612345678` are the same sender. On the others,
two texts that differ are two senders. To see the right form, link one person with a code and read
`GET /v1/channels/support.chat/links`.

Every endpoint is in [Channel links](../api/api-users.md#channel-links).

## 5. Tell the agent about the person

There are two places, for two kinds of information:

| | `context` of the link | `claims` of the user |
| --- | --- | --- |
| For | City, language, team, current project | Role, plan, organization |
| Holds | Any JSON object, up to 16 KB | Up to 1,000 bytes |
| Seen by the agent | With each message of this sender | Everywhere the user talks to the agent |
| Set with | The link or the link code | [`PUT /v1/users/{id}`](../api/api-users.md) |

- To change the context, send the same link again with the new one. It replaces the former one from the next message,
  and the conversation goes on. `{}` clears it. Without `context`, it stays as it is.
- When a sender is linked to another user, the conversation and the context of the former one are not passed on.
- When you delete a user, their links are removed.

Neither of them protects your data. `"role": "manager"` in a context tells the agent something, and does not stop it
from calling a tool. A tool that acts on data must check the rights of the user it is called for.

## 6. Write first

Your server can send a message to a linked person who is not writing, such as a reminder:

```bash
curl -X POST "https://agents.example.com/v1/channels/support.chat/messages" \
  -H "Authorization: Bearer $SECRET_KEY" \
  -H "Content-Type: application/json" \
  -d '{ "user": "u_123", "text": "Your show starts at 20:00.", "client_message_id": "reminder-42" }'
```

The agent does not run and no model is called. The message goes out as it is. When the person writes next, the agent
reads what you sent with their message, so "what is the address?" makes sense to it.

- `client_message_id` is yours. The same one sent again is not sent twice, so you can retry safely.
- A user with several senders on the channel gives `409 several_senders`: use `sender` instead of `user`.
- `GET /v1/channels/{channel}/messages/{id}` says whether it is `queued`, `waiting`, `sent` or `failed`, and why. `sent`
  means that the platform took it, not that the person read it. It becomes `failed` if the platform says later that it
  could not deliver it.

To send a file, upload it with the same project key, then name it in `attachments`. `text` is then optional:

```bash
curl "https://agents.example.com/v1/files?name=rider.pdf" \
  -H "Authorization: Bearer $SECRET_KEY" -H "Content-Type: application/pdf" --data-binary @rider.pdf
```

```json
{ "user": "u_123", "text": "Here is the rider.",
  "attachments": [{ "hash": "<the hash you received>", "name": "rider.pdf", "mime": "application/pdf" }] }
```

A channel that cannot send this file refuses the request with `422`. The agent knows the name of the file, not what is in it.

### When the platform refuses free messages

Some platforms take a free message only for a time after the person last wrote: 24 hours on WhatsApp. After that, they
take only a template, a message that the platform approved before. Give one with your message:

```json
{ "user": "u_123", "text": "Your show starts at 21:00, not 20:00.", "client_message_id": "change-7",
  "template": { "name": "show_update", "language": "en", "params": ["Sam"] } }
```

- If the person wrote recently, your message goes out and the template is not used.
- If not, the template goes out, and your message is `waiting`. It is sent as soon as they write, before the answer to
  what they wrote. A message that waits for more than 7 days is deleted.
- The template goes out once per window: the messages that follow wait behind the same one.
- If the platform cannot deliver the template, your message keeps waiting, and its `error` says why.
- Without a template, the message is `failed`.
- With a template and no text or file, the template is always sent.

`params` fill the variables of the template, in order. A channel with no templates refuses the request with `422`.

### Have the agent work first

A reminder is a text that you already have. For a routine, or a task to finish once an account is connected, ask the
agent to work:

```bash
curl -X POST "https://agents.example.com/v1/channels/support.chat/turns" \
  -H "Authorization: Bearer $SECRET_KEY" \
  -H "Content-Type: application/json" \
  -d '{ "user": "u_123", "text": "Morning routine: list today\'s shows.", "client_message_id": "routine-7-2026-12-24",
        "context": { "source": "routine" } }'
```

The agent works in the person's conversation, with their rights, and its answer is sent to them like any other. If it
ends with no text and no file, nothing is sent.

- The turn waits behind the messages of the person, so it never cuts an answer.
- `context` is added to what the agent knows of the person, for this turn only. With the link's context it may hold
  16 KB of JSON at most; more is refused with `422` on `context`.
- While the agent waits for an approval or an answer, the request is refused with `409 answer_pending`. Ask again later
  with the same `client_message_id`. The agent waits for `approval_timeout` at most, one hour by default.
- After that, the question stays open and your turns run. They never answer in the person's place: the person can still
  decide later, and the agent then goes on with what it had asked for.
- Give a `template` where the platform refuses free messages, as above. The answer then waits for the person to write.
- If the turn fails, the person is not told. Your server is, with the event `turn.failed`.
- With a [resolver](#decide-on-each-message), your server is asked about this turn too. The `type` of its message is `turn`.

#### Keep a routine out of the person's conversation

By default, the agent reads the whole conversation of the person before it works, and the routine is added to it. For a
routine that runs often, this costs more each time, and the conversation fills with work the person did not ask for in
that moment. Add `"conversation": "new"` to run the turn in a conversation of its own:

```json
{ "user": "u_123", "text": "Hourly routine: tell me about new mail that needs an answer.",
  "client_message_id": "routine-7-2026-12-24T09", "conversation": "new" }
```

- The agent starts with its instructions, the context and your `text`. It does not know what was said before: put what it
  needs in `text` or `context`, for example what the last run said.
- The answer is sent to the person in the same chat. When they write next, the agent reads it with their message, so "do
  the second one" makes sense to it.
- If the agent asks for an approval or an answer there, the person answers in the chat as usual, and their answer goes to
  that conversation. Once nothing waits there, their messages go to their own conversation again.
- Each turn has its own conversation. It is one of the user's, in `GET /v1/conversations`. The event `turn.completed`
  names it, and gives your `client_message_id`. Delete it when you no longer need it.

## 7. Hear what happens

Your server can receive what happens on the channel, for example to show the conversation to your team:

```yaml
conversation:
  key: "{{secret.PROJECT_KEY}}"
  events:
    url: https://app.example.com/channel/events
    secret: "{{secret.EVENTS_SECRET}}"
    types: [message.sent, message.failed]   # optional
```

| `type` | When |
| --- | --- |
| `message.received` | A person wrote. `message` has the `text` and the `attachments`. |
| `message.human` | A human of the business wrote to the person on the platform itself. `message` is as in `message.received`, and `sender` is the person. |
| `message.sent` | The platform took a message: an answer of the agent, a text of the runtime, or yours. |
| `message.failed` | A message could not be sent. `error` says why. It can follow `message.sent`, if the platform took the message and could not deliver it. |
| `link.created` | A person linked their account with a code. |
| `turn.completed` | The agent ended its answer. `turn` has the whole exchange. Sent only if `types` names it. |
| `turn.failed` | A message was given up, after all its attempts. `error` says why. Sent only if `types` names it. |

`types` chooses the events. Without it, you get every event except the two `turn` ones.

```json
{ "id": "channel-event-81", "type": "message.sent", "at": "2026-12-22T21:04:53Z",
  "instance": "support.chat", "app": "support", "sender": "33612345678", "user": "u_123",
  "message": { "type": "text", "text": "Your show starts at 20:00.", "client_message_id": "reminder-42" } }
```

- Each request is signed as the [Standard Webhooks](https://www.standardwebhooks.com) specification says. Check the signature.
- Answer with a `2xx` status. Otherwise the event is sent again, 8 attempts in all, and those behind it in the same chat wait.
- An event can come twice. Its `id` does not change: use it to ignore the second one.
- In one chat, events come in the order in which they happened.
- `user` is the user the sender is linked to when the event is sent. It is absent if there is none.
- A long answer is sent in several messages, and gives one event for each.

Without `events`, nothing is stored or sent for this.

`turn.completed` is the one to keep a history with. It has, in one event, what the person wrote as the agent read it,
the answer, the files and the tools that the agent called, without their results:

```json
{ "id": "channel-event-93", "type": "turn.completed", "at": "2026-12-22T21:04:53Z",
  "instance": "support.chat", "app": "support", "sender": "33612345678", "user": "u_123",
  "turn": { "conversation": "34428ad3-...", "text": "When do doors open?", "answer": "At 19:45.", "files": ["plan.pdf"],
    "tool_calls": [{ "name": "office.get_show", "server": "office", "tool": "get_show", "status": "completed",
      "input": { "id": "7" }, "duration_ms": 120 }],
    "duration_ms": 2140 } }
```

`client_message_id` is there for a turn that your server asked for. `duration_ms` of the turn runs from the arrival of the message. `waiting_approval` is `true` if the agent stopped to ask
for an approval. `tool_calls` is absent if the app hides its work.

## Who may write

| `users.mode` | What happens to a new sender |
| --- | --- |
| `linked` (default) | They must be linked, by your server or with a code. |
| `allowlist` | They are answered if their id is in `users.allow`. |
| `open` | Anyone is answered, each as a guest user of their own. |
| `resolver` | Your server decides on each message. |

An allowed sender or a guest can be linked too.

The runtime's own answers can be replaced: `unknown_text` (a sender who is not linked), `linked_text` (the code
worked) and `bad_code_text` (it did not).

### Decide on each message

Links are enough when the agent has no tool that acts for the person. Use `resolver` when its tools read or change the data
of the person who writes: your server then gives a token of that person with each message, and the tools run with their
rights. It also lets your server answer some messages without the agent. It adds the time of one request to each message.

```yaml
users:
  mode: resolver
  resolver:
    url: https://app.example.com/channel/resolve
    secret: "{{secret.RESOLVER_SECRET}}"
```

The runtime posts the sender, the user it knows for them and the message, signed as the
[Standard Webhooks](https://www.standardwebhooks.com) specification says. **Check the signature** before you answer: the
answer holds a token. [This example](whatsapp-agent.md#your-server-decides-tools-with-the-persons-rights) does it. The `type`
says why the runtime asks:

| `type` | Why |
| --- | --- |
| `message` | A person wrote. When your server [asked the agent to work](#have-the-agent-work-first), the `type` inside `message` is `turn`. |
| `token` | The `token` of a person has expired while the agent works for them. Answer `run` with the same `user` and a new `token`. |

Your server answers one of these:

```json
{ "action": "run", "user": "u_123", "context": { "city": "Lyon" } }
```

```json
{ "action": "reply", "replies": ["Your plan has ended."] }
```

```json
{ "action": "ignore" }
```

With `run`, these fields are optional:

| Field | What it does |
| --- | --- |
| `context` | What the agent must know, for this message. |
| `append` | A text added to the message. |
| `text` | Replaces the words of the message. A voice note is then not transcribed: use it if your server transcribes. |
| `files` | `false` keeps the files of the message from the agent, for example because your server filed them. |
| `conversation` | The id of the conversation to go on with. Without it, the runtime keeps one for each user. |
| `app` | Another app that must answer. It must be in `resolver.apps`. |
| `token` | A [client token](../api/api-index.md#2-client-bearer-token-eut_) of this user, or an [exchanged one](../api/api-index.md#3-identity-provider-token-exchange-rfc-8693). With it, `conversation.key` is not needed. |

Each attachment of the message has a `url` that serves the file for 15 minutes.

If your server does not answer, the message is kept and tried again, 8 attempts in all. The agent is not called in the
meantime.

## When each of your users has their own account

Your customers can each connect their own WhatsApp number or Telegram bot. The agent then answers the people who write to
them. Set `accounts: true` on the provider, and leave out the settings that differ for each account:

```yaml
providers:
  phone:
    channel: whatsapp@1
    accounts: true
    config:
      app_secret: "{{secret.WHATSAPP_APP_SECRET}}"
      verify_token: "{{secret.WHATSAPP_VERIFY_TOKEN}}"
    conversation:
      key: "{{secret.PROJECT_KEY}}"
      users: { mode: open }
```

### Let them connect it themselves

Ask for a link from your server, and open it in your customer's browser. `ana` is the id you choose for the account, and
`user` is your id for the customer:

```bash
curl -X POST https://agents.example.com/v1/channels/support.phone/connect-links \
  -H "Authorization: Bearer $PROJECT_KEY" -H "Content-Type: application/json" \
  -d '{"account": "ana", "user": "u_123", "name": "Ana Silva", "return_url": "https://app.example.com/settings"}'
```

```json
{ "url": "https://agents.example.com/channels/support.phone/connect#eyJ...", "expires_in": 900 }
```

The page has one button. On WhatsApp it opens Meta's sign-up window, where your customer chooses their number. On
Telegram it asks for the bot's token. They then come back to `return_url`, with `account=ana&status=connected` added.

- The link connects this account only, once, and for 15 minutes unless you set `ttl`. Whoever has it can use it: ask for
  one when your customer presses your button, and give it to nobody else.
- `return_url` only tells your page what to show. Read the account with `GET` to be sure that it is connected.
- Set `TIDE_BG_PUBLIC_URL` to the public address of the runtime: the page is served there.

WhatsApp needs two more settings on the provider:

```yaml
    config:
      app_id: "1234567890"             # your Meta app
      signup_config_id: "9876543210"   # its Facebook Login for Business configuration
```

At Meta, before your customers can use it:

1. Create a Facebook Login for Business configuration for WhatsApp Embedded Signup. Its id is `signup_config_id`.
2. In the settings of Facebook Login for Business, turn on login with the JavaScript SDK, and add the runtime's address to
   the allowed domains and to the valid OAuth redirect URIs. It must be `https`.
3. Point the app's webhook to the provider's address, as in [the WhatsApp guide](whatsapp-agent.md).
4. Become a Tech Provider and pass App Review. Until then, only people with a role on your app can connect a number.

Each customer adds a payment method in WhatsApp Manager, for the messages that Meta charges.

### Connect it from your server

If you already have the settings of the account, send them:

```bash
curl -X PUT https://agents.example.com/v1/channels/support.phone/accounts/ana \
  -H "Authorization: Bearer $PROJECT_KEY" -H "Content-Type: application/json" \
  -d '{"user": "u_123", "name": "Ana Silva", "email": "ana@example.com",
       "settings": {"phone_number_id": "106540352242922", "access_token": "EAAG..."}}'
```

| Channel | Settings of an account | Webhook |
| --- | --- | --- |
| WhatsApp | `phone_number_id`, `access_token` | One for all the numbers: the provider's own address |
| Telegram | `token` | Nothing to set |

- The runtime checks the account with the platform before it answers, and starts without a restart. If new settings are
  refused, the account keeps the previous ones.
- `GET` on the same address gives the `status`: `open`, `opening` or `failing`, with the reason in `error`.
- `DELETE` disconnects the account and erases its settings, its links and its unsent messages. Deleting the user does the same.
- The settings are stored encrypted and never returned.
- The people who write are strangers: each has their own conversation, and none acts as your customer. Their usage is filed
  under your customer in the gateway.
- To write first, or to link a sender, name the account in the channel's id: `support.phone/ana`, written
  `support.phone%2Fana` in the address.

### Choose what the people who write may use

The agent is told whose account it answers on: "They write to: Ana Silva (id on the app's own site: u_123)". This comes from
the runtime, never from the message. Without more, the people who write have no access to your customer's data. List the
tools that the agent may use for them:

```yaml
tools:
  capabilities:
    grant:
      - module: mcp
    visitors:
      allow:
        - module: mcp
          tools: [free_slots, book]
      functions: [quote]
```

- As soon as `visitors` is there, the runtime hides and refuses every other tool and function when it answers these
  people. An empty `visitors: {}` leaves none. Your customer keeps all of them in your own app.
- A listed tool of an MCP server with `auth: host_token` or `oauth2` is called with the token of the customer who owns the
  account, so `free_slots` reads Ana's calendar. The call says for whom in `_meta.visitor`, an id that stays the same
  for each person. List only tools that are safe in the hands of anyone.
- With `host_token`, the runtime needs a token of that customer that has not expired, even when they are away:
  [send it from your server](connect-your-saas.md).
- A function reads whose account it is in `ctx.user.visitor_of`: `{"external_id": "u_123", "name": "Ana Silva"}`.
- `approve` still applies: the question goes to the person who writes. Do not count on it to protect your customer.
- These rules are for channels whose users have their own accounts, not for `users.mode: resolver`.

## Let a human take over

The owner of an account can answer someone themselves. Say how long the agent then leaves the chat to them:

```yaml
conversation:
  key: "{{secret.PROJECT_KEY}}"
  human_pause: 4h
```

When they write to a person on the platform, in the WhatsApp Business app for example, the agent stops the answer it was
writing and stays silent in that chat for 4 hours after their last message. The other chats go on. Without `human_pause`,
the agent goes on answering.

To take over from your own app, or to end a pause:

```bash
curl -X PUT https://agents.example.com/v1/channels/support.phone/links/33612345678/pause \
  -H "Authorization: Bearer $PROJECT_KEY" -H "Content-Type: application/json" -d '{"seconds": 3600}'

curl -X DELETE https://agents.example.com/v1/channels/support.phone/links/33612345678/pause \
  -H "Authorization: Bearer $PROJECT_KEY"
```

- Send `{}` for a pause that lasts until you end it.
- Send your team's answers with [a message](#6-write-first): it is sent during a pause too.
- The agent does not answer what the person wrote during the pause. It reads it, and what the human wrote, with their next
  message. It gets the text, and the names of the files and voice messages, but not what is in them.
- A turn that you [ask the agent for](#have-the-agent-work-first) is refused with `409 agent_paused`.
- `GET` on the link says whether it is `paused`, and until when.

WhatsApp reports what the owner writes only for a number that is also used in the WhatsApp Business app. In your Meta app,
subscribe to the `smb_message_echoes` field, beside `messages`. A Telegram bot has no owner's app: use the two requests.

## In the conversation

- **Several messages in a row.** By default each one gets an answer. With `conversation.batch: { idle: 2s, max: 10s }`, the
  runtime waits for 2 seconds of silence, 10 at most, and answers them together.
- **Stopping.** `/stop` stops the answer being written and drops the messages that wait behind it. Add your own words with
  `conversation.stop_words: [stop, arrête]`. A message stops the agent only if it is one of them and nothing else;
  capitals and a final `.` or `!` do not matter.
- **Approvals and questions.** They are asked in the chat, with buttons when the platform has them, else by number.
- **Files.** A file that a tool gives for the user is sent in the chat, if the channel can send files.
- **Groups.** The agent does not answer messages from groups. `texts.group` is sent instead, if you set it.
- **What the agent says while it works.** All the texts of a turn are sent. With `conversation.answers: last`, only the
  last one is.

### The runtime's own words

They are in English. Replace those you want:

```yaml
conversation:
  key: "{{secret.PROJECT_KEY}}"
  texts:
    failed: Désolé, je n'ai pas pu répondre. Réessayez.
    approve: Accepter
    refuse: Refuser
```

| `texts` | When it is sent |
| --- | --- |
| `failed` | The message could not be answered. |
| `file_failed` | A file could not be sent. `%s` is its name. |
| `no_answer` | The agent ended with no text and no file. Nothing is sent if it is not set. |
| `group` | Someone wrote in a group. Nothing is sent if it is not set. |
| `stopped` | The person wrote `/stop`. |
| `approve_action`, `approve`, `refuse` | The agent asks for an approval: the sentence and the two buttons. |
| `reply_number`, `reply_several` | The platform has no buttons: how to choose one, or several. |
| `open_app` | A question that this channel cannot show. |
| `ask_closed` | The person answered a question that is closed. |

## If something does not work

| What you see | What to check |
| --- | --- |
| The webhook address answers `404` | The channel is not in the app, or `channel_plugins` is off. |
| It answers `503` | The channel is asked for and not open: a secret is missing, or it did not start. The log of `tide-background` says why. |
| `404 channel_not_found` from the API | The id is not `<app>.<provider>`, or your key is not from the project of `conversation.key`. |
| "I don't know this account yet" | The sender is not linked. Compare its form with the ids in `GET /v1/channels/{channel}/links`. |
