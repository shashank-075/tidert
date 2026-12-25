---
id: attach-files-to-chat
title: Attach files to a chat session
sidebar_label: Attach files to chat
---

A user sends files with a message: a photo, a PDF, a spreadsheet, a source
file. TideRT stores each file once, passes its content to the agent's
model in the form that model can read, and, when the conversation has a
working directory, copies it there so the agent can open it again later.

TideRT has no chat window of its own: the file picker, drag-and-drop and
paste are part of your interface. This page says what your interface
sends, what the agent receives, and what to set in `app.yaml`.

## What your interface does

1. **Read what the agent accepts.** `GET /v1/agents/{agent}` returns
   `interface.attachments`:

   ```json
   { "enabled": true, "categories": ["document"], "max_file_bytes": 33554432, "max_files": 10 }
   ```

   `categories` is [`app.attachments`](../language/02-app-config.md)
   (`image`, `document`, `audio`, `video`; `all` or `*` in `app.yaml` gives
   the four). `enabled` is `false`
   when `app.attachments` is empty or `ui.features.attachments` is `false`:
   hide the paperclip then. These values describe the agent for your
   interface; the runtime itself accepts any file type on any agent, so
   filter by category in your picker.

2. **Upload each file** with `POST /v1/files` (up to 32 MB). The answer
   gives its `hash`. See
   [File uploads](../api/api-agents-and-files.md#file-uploads-and-attachment-downloads).

3. **Send the message** with up to 10 files:

   ```json
   {
     "message": "What is the total on this invoice?",
     "attachments": [{ "hash": "9f86...", "name": "invoice.pdf" }]
   }
   ```

   `name` and `mime` are optional; without `mime` the runtime reads the
   type from the file's content. A message may be files alone. Only the
   caller that uploaded a file may attach it, for 24 hours after the upload.

## What the agent receives

The content reaches the model in the same turn, with no tool call:

| File | Sent to the model as |
| --- | --- |
| Text (`text/*`, JSON, YAML, XML, CSV, TOML, SQL, JavaScript...) in UTF-8 | Its text, inline, up to 256 KB; a longer file is cut, with a `[… document truncated …]` marker. |
| PDF, DOCX, PPTX, XLSX | Their text, extracted, then inline like a text file. |
| PDF with no text (a scan) | With an OCR worker configured: the text OCR reads, at once, marked as read by OCR. Without one: the PDF itself, for a model that reads PDFs. |
| Image | The image. For a brain with `vision: false`, the text OCR reads in it, at once, when an OCR worker is configured; otherwise nothing. |
| Audio, video | The file itself, for a model that takes them. |
| Anything else (an archive, a binary) | A note with its name, type and size. With a working directory, the note gives its path; without one, it says the file cannot be read here. |

The same message is sent the same way on every later turn, so the
provider's prompt cache keeps working across turns.

Two brain keys limit images ([agents](../language/03-agents.md)):

- `vision: false` takes images out of every request.
- `max_images_per_turn: N` keeps the N newest images; older ones are
  replaced by a line naming them.

## When the conversation has a working directory

With `runtime.workdir_mode` other than `none`, every file the user attached
in the conversation is copied to `attachments/<name>` in the working
directory. A `.zip` archive is also unpacked into `attachments/<name>/`,
without its extension.

You configure nothing else: the runtime adds to every agent's context the
list of the files attached so far, with their paths. To let the agent
re-read a file, quote a line range or search across files, grant
`filesystem`:

```yaml title="app.yaml"
app:
  app_id: doc-analyst
  name: Doc Analyst
  attachments: [document]

runtime:
  mode: conversation
  workdir_mode: auto

agents:
  - id: main
    role: assistant
    brain:
      provider: ollama
      model: qwen2.5:7b-16k
      backend: openai_compat
      config:
        base_url: http://localhost:11434/v1
        api_key: ollama
    system_prompt: |
      You analyse attached documents. Use read when you need a
      precise quote by line range, and cite as [filename] or
      [filename · lines A-B].

tools:
  modules:
    filesystem: {}
  capabilities:
    default_policy: auto
    grant:
      - module: filesystem
        tools: [read, glob, grep]
```

`filesystem` is scoped to the working directory (see
[Workdir sandbox](../reference/runtime/workdir-sandbox.md)).

With `workdir_mode: none`, the agent still reads each file in the turn it
was sent, as in the table above, but nothing is written to disk and there
is no file to open later:

```yaml title="app.yaml"
app:
  app_id: simple-chat
  name: Simple Chat
  attachments: [document]

runtime:
  mode: conversation
  workdir_mode: none

agents:
  - id: main
    role: assistant
    brain:
      provider: ollama
      model: qwen2.5:7b-16k
      backend: openai_compat
      config:
        base_url: http://localhost:11434/v1
        api_key: ollama
    system_prompt: |
      You answer questions about the documents the user
      attaches. Cite filenames in brackets, e.g. [report.pdf].
```

## Troubleshooting

### "The agent doesn't see my file"

1. **Did the message carry it?** `GET /v1/conversations/{id}/messages`
   lists the `attachments` of each message. If the list is empty, the
   upload or the `attachments` field of your request failed: check its
   answer (`422` names the field).
2. **Can the model read that type?** A scanned PDF needs an OCR worker or
   a model that reads PDFs; an image needs a model with vision; an archive
   or a binary needs a working directory and a tool that opens it.
3. **Was the text cut?** A text file over 256 KB is cut. Give the agent a
   working directory and `filesystem` so it reads the rest.
4. **Is the agent allowed to re-read it?** With a working directory but no
   `filesystem` grant, `read` returns a permission error.

## Going further

- [`app.attachments`](../language/02-app-config.md)
- [Client manifest](../language/44-client-manifest.md)
- [Agents, files and workspace](../api/api-agents-and-files.md)
- [Workdir sandbox](../reference/runtime/workdir-sandbox.md)
- [filesystem module](../reference/modules/filesystem.md)
