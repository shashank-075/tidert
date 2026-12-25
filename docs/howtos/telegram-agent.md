---
id: telegram-agent
title: Your agent on Telegram, from zero
---

# Your agent on Telegram, from zero

In this guide you write an agent and talk to it on Telegram. It runs on your computer: you need no server, no public
address and no code of your own.

You need:

- TideRT 0.6.0 or later: [install it](../install.md). `tided -version` gives yours.
- A Telegram account.
- A key for a model. The example uses OpenAI; [any OpenAI-compatible model](../language/01-getting-started.md#using-different-providers) works.

The commands are for Linux and macOS.

## 1. Create the bot

In Telegram, open [@BotFather](https://t.me/BotFather) and send `/newbot`. Choose a name, then a username that ends
with `bot`. BotFather answers with a token such as `123456:ABC-DEF`. Keep it secret: whoever has it controls the bot.

## 2. Turn channels on

Add these lines at the end of `~/.tide/config.yaml`. If one of these sections is already there, add to it instead of
writing it twice.

```yaml title="~/.tide/config.yaml"
public_api:
  enabled: true
features:
  channel_plugins: true
background:
  manage: true
```

`background.manage` makes the runtime start `tide-background`, the program that talks to Telegram.

Start the runtime in a terminal, and leave it open. If it already runs, stop it first.

```bash
cd ~/.tide && tided -config ~/.tide/config.yaml run
```

## 3. Write the agent

In another terminal, create a folder:

```bash
mkdir telegram-agent
```

Put this file in it:

```yaml title="telegram-agent/app.yaml"
schema_version: 1

app:
  app_id: telegram-agent
  name: Telegram agent
  version: "0.1.0"

runtime:
  mode: conversation

agents:
  - id: main
    role: worker
    brain:
      provider: openai
      backend: openai_compat
      model: gpt-4.1-mini
      config:
        api_key: "{{secret.OPENAI_API_KEY}}"
        base_url: https://api.openai.com/v1
    system_prompt: |
      You are a helpful assistant. People write to you on Telegram.
      Answer in their language, in a few short sentences.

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
              users: { mode: open }
```

`mode: open` answers anyone who finds the bot, and each answer is paid with your model key. It is there for your first
message: step 6 closes it.

## 4. Install it and give it its secrets

```bash
tide install ./telegram-agent
```

The channel acts with a project key. Create one, from the folder where the runtime keeps its database:

```bash
cd ~/.tide && tided -config ~/.tide/config.yaml key create --agent telegram-agent
```

The key starts with `sk_` and is shown once. Now set the three secrets. Each command asks for its value, so that it does
not stay in the history of your terminal:

```bash
tide secret set telegram-agent OPENAI_API_KEY
tide secret set telegram-agent TELEGRAM_TOKEN
tide secret set telegram-agent PROJECT_KEY
```

The bot connects within a minute. The log of the runtime then says `channel: instance open`, with
`instance=telegram-agent.bot`.

## 5. Talk to it

Open your bot in Telegram, press **Start**, and write to it. It answers "Your account is linked. You can write to me
here." to **Start**, then the agent answers your messages.

It remembers the conversation, and reads the photos and documents you send if your model can. Voice notes need
[a transcription service](../deployment/runtime-config.md#voice).

## 6. Choose who may write

**Only you, or a few people.** Read the id of those who have already written, with the project key:

```bash
curl http://127.0.0.1:8000/v1/channels/telegram-agent.bot/links -H "Authorization: Bearer sk_..."
```

Give the `sender` you find to `app.yaml`, then run `tide install ./telegram-agent` again:

```yaml
              users: { mode: allowlist, allow: ["123456789"] }
```

Anyone else is told that the bot does not know them, and no model is called.

**The users of your product.** Use `mode: linked`: each person links their Telegram account with a code that your
product gives them, and the agent knows which of your users is writing. See
[Say who is writing](connect-a-channel.md#4-say-who-is-writing). Those who wrote while the bot was open stay
known as guests until you [remove their link](../api/api-users.md#channel-links).

## If it does not answer

The log of the runtime says why.

| What you see | What to do |
| --- | --- |
| No `channel: instance open` after a minute | Check the three secrets with `tide secret list telegram-agent`, and the lines of step 2 |
| `conversation.key is not set` | Set `PROJECT_KEY` |
| `token is refused` | Copy the token from @BotFather again |
| `this bot already sends its messages to a webhook` | The bot is used by another server. Create another bot |
| "I don't know this account yet" | You are not in `allow`, or not linked |

## Next

- [Give the agent tools](../tutorial/03-add-a-tool.md)
- [Send a message first, run a routine, hear what happens](connect-a-channel.md#6-write-first)
- [What Telegram can send and receive, and its limits](connect-telegram.md)
- [Put it in production](deploy-to-production.md)
