---
id: connect-whatsapp
title: How to connect WhatsApp
---

# How to connect WhatsApp

The runtime ships with a WhatsApp channel for the Meta Cloud API. In this guide you connect a WhatsApp number to an
app. Read [How to connect a messaging channel](connect-a-channel.md) first: links, context, files and events work
as described there.

Never done this at Meta? [Your agent on WhatsApp, from zero](whatsapp-agent.md) gives every step, from the installation to
production.

Experimental: channels as plugins need the `channel_plugins` [feature gate](../versioning.md), and may change.

## 1. Get four values from Meta

In your app on [developers.facebook.com](https://developers.facebook.com), made for the use case **Connect with customers
through WhatsApp**:

| Setting | Where |
| --- | --- |
| `phone_number_id` | WhatsApp, API setup. It is the id of the number, not the number. |
| `access_token` | [A system user](whatsapp-agent.md#7-replace-the-temporary-token) of your business, with the permissions `whatsapp_business_messaging` and `whatsapp_business_management`. The token shown in API setup is temporary. |
| `app_secret` | App settings, Basic. The channel refuses every message that is not signed with it. |
| `verify_token` | You make it: `openssl rand -hex 32`. |

## 2. Add the channel to the app

There is nothing to install.

```yaml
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
              users: { mode: linked }
```

Set each secret with `tide secret set <app> <name>`. The command asks for the value, so that it does not stay in the history
of your terminal.

| Optional setting | Default | |
| --- | --- | --- |
| `list_button` | `Choose` | The label of the button that opens a list of choices |
| `api_version` | `v27.0` | The version of Meta's Graph API: see [Versions of Meta's API](#versions-of-metas-api) |
| `api_base` | `https://graph.facebook.com` | Another address, for tests |

### Versions of Meta's API

Each release of TideRT is written for one version of Meta's Graph API, and uses it unless you set `api_version`. Leave it out
to move to a newer version with TideRT. Set it to keep a version while you test, or to try a newer one on one number first:
each provider has its own.

Meta keeps a version for about two years. A version that has expired still answers, with a newer one in its place, and the
answers may change. The channel compares the version that Meta says it used with the one you asked for, and writes one line
in the runtime's log when they differ. The dates are in
[Meta's changelog](https://developers.facebook.com/docs/graph-api/changelog/).

## 3. Give Meta the address

For an app named `support` and the provider `phone`, the address is:

```text
https://agents.example.com/channels/support.phone
```

In **Use cases**, **Customize**, **Configuration**, enter this address and your `verify_token`, then subscribe to the `messages` field. The
runtime must be running: Meta calls the address at once to check it.

Then subscribe your app to the Messaging account that holds the number. Until you do, Meta sends nothing:

```bash
curl -X POST "https://graph.facebook.com/v27.0/<MESSAGING_ACCOUNT_ID>/subscribed_apps" \
  -H "Authorization: Bearer $WHATSAPP_TOKEN"
```

Meta sends the messages of all the numbers of one Meta app to one address. A channel serves one number, and leaves out
the messages of the others with a line in the log. For several numbers, give each its own address in Meta's settings.

## 4. Link people

Send a [link code](connect-a-channel.md#4-say-who-is-writing), or link a number that your product already checked with a code
sent to it. A number that someone only typed proves nothing: it may be another person's.

```bash
curl -X PUT "https://agents.example.com/v1/channels/support.phone/links/%2B33%206%2012%2034%2056%2078" \
  -H "Authorization: Bearer $SECRET_KEY" -H "Content-Type: application/json" \
  -d '{"user": "u_123"}'
```

Write the number as you like: `+33 6 12 34 56 78`, `0033612345678` and `33612345678` are the same sender. The country
code is required: `06 12 34 56 78` is refused, because it does not say in which country.

**People with a username.** WhatsApp can hide the number of a person who has a username, and give an id such as
`FR.13491208655302741918` instead. The channel keeps the id under which it first saw each person, so someone you linked by
number and who wrote at least once stays linked. If their number is hidden from their first message, a link made with
the number does not apply: use a link code.

When a person changes their number, WhatsApp gives them a new identity. They link their account again.

## What people can send and receive

| On WhatsApp | For the agent |
| --- | --- |
| Text | The text |
| Voice note, audio | Its transcription, marked as a voice note |
| Image, sticker, document, video | A file, with its caption |
| Location, contact card | A line of text that describes it |
| A press on a button or a list | The choice |
| Reaction | Nothing |

| From the agent | On WhatsApp |
| --- | --- |
| Markdown | WhatsApp's own bold, italics, lists, quotes and code. WhatsApp has no tables: each row becomes one line |
| Up to 3 short choices | Buttons |
| 4 to 10 choices, or long labels | A list |
| JPEG and PNG up to 5 MB, MP4 up to 16 MB, audio up to 16 MB | An image, a video, an audio message |
| Other files up to 100 MB | A document |

The person sees "typing…" and the read mark while the agent works.

## Limits

- **24 hours.** WhatsApp refuses a free message to someone who has not written for 24 hours. For a message that your
  product sends first, [give a template](connect-a-channel.md#when-the-platform-refuses-free-messages) that Meta
  approved. Only the variables of its body can be filled, and `language` is required.
- WhatsApp has no key against duplicates. If it takes a message and the connection is lost before its answer, the
  message is sent again.
- Groups are not answered.

## Troubleshooting

| What you see | Why |
| --- | --- |
| Meta cannot validate the address | The runtime is not reachable, or `verify_token` is not the same on both sides |
| `401` in Meta's webhook log | `app_secret` is wrong |
| "a message for the number … was left out" in the log | `phone_number_id` is not the number that received the message |
| "access_token is refused or has expired" | [Create a system user's token](whatsapp-agent.md#7-replace-the-temporary-token). Messages wait and are tried again |
| The address is validated, and nothing arrives | Your app is not subscribed to the Messaging account, or not to the `messages` field |
| `WhatsApp error 131042` | [Billing at Meta](whatsapp-agent.md#3-what-meta-wants-before-it-delivers): the payment method, the currency or the time zone is missing |

More in [If it does not answer](whatsapp-agent.md#if-it-does-not-answer).
