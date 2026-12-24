---
id: image
title: image Module
sidebar_label: image
description: Read, crop, resize, retouch, split and combine the images of the workspace.
---

# image

Work on the images of the conversation's workspace: a photo the user sent
(saved under `attachments/`) or an image an agent made. The module reads an
image's size and format, applies a list of edits, cuts one image into several
and puts several into one. Every result is written as a new file in the
workspace and, by default, shown to the model so it can check what it made.

The module id is `image`; its code is in
`runtime/internal/infrastructure/modules/imagetool`.

:::tip Exact tools and parameters
**`catalog.describe_module image`** returns the real tools and every parameter,
from the live registry, including the full list of edit steps. Use it instead
of trusting a list here.
:::

Tools, at a glance: `info`, `edit`, `split`, `combine`.

## When to use which

- Before cropping by pixels → `info`, for the width and height (and whether
  the image has transparency). `show: true` also shows it.
- One image, one result → `edit` with `steps`, applied in order: `crop`,
  `crop_anchor`, `resize`, `fit`, `fill`, `rotate`, `flip`, `pad`, `trim`,
  `overlay`, `background`, `brightness`, `contrast`, `saturation`, `gamma`,
  `hue`, `sharpen`, `blur`, `denoise`, `edges`, `grayscale`, `sepia`, `invert`.
- One image, many results (a shelf photo into one photo per product) →
  `split` with `regions`; optional `steps` then apply to every part.
- Many images, one result (side by side, stacked, a grid) → `combine` with
  `layout: row | column | grid`.

## Gotchas that matter

- **Paths are inside the workspace.** Nothing outside it is read or written,
  and a conversation without a workspace cannot use the module.
- **The original is kept.** `edit` saves next to the source as
  `<name>-edited.<ext>` (then `-edited-2`, ...) unless `output` names a file;
  `split` names parts `<name>-part1`, `-part2`, ... unless a region gives
  `output`. `combine` needs `output`. The output's extension chooses the
  format (`.jpg`, `.png`, `.gif`, `.bmp`, `.tiff`); JPEG `quality` defaults
  to 90.
- **Crop in percent** with `"unit": "percent"` when the size is not known
  yet.
- **A phone photo is turned the right way up** (its EXIF orientation) before
  any step.
- **`split` is all or nothing:** every region is checked and cut before any
  file is written, so one bad region leaves the workspace unchanged.
- **Limits:** 40 MB and 50 megapixels per input image, 10,000 pixels a side
  for a result, 16 images per `info` or `combine` call, 30 regions per
  `split`. At most six images are shown per call.
- All four tools are `RiskLow`.

## A working app

Compiles as-is. The brain calls the provider directly with your key; on a runtime connected to a TideRT gateway, use a model the gateway serves instead (see [where the model runs](../../language/03-agents.md#where-the-model-runs-directly-or-through-your-gateway)).

```yaml
app:
  app_id: photo_studio
  name: Photo Studio
runtime:
  mode: conversation
  entry_agent: main
agents:
  - id: main
    system_prompt: |
      You prepare product photos. The photos the user sends are in
      attachments/. Read their size with image.info, then make square
      1000x1000 images on a white background with image.edit (a pad step),
      or cut a photo of several products into one image each with
      image.split. Never overwrite the user's originals.
    brain:
      provider: openai
      backend: openai_compat
      model: gpt-4.1
      config:
        api_key: "{{secret.OPENAI_API_KEY}}"
        base_url: https://api.openai.com/v1
tools:
  modules:
    image: {}
  capabilities:
    grant:
      - module: image
        tools: [info, edit, split, combine]
```

A call the agent might make, turning a photo into a square product image:

```json
{
  "path": "attachments/shoe.jpg",
  "steps": [
    {"op": "trim", "tolerance": 10},
    {"op": "pad", "width": 1000, "height": 1000, "color": "white", "margin": 40}
  ],
  "output": "products/shoe-square.jpg"
}
```

## Related

- [filesystem](filesystem.md) - list, move and delete the files the module writes
- [Workdir sandbox](../runtime/workdir-sandbox.md) - where the workspace is and what may be written
