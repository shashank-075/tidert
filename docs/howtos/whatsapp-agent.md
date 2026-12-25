---
id: whatsapp-agent
title: Your agent on WhatsApp, from zero
---

# Your agent on WhatsApp, from zero

In this guide you write an agent and talk to it on WhatsApp, then you open it to the users of your product with your own
number. You need no code for the first part, and no copy of TideRT's source.

1. [Your first answer](#part-1-your-first-answer), on your computer, with a free test number from Meta.
2. [The users of your product](#part-2-the-users-of-your-product): the agent knows who writes, and acts with their rights.
3. [Production](#part-3-production): your server, your number, and what Meta asks for.

You need:

- TideRT 0.6.3 or later: [install it](../install.md). `tided -version` gives yours. Do not follow this guide with an
  older one: through the public address of step 5, it could let anyone call your runtime.
- A Facebook account, and a phone with WhatsApp.
- A key for a model. The example uses OpenAI; [any OpenAI-compatible model](../language/01-getting-started.md#using-different-providers) works.
- [`cloudflared`](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/downloads/), a
  free program that gives your computer a public address. Unlike Telegram, WhatsApp only delivers messages to one.

The commands are for Linux and macOS. The names of Meta's pages are those of December 2026.

## Part 1. Your first answer

### 1. Create the app at Meta

1. On [developers.facebook.com](https://developers.facebook.com), register as a developer if you are not one yet.
2. In [My Apps](https://developers.facebook.com/apps), choose **Create App**. Give a name and your email, then the use
   case **Connect with customers through WhatsApp**.
3. Choose a business portfolio, or create one, and finish.
4. Choose **Start using the API**. On the **API Setup** page, choose a Messaging account or create one. Meta gives you a
   test number with it.
5. Add your own phone number as the recipient (**To**), and confirm it with the code that WhatsApp sends you.
6. Choose **Generate access token**, then **Send message**. You receive a message from the test number. **Reply to it**:
   for 24 hours, your agent may then write to you.

Keep these five values:

| Value | Where | Secret? |
| --- | --- | --- |
| Phone number ID | **API Setup**, under **From**. It is an id, not the phone number | No |
| Messaging account ID | **API Setup** | No |
| Access token | **API Setup**. This one is for today only: [step 7](#7-replace-the-temporary-token) replaces it | Yes |
| App secret | **App settings**, **Basic** | Yes |
| Verify token | You make it: `openssl rand -hex 32` | Yes |

### 2. Turn channels on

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

Start the runtime in a terminal, and leave it open. If it already runs, stop it first.

```bash
cd ~/.tide && tided -config ~/.tide/config.yaml run
```

### 3. Write the agent

In another terminal, create a folder:

```bash
mkdir whatsapp-agent
```

Put this file in it, with your phone number ID and your own number:

```yaml title="whatsapp-agent/app.yaml"
schema_version: 1

app:
  app_id: whatsapp-agent
  name: WhatsApp agent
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
      You are a helpful assistant. People write to you on WhatsApp.
      Answer in their language, in a few short sentences.

tools:
  modules:
    channels:
      config:
        providers:
          phone:
            channel: whatsapp@1
            config:
              phone_number_id: "106540352242922"
              access_token: "{{secret.WHATSAPP_TOKEN}}"
              app_secret: "{{secret.WHATSAPP_APP_SECRET}}"
              verify_token: "{{secret.WHATSAPP_VERIFY_TOKEN}}"
            conversation:
              key: "{{secret.PROJECT_KEY}}"
              users: { mode: allowlist, allow: ["+33612345678"] }
```

`allow` holds the numbers that may use the agent, with their country code. Anyone else is told that they are not known,
and no model is called.

### 4. Install it and give it its secrets

```bash
tide install ./whatsapp-agent
```

The channel acts with a project key. Create one, from the folder where the runtime keeps its database:

```bash
cd ~/.tide && tided -config ~/.tide/config.yaml key create --agent whatsapp-agent
```

The key starts with `sk_` and is shown once. Now set the five secrets. Each command asks for its value, so that it does
not stay in the history of your terminal:

```bash
tide secret set whatsapp-agent OPENAI_API_KEY
tide secret set whatsapp-agent WHATSAPP_TOKEN
tide secret set whatsapp-agent WHATSAPP_APP_SECRET
tide secret set whatsapp-agent WHATSAPP_VERIFY_TOKEN
tide secret set whatsapp-agent PROJECT_KEY
```

Within a minute, the log of the runtime says `channel: instance open`, with `instance=whatsapp-agent.phone`. That is the
id of your channel: the app, a dot, the provider's name.

### 5. Give your computer a public address

In a third terminal:

```bash
cloudflared tunnel --url http://localhost:8000
```

It prints an address such as `https://some-words.trycloudflare.com`. Before you give it to Meta, check what it opens:

```bash
curl -s -o /dev/null -w '%{http_code}\n' https://some-words.trycloudflare.com/api/apps
# 403
```

**If you see anything but `403`, stop `cloudflared` and do not go on.** On your computer the runtime asks for no
password, so it must refuse whatever comes from outside. It makes one exception, `/channels/`, where the channel only takes
what Meta signed with your app secret.

:::warning Keep it closed
- Never make the tunnel rewrite the host name (`--http-host-header`, or `--host-header` with other tools). The runtime would
  take visitors for you, and answer them.
- Do not write the tunnel's address in `server.public_base_url`, for the same reason.
- Stop `cloudflared` when you have finished. Its address changes each time it starts.
:::

### 6. Connect Meta to your agent

**Give the address.** In your app at Meta: **Use cases**, **Customize**, then **Configuration**. Enter:

- **Callback URL**: `https://some-words.trycloudflare.com/channels/whatsapp-agent.phone`
- **Verify token**: the one you made in step 1

Meta calls the address at once to check it, so the runtime and the tunnel must be running. Then subscribe to the
**messages** field, in the list that appears.

**Subscribe your app to the account.** Without this, Meta accepts the address and sends nothing. `read` keeps the token out of your
history:

```bash
read -rs WHATSAPP_TOKEN
curl -X POST "https://graph.facebook.com/v27.0/<MESSAGING_ACCOUNT_ID>/subscribed_apps" \
  -H "Authorization: Bearer $WHATSAPP_TOKEN"
# {"success":true}
```

The same address with `GET` lists the apps that receive the account's messages. Yours must be there.

**Write to the test number.** The agent answers. It keeps the conversation, and reads the photos and documents you send if
your model can. Voice notes need [a transcription service](../deployment/runtime-config.md#voice).

### 7. Replace the temporary token

The token of **API Setup** expires within hours. When it does, the messages wait and the log says
`access_token is refused or has expired`. Create one for a *system user*, an account made for a program:

1. In [Business settings](https://business.facebook.com/settings), **System users**, choose **Add**. Take the role
   **Employee**: it only reaches what you give it, while an admin reaches every account of your business.
2. **Assign assets**: your app with **Manage app**, your Messaging account, and the WhatsApp account linked to it.
3. **Generate token**: choose your app, how long the token lasts, and two permissions, `whatsapp_business_messaging` and
   `whatsapp_business_management`. The channel needs no other.

Then give it to the agent. Nothing has to be restarted:

```bash
tide secret set whatsapp-agent WHATSAPP_TOKEN
```

If you chose a token that expires, write the date down: you must replace it before then.

## Part 2. The users of your product

So far, only the numbers in `allow` may write. Now your users do, and the agent must know which one is writing. There are two
ways, and the choice depends on your agent's tools:

| Your agent | Use |
| --- | --- |
| Answers from its instructions, or with tools that are the same for everyone | [Links](#links-the-runtime-knows-who-is-who) |
| Reads or changes **the data of the person** in your product | [Your server decides](#your-server-decides-tools-with-the-persons-rights) |

:::warning The one rule that protects your users
Tie a number to a user only when you have **proof** that it is theirs: a code sent to that number, or a code that they send
from it. If you trust a number typed in a form, anyone can type someone else's, or read another user's data by typing their own
number in the wrong account.
:::

### Links: the runtime knows who is who

```yaml
              users: { mode: linked }
```

Install the app again. When a signed-in user wants to connect WhatsApp, your server asks for a code:

```bash
curl -X POST "https://agents.example.com/v1/channels/whatsapp-agent.phone/link-codes" \
  -H "Authorization: Bearer $PROJECT_KEY" -H "Content-Type: application/json" \
  -d '{ "user": "u_123", "ttl": 900 }'
```

Show them a button that opens WhatsApp with the code already written: `https://wa.me/<your number, digits only>?text=<code>`. They press
send, once, and they are linked. The code works once and expires.

When they change their number, disconnect WhatsApp or close their account, remove the link
([`DELETE`](../api/api-users.md#channel-links)). Phone companies give old numbers to other people.

### Your server decides: tools with the person's rights

Your tools must run **as the person who writes**. So the runtime asks your server about each message, and your server answers
with that person's token. First make your product's tools available to the agent: steps 1 to 5 of
[Connect your SaaS](connect-your-saas.md). Then:

```yaml
            conversation:
              key: "{{secret.PROJECT_KEY}}"
              users:
                mode: resolver
                resolver:
                  url: https://app.example.com/channel/resolve
                  secret: "{{secret.CHANNEL_SECRET}}"
```

Make the secret with `echo "whsec_$(openssl rand -base64 32)"`, and give the same one to your server. For each message, your
server:

1. **Checks the signature.** Without it, anyone who finds the address can pretend to be the runtime.
2. **Finds the user** of this number, among the numbers that were proven.
3. **Gets a runtime token** for them, and lends your tools their token.
4. **Answers** with both.

```ts
import express from "express";
import { Webhook } from "standardwebhooks";

const runtime = new Webhook(process.env.CHANNEL_SECRET!);
const app = express();

app.post("/channel/resolve", express.raw({ type: "application/json" }), async (req, res) => {
  let ask: any;
  try {
    ask = runtime.verify(req.body.toString(), req.headers as Record<string, string>);
  } catch {
    return res.status(401).end();
  }
  const user = await userByProvenNumber(ask.sender.id);
  if (!user) {
    return res.json(
      ask.type === "message"
        ? { action: "reply", replies: ["I don't know this number. Connect WhatsApp in your account settings first."] }
        : { action: "ignore" },
    );
  }
  const token = await exchange(signFor(user)); // POST /oauth/token of the runtime
  await lendTools(user, token); // POST /api/apps/whatsapp-agent/mcp/<server>/oauth-token
  res.json({ action: "run", user: user.id, token });
});
```

`userByProvenNumber`, `signFor`, `exchange` and `lendTools` are yours to write:

- **`signFor`** signs a short token that names the user. The person is on WhatsApp, not signed in on your page, so there is no
  session to use: your server vouches for them. Declare your server in
  [`auth.issuers`](../deployment/runtime-config.md#authissuers), with `allowed_for: [token_exchange]` and `apps` set to this
  agent only.
- **`exchange`** and **`lendTools`** are the two requests of
  [Use your existing users](use-your-existing-users.md#2-exchange-a-users-token). Lend a token that is short and that only your tools
  accept.

The runtime asks two kinds of question, and your server answers both. With `type: message`, someone wrote, or your server
[asked the agent to work](connect-a-channel.md#have-the-agent-work-first). With `type: token`, a long answer is still running and
the token has expired: answer `run` again with the same `user` and a new token. Any other answer means that this person has
no access any more.
Every field is in [Decide on each message](connect-a-channel.md#decide-on-each-message).

### Write first, and follow what happens

- **Reminders, alerts, routines.** Your server can [send a message or make the agent work](connect-a-channel.md#6-write-first).
  After 24 hours without a message from the person, WhatsApp takes only a *template* that Meta approved. Create it in
  [WhatsApp Manager](https://business.facebook.com/wa/manage/), and name it in the request.
- **Your support team.** The channel can [tell your server](connect-a-channel.md#7-hear-what-happens) about every message,
  answer and failure.

## Part 3. Production

### 1. Your server

Install the runtime with [Deploy to production](deploy-to-production.md), then turn channels on:

```bash title="/etc/tide/tide.env"
TIDE_FEATURES__CHANNEL_PLUGINS=true
TIDE_BACKGROUND__MANAGE=true
```

The channel's address is now `https://agents.example.com/channels/whatsapp-agent.phone`. It uses the same public address as the
rest: open no other port. The one of `tide-background` (8090) stays private.

**One Meta app and one number for each environment.** A Meta app sends all its messages to one address: if your tests share the
app of your production, one of the two receives nothing.

### 2. Your number

The test number only writes to the recipients you confirmed. To use yours:

1. Take a number that receives calls or SMS and is **not used in WhatsApp**. If it is, delete its WhatsApp account first.
2. Add it in WhatsApp Manager, choose the name people will see, and confirm the code.
3. Register it. This also sets its two-step verification PIN, six digits that you choose. Keep the PIN with your
   secrets: you need it to move or delete the number.

```bash
read -rs WHATSAPP_TOKEN; read -rs WHATSAPP_PIN
curl -X POST "https://graph.facebook.com/v27.0/<PHONE_NUMBER_ID>/register" \
  -H "Authorization: Bearer $WHATSAPP_TOKEN" -H "Content-Type: application/json" \
  -d '{"messaging_product": "whatsapp", "pin": "'"$WHATSAPP_PIN"'"}'
curl "https://graph.facebook.com/v27.0/<PHONE_NUMBER_ID>?fields=status" -H "Authorization: Bearer $WHATSAPP_TOKEN"
# {"status":"CONNECTED","id":"..."}
```

4. Put the new phone number ID in `app.yaml` and install the app again.
5. If the number is in another Messaging account, [subscribe your app](#6-connect-meta-to-your-agent) to that one too.

Meta takes 10 registrations of a number in 72 hours at most: read the error before you try again.

### 3. What Meta wants before it delivers

| Do this | Where | If you do not |
| --- | --- | --- |
| Publish the app. It needs an icon, a privacy policy and a page on data deletion | **Publish**, in your app | Some messages are not sent to your server |
| Set the country, the currency, the time zone **and** a payment method | [Billing Hub](https://business.facebook.com/billing_hub/), for this Messaging account | Error `131042`. Answers stop after the free ones of the month, and templates do not leave |
| Have your templates approved | WhatsApp Manager | You cannot write first |
| Verify your business | Business settings | You may write first to 250 people in 24 hours |

Meta gives each number 1,000 free answers a month, then charges for each one
([its prices](https://developers.facebook.com/documentation/business-messaging/whatsapp/pricing)).

Error `131042` is easy to miss: Meta takes the message, then says later that it did not deliver it. The log has
`channel: the platform did not deliver a message`, or `did not deliver an invitation` for a template, and your server gets
`message.failed`.

### 4. Security

- [ ] The runtime has [authentication on](../language/22-auth.md), and answers over HTTPS only.
- [ ] No one is in `mode: open`. Anyone could then use your model at your expense.
- [ ] A number is tied to a user only with proof, and the link goes away with the number or the account.
- [ ] Every tool checks the rights of the user in its token. What the agent knows about a person, in `context`, protects
      nothing.
- [ ] Tools that pay, send or delete [ask first](connect-your-saas.md#5-ask-before-acting). The person answers in the chat.
- [ ] The app secret, the tokens, the PIN and the `sk_` key are in `tide secret` or your secret manager: never in
      `app.yaml`, a repository or a page.
- [ ] The system user is an **Employee** with two permissions, for this app and this account.
- [ ] If a secret leaks, make a new one at Meta and set it again with `tide secret set`. Then revoke the old one.

### 5. Check it before your users do

1. Your number answers a message from a linked user, with their data.
2. A number you do not know gets no data, and no answer from the agent.
3. A linked user cannot obtain another user's data, even by asking for it.
4. A photo, a document and a voice note are read.
5. A tool that asks first shows its buttons, and **no** does nothing.
6. Your server writes first to someone silent for 24 hours: the template arrives, then the message once they answer.
7. The link is removed: the person is not known any more.

## If it does not answer

The log of the runtime says why. Follow the message, in this order:

| What you see | What to do |
| --- | --- |
| No `channel: instance open` after a minute | `tide secret list whatsapp-agent` must show the five secrets. Else look for `channel: instance not opened`, which says why |
| `phone_number_id must be the number's id` | You gave the phone number. Take the **Phone number ID** |
| Meta cannot validate the address | Open the address in a browser. `403`: the channel is reached, so the verify token differs. `404`: check the id after `/channels/`, and `channel_plugins`. `503`: the channel is not open yet. Nothing: the tunnel or the runtime is stopped |
| The address is validated, and nothing arrives | Subscribe to the **messages** field, **and** [your app to the account](#6-connect-meta-to-your-agent). Then publish the app |
| `401` on what Meta sends | The app secret is not the one of this app |
| `a message for the number … was left out` | `phone_number_id` is not the number that people write to |
| "I don't know this account yet" | The number is not in `allow`, or not linked. A person [whose number is hidden](connect-whatsapp.md#4-link-people) needs a link code |
| `access_token is refused or has expired` | [Replace the token](#7-replace-the-temporary-token). The waiting messages then go out |
| `WhatsApp error 131030` | A test number only writes to the recipients of **API Setup** |
| `WhatsApp error 131042` | Billing: see [what Meta wants](#3-what-meta-wants-before-it-delivers) |
| `WhatsApp error 131047` | More than 24 hours without a message from the person: give a template |
| `WhatsApp error 133010` | The number is not registered: [step 2](#2-your-number) |

## Next

- [What WhatsApp can send and receive, and its limits](connect-whatsapp.md#what-people-can-send-and-receive)
- [Links, context, routines, events: everything a channel does](connect-a-channel.md)
- [The same agent on Telegram](connect-telegram.md)
