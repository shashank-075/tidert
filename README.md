<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/tide-logo-dark.svg">
    <img alt="TideRT" src="docs/assets/tide-logo-light.svg" width="360">
  </picture>
</p>

<p align="center"><b>The open-source backend for AI agents: everything you'd build around LangGraph, in one runtime.</b></p>

<p align="center">The open-source alternative to OpenAI's Assistants API, with your models, on your servers.</p>

<p align="center">
  <a href="LICENSING.md"><img alt="License: Apache-2.0" src="https://img.shields.io/badge/license-Apache--2.0-4F46E5"></a>
  <img alt="Go 1.27" src="https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white">
  <img alt="Platforms: Linux, macOS, Windows" src="https://img.shields.io/badge/platform-Linux%20%7C%20macOS%20%7C%20Windows-0D1117">
  <a href="https://tidert.com/discord"><img alt="Discord" src="https://img.shields.io/badge/Discord-join%20the%20community-5865F2?logo=discord&logoColor=white"></a>
</p>

<p align="center">
  <a href="#quick-start">Quick start</a> ·
  <a href="https://tidert.dev/">Documentation</a> ·
  <a href="runtime/examples">Examples</a> ·
  <a href="runtime/ARCHITECTURE.md">Architecture</a> ·
  <a href="CONTRIBUTING.md">Contributing</a> ·
  <a href="https://tidert.com/discord">Discord</a>
</p>

<p align="center">
  <img alt="Demo: an app.yaml is installed, the agent asks to write a file, a person approves, the file is written" src="docs/assets/demo.gif" width="800">
</p>

---

Everything a team builds today around a framework like LangGraph, delivered as one Go runtime on a plain Linux VM: agents, API and live event stream, durable sessions, end users, MCP tools, human approvals, knowledge base and channels. No Kubernetes, no KVM, no license key in production. Your models, your infra.

Your product exposes its tools over MCP and its users through token exchange, straight from the sign-in it already has (Supabase, Auth0, Clerk, Keycloak or any provider that publishes its keys); its screens talk to the conversations API. Nothing to build around the engine.

## Not a new project

TideRT has been developed for more than a year and already runs a good number of agents in production, behind the commercial products of the team that writes it. We open-sourced it in December 2026, so this repository's history starts there: the earlier history stayed private. The versions are still 0.x because the public API is settling, not because the code is new.

One runtime on a 4-core machine carries **2,000 simultaneous conversations with no error**, at 3 to 7 times the throughput of LangGraph on the same agent and the same model. The benchmark is public and you can run it yourself: [runtime/bench](runtime/bench), [results](runtime/bench/results/2026-12-23-github-runner.md).

## Quick start

From nothing to a conversation with your own agent in five minutes. You need a model API key (OpenAI here; Anthropic, Ollama or any OpenAI-compatible provider work the same way).

**1. Install.** Linux and macOS:

```bash
curl -fsSL https://get.tidert.dev | bash
export PATH="$HOME/.local/bin:$PATH"
```

Windows, in PowerShell: `iex "& { $(irm https://get.tidert.dev/install.ps1) }"`. From source instead, with Go 1.27+ and `make`: `git clone https://github.com/tidert/tidert.git && cd tidert && make -C runtime build`, which puts `tided` and `tide` in `runtime/bin/`.

**2. Start the runtime** and leave it running. It listens on `127.0.0.1:8000`; check from a second terminal that the CLI reaches it.

```bash
tided -config ~/.tide/config.yaml run
```

```bash
tide status
```

Port 8000 taken? Start it with `TIDE_SERVER__PORT=8100` and point the CLI at it with `export TIDE_URL=http://127.0.0.1:8100`.

**3. Describe an agent.** Save this as `my-app/app.yaml`:

```yaml
schema_version: 1

app:
  app_id: my-app
  name: My App
  version: "0.1.0"

runtime:
  mode: conversation

agents:
  - id: main
    role: worker
    brain:
      provider: openai
      backend: openai_compat
      model: gpt-4.1
      config:
        api_key: "{{secret.OPENAI_API_KEY}}"
        base_url: https://api.openai.com/v1
    system_prompt: You are a helpful assistant. Be concise.
```

**4. Install it, give it its key, talk to it.**

```bash
tided lint my-app                         # optional: check the app before installing it
tide install ./my-app
tide secret set my-app OPENAI_API_KEY    # asks for the value; it never goes in the manifest
tide chat my-app
```

Next: give the agent tools ([a taste of an app](#a-taste-of-an-app)), connect your own product ([Connect your product](runtime/examples/connect-your-product)), or browse [`runtime/examples`](runtime/examples).

**Prefer Docker?** Runtime, gateway and dashboard in one command:

```bash
./deploy/quickstart/up.sh
```

Then open the dashboard at http://127.0.0.1:8080, add a model provider, and talk to your agents at http://127.0.0.1:8000.

## Why TideRT

**A finished backend, not a framework.** A framework gives you a loop. TideRT gives you the server, end-user auth, conversation storage, recovery after a crash, approvals, quotas, streaming and channels, together.

**Your users, as they are.** Already signing people in with Supabase, Auth0, Clerk or Keycloak? Point the runtime at your provider in a few lines of config: each user talks to your agents under their own identity, sees only their own conversations, and your tools run with their token, so rules such as Supabase row-level security still apply. No account to create, no password stored. See [Use your existing users](docs/howtos/use-your-existing-users.md).

**Agents in a manifest.** Model, roles, sub-agents, tools and the actions that need a person's approval are declared in one file, kept in Git, reviewed and deployed like the rest of your code.

**Runs anywhere.** A recent Linux with cgroups v2, SQLite or Postgres. One VM is enough; Kubernetes is possible, never required.

**Fast by design.** Runs execute in goroutines, and no turn, message or tool call queries the database on the hot path. Sensitive operations run in a `bubblewrap` sandbox: no network, unprivileged user, only the workdir writable.

**Costs per customer.** The LLM and MCP gateway tracks quotas, tokens and keys per customer, agent and session: what a SaaS vendor has to bill back.

**See every step.** The gateway's dashboard shows each conversation as a trace: every model call and tool call, its duration and cost, and the tokens each tool's result added to the context. Failures are grouped by cause, and alerts reach Telegram, Slack or a webhook.

<p align="center">
  <a href="https://tidert.dev/video/tidert-gateway.mp4"><img alt="Watch the gateway dashboard in 30 seconds: spend, traces, every model and tool call, cost per user, model and provider" src="docs/assets/gateway-demo.gif" width="800"></a>
</p>

**Prove each change on your real conversations.** Freeze past conversations into a dataset, then replay them on a new runtime version, model or prompt. Tools answer from the recording, or run for real on a test environment, where each call is marked fixed, broken or still failing. Replaying one conversation is open source; replaying a whole dataset and comparing it in the dashboard, message by message, is an [enterprise feature](LICENSING.md#what-is-in-the-enterprise-features). See [Replay a conversation](docs/howtos/replay-a-conversation.md).

**Model-neutral.** Anthropic, OpenAI, Ollama or any OpenAI-compatible provider. Standard protocols: MCP for tools.

## Plug in your product

| Step | What your product does | Runtime interface |
|---|---|---|
| 1. Describe the agent | Model, instructions, skills, allowed tools, tools that need the user's approval | App manifest |
| 2. Hand over its tools | Exposes its own tools over MCP; the runtime calls them with the user's token, under the user's rights | MCP module |
| 3. Recognise its users | Exchanges the token from its identity provider (Supabase, Auth0, Clerk…) for a runtime token scoped to its agents: [Use your existing users](docs/howtos/use-your-existing-users.md) | OAuth token exchange |
| 4. Talk to the agent | Opens a conversation, sends messages, follows the answer as it streams | `/v1/conversations`, `/v1/events` (SSE, resumable by event id) |
| 5. Ask for approval | A sensitive action waits for the user's decision in the product's UI | `/v1/conversations/{id}/approvals` |
| 6. Go further | WhatsApp, Telegram or voice, knowledge base | Channels, knowledge |

Run the whole path on your machine with [Connect your product](runtime/examples/connect-your-product): a shop with its own users, its tools over MCP, an approval card and its own chat page. To start without an identity provider, `tided key create --agent <app_id>` gives an API key in one command.

## A taste of an app

```yaml
schema_version: 1

app:
  app_id: assistant
  name: Assistant
  version: "1.0.0"

runtime:
  mode: conversation

tools:
  modules:
    filesystem: {}
    bash: {}
    http: {}
  capabilities:
    approve:
      - module: bash

agents:
  - id: main
    role: worker
    brain:
      provider: openai
      backend: openai_compat
      model: gpt-4.1
      temperature: 0.3
      config:
        api_key: "{{secret.OPENAI_API_KEY}}"
        base_url: https://api.openai.com/v1
    system_prompt: |
      You are a helpful assistant with filesystem, shell, and HTTP tools.
```

Install it with `tide install`, set its key with `tide secret set`, and talk to it. It reads and searches files and calls web addresses on its own; writing, editing or deleting a file, a download and an upload wait for your approval, and so does each shell command, which without the `approve` line would be refused as a high-risk tool. Extend with modules, skills, cron, RAG, channels, and more as you grow.

## Configuration

Copy `runtime/config.example.yaml` to `runtime/config.yaml`, then tune ports, database, and workers.

Environment overrides use the `TIDE_` prefix and `__` for nesting:

```bash
TIDE_SERVER__PORT=9000
TIDE_DATABASE__URL=postgres://user:pass@localhost/tide
```

## The CLI

`tide` is the terminal client: it installs apps, manages their secrets and chats with them over the daemon's HTTP API. It lives in [`clients/cli`](clients/cli), its own Go module; `make build` in `runtime/` does not build it.

> `runtime/bin/tide` is a different binary with the same name: the app developer tool (`lint`, `compile`, `inspect`).

```bash
cd clients/cli && go build -o bin/tide ./cmd/tide
export PATH="$PWD/bin:$PATH"     # add to ~/.zshrc or ~/.bashrc to keep it
```

| Command | What it does |
|---|---|
| `tide status`, `tide doctor` | Is the daemon reachable; are the prerequisites there |
| `tide install <path>` | Install an app from its folder (or one `app.yaml`), or upgrade it after raising its `version` |
| `tide secret set <app> <KEY>` | Store a secret, read in the manifest as `{{secret.KEY}}` |
| `tide chat <app>` | Chat with an app in the terminal |
| `tide list`, `app-info`, `app-reload`, `sessions` | Inspect apps and their sessions |
| `tide enable`, `disable`, `uninstall [--purge]` | Manage an app's lifecycle |

**Signing in.** A local daemon starts with authentication off (`auth.enabled: false`): no login is needed, and any caller may install from a path on the daemon's machine. When the daemon has authentication on, give the CLI a token from your identity provider first (`tide login --token …`, or `TIDE_TOKEN`); installing from a path is then reserved to administrators. The CLI finds the daemon on its own; set `TIDE_URL` to point it at another one.

## How the repository is laid out

Four parts, each with its own build and tests:

| Directory | What it is | Go module |
|---|---|---|
| [`runtime/`](runtime) | The agent runtime: the daemon `tided`, its workers, the app language, the built-in modules and the SDK (`runtime/pkg`). How it works inside: [runtime/ARCHITECTURE.md](runtime/ARCHITECTURE.md) | `github.com/tidert/tidert/runtime` |
| [`harness/`](harness) | The default agent loop, which the daemon runs behind a public contract (`runtime/pkg/harness`) | `github.com/tidert/tidert/harness` |
| [`gateway/`](gateway) | The model gateway: providers, keys, quotas, usage and costs | `github.com/tidert/tidert/gateway` |
| [`dashboard/`](dashboard) | The gateway's web dashboard | (TypeScript) |

Around them: [`clients/`](clients) (the CLI), [`deploy/`](deploy) (the quickstart that starts all three), [`docs/`](docs) (the documentation pages) and [`docs-web/`](docs-web) (the site at tidert.dev). The runtime and the gateway import nothing from each other: they talk over HTTP.

## What ships in the runtime

- **tided**: the daemon that owns apps, sessions, and the HTTP / realtime surface
- **Workers**: LLM, embeddings, and general workers as separate processes next to the daemon
- **CLI**: operate the runtime from the terminal
- **Modules**: filesystem, shell, HTTP, MCP, memory, RAG, cron, workspace, and more
- **Middleware**: secrets masking, retries, and a composable request pipeline
- **SDK (`runtime/pkg/`)**: write your own modules and middleware in Go

## Deploy

TideRT is a multi-process system. The daemon resolves workers beside its own binary, so keep the bundle together.

```bash
make -C runtime dist               # Linux / macOS / CI  -> runtime/dist/tide-<version>/
```

```powershell
pwsh runtime/scripts/package.ps1   # Windows amd64 bundle (+ zip)
```

Install as a service: `deploy/systemd/tided.service` and
`deploy/systemd/tide.env.example` are a starting point for Linux; or, from an
elevated shell:

```bash
tided -config /etc/tide/config.yaml install
tided start
tided status
tided stop
tided uninstall

tided run    # foreground (dev)
```

## Support and services

Everything needed to run TideRT in production is open source, with no limit on users, agents or traffic. The team that writes it offers support with a service commitment, assisted deployment, training, security and compliance audits, and custom development contributed back to this repository. Certified partner programme for integrators and sovereign clouds.

## Community

- [Discord](https://tidert.com/discord): questions, help with a setup, what you build, and talk with the maintainers and other contributors.
- [GitHub Discussions](https://github.com/tidert/tidert/discussions): ideas and longer questions.
- [CONTRIBUTING.md](CONTRIBUTING.md): how to build, test and propose a change.
- [GOVERNANCE.md](GOVERNANCE.md): areas, roles, how decisions are made. [MAINTAINERS.md](MAINTAINERS.md) lists who holds them.
- [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md) applies everywhere in the project.
- Vulnerabilities are reported privately: [SECURITY.md](SECURITY.md).

## License

TideRT is open source: free to use, embed, modify and host, commercial use included. The enterprise features are kept apart, and everything else works without them.

| Part | Licence |
|---|---|
| Runtime (`runtime/`), harness (`harness/`), gateway (`gateway/`), dashboard (`dashboard/`), SDK (`runtime/pkg/`), CLI and clients (`clients/`), examples (`runtime/examples/`) | [Apache-2.0](LICENSE) |
| Enterprise features (`ee/` directories, `*.ee.*` files) | [TideRT Enterprise License](LICENSE_EE.md): free in development, a subscription in production |

[LICENSING.md](LICENSING.md) answers the usual questions, [TRADEMARKS.md](TRADEMARKS.md) says how the name may be used, and [NOTICE](NOTICE) lists third-party components.
