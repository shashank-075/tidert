---
id: connect-whatsapp
title: How to connect WhatsApp
---

# How to connect WhatsApp

The runtime ships with a WhatsApp channel for the Meta Cloud API. In this guide you connect a WhatsApp number to an
app. Read [How to connect a messaging channel](connect-a-channel.md) first: links, context, files and events work
as described there.

Experimental: channels as plugins need the `channel_plugins` [feature gate](../versioning.md), and may change.

## 1. Get four values from Meta

In your app on [developers.facebook.com](https://developers.facebook.com), with the WhatsApp product added:

| Setting | Where |
| --- | --- |
| `phone_number_id` | WhatsApp, API setup. It is the id of the number, not the number. |
| `access_token` | A system user of your business, with the `whatsapp_business_messaging` permission. The token shown in API setup is temporary. |
| `app_secret` | App settings, Basic. The channel refuses every message that is not signed with it. |
| `verify_token` | You choose it: any long random text. |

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

Set each secret with `tide secret set <app> <name> <value>`.

| Optional setting | Default | |
| --- | --- | --- |
| `list_button` | `Choose` | The label of the button that opens a list of choices |
| `api_version` | `v27.0` | The version of Meta's Graph API |
| `api_base` | `https://graph.facebook.com` | Another address, for tests |

## 3. Give Meta the address

For an app named `support` and the provider `phone`, the address is:

```text
https://hooks.example.com/channels/support.phone
```

In WhatsApp, Configuration, enter this address and your `verify_token`, then subscribe to the `messages` field. The
runtime must be running: Meta calls the address at once to check it.

Meta sends the messages of all the numbers of one Meta app to one address. A channel serves one number, and leaves out
the messages of the others with a line in the log. For several numbers, give each its own address in Meta's settings.

## 4. Link people

Send a [link code](connect-a-channel.md#4-say-who-is-writing), or link a number that your product already checked:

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
| Markdown | WhatsApp's own bold, italics, lists and code |
| Up to 3 short choices | Buttons |
| 4 to 10 choices, or long labels | A list |
| JPEG and PNG up to 5 MB, MP4 up to 16 MB, audio up to 16 MB | An image, a video, an audio message |
| Other files up to 100 MB | A document |

The person sees "typing…" and the read mark while the agent works.

## Limits

- **24 hours.** WhatsApp refuses a free message to someone who has not written for 24 hours. An answer to a message is in
  time. A message that [your product sends first](connect-a-channel.md#6-write-first) may be refused; message templates are not supported yet.
- WhatsApp may take a message and fail to deliver it later. The channel logs the reason. The state of the message
  stays `sent`.
- WhatsApp has no key against duplicates. If it takes a message and the connection is lost before its answer, the
  message is sent again.
- Groups are not answered.

## Troubleshooting

| What you see | Why |
| --- | --- |
| Meta cannot validate the address | The runtime is not reachable, or `verify_token` is not the same on both sides |
| `401` in Meta's webhook log | `app_secret` is wrong |
| "a message for the number … was left out" in the log | `phone_number_id` is not the number that received the message |
| "access_token is refused or has expired" | Create a permanent token. Messages wait and are tried again |
