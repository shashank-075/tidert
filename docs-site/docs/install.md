---
id: install
title: Install
sidebar_label: Install
sidebar_position: 0
---

# Install

The runtime is one Go program and its workers. Install a release on Linux,
macOS or Windows, or run it from the repository with Go 1.27 or Docker.

## From a release

Linux and macOS (amd64 and arm64):

```bash
curl -fsSL https://get.tidert.dev | bash
```

Windows (x64; Windows on Arm runs it through its built-in emulation), in PowerShell:

```powershell
iex "& { $(irm https://get.tidert.dev/install.ps1) }"
```

Both check each archive against the release's checksums, install `tide`, `tided`
and `tide-gateway` (in `~/.local/bin`, or `%LOCALAPPDATA%\tide\bin` added to
your `PATH` on Windows), write a starting config (`~/.tide/config.yaml`,
or `%APPDATA%\tide\config.yaml` on Windows) and register `tided` as a service
(on Windows, from an administrator terminal). Set `TIDE_VERSION=v0.1.0` to pick
a version. Start it by hand with `tided -config <config> run`.

## With Docker: runtime, gateway and dashboard

```bash
git clone https://github.com/tidert/tidert.git
cd tidert/deploy/quickstart
./up.sh
```

On this machine only:

| | |
| --- | --- |
| Runtime | `http://127.0.0.1:8000` |
| Model gateway | `http://127.0.0.1:8002` |
| Gateway dashboard | `http://127.0.0.1:8080`, signed in with `TIDE_GATEWAY_ADMIN_KEY` from `deploy/quickstart/.env` |

In the dashboard, add a provider and its key, then a model: the runtime's
agents reach it through the gateway. [Get started with the gateway](./gateway/get-started.md)
walks through it step by step. `docker compose down` stops everything;
the data stays in Docker volumes.

## From source

```bash
git clone https://github.com/tidert/tidert.git
cd tidert/runtime
make build
./bin/tided -config config.example.yaml run
```

`make build` puts the runtime, its workers and the `tide` CLI in `runtime/bin/`. The gateway builds on its own in `gateway/`, its dashboard in `dashboard/`.
Every value of the config can come from the environment (`${NAME}`), so the
same file serves your laptop and your servers.

## Plug in your product

- [Connect your product](https://github.com/tidert/tidert/tree/main/runtime/examples/connect-your-product):
  a small shop with its own users, its tools over MCP, an approval card and
  its own chat page, running in a few minutes.
- [Plug in your interface](/docs/api/api-your-interface): what your screens
  send and the events they show.
- [Developer API](/docs/api/api-index): an API key in one command, or your
  users' own tokens.

## Write an agent

An agent is an `app.yaml`: its model, its instructions, its tools and the
actions that need a person's approval. Start with the
[Tutorial](/docs/tutorial/), then install it with `tide install` and
talk to it with `tide chat`.

## Related

- [YAML building blocks](/docs/concepts/yaml-surface)
- [Deployment](/docs/deployment/)
