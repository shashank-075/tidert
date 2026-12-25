# Architecture

This page is the map of the code: what each part does, where it lives, and the path a message takes from the API to a tool and back. Read it before your first change.

## The processes

TideRT runs as a daemon and a few worker processes it starts and supervises itself. You start the daemon; it starts the rest.

| Binary | Source | Role |
|---|---|---|
| `tided` | `cmd/tided` | The daemon: HTTP API, sessions, apps, approvals, streaming, and the harness it runs |
| `tide-worker-llm` | `cmd/tide-worker-llm` | Calls the model providers, over a local socket from the daemon |
| `tide-worker` | `cmd/tide-worker` | Runs tool modules out of the daemon process (configured in `workers.pools`) |
| `tide-worker-embeddings`, `-tokenizer`, `tide-voice`, `tide-background` | `cmd/...` | Embeddings and reranking, token counting, voice, background jobs and channels |
| `tide` | `cmd/tide`, `clients/cli` | The command-line client |

Workers are found next to the daemon's own binary, so a release is one folder. The gateway (`gateway/`) is a separate Go module: an LLM and MCP gateway that holds provider keys and tracks quotas and costs per customer.

## Layers and modules

The code under `internal/` is split in layers. Each one may import only the layers below it; `internal/archtest` fails on a new import that breaks the rule, and `known_violations.txt` lists the old ones, a list that may only shrink.

| Layer | Directory | Holds | May not import |
|---|---|---|---|
| Domain | `internal/domain` | App, agent, tool and module types, the ports | any other layer |
| Platform | `internal/platform` | Config, version, logging, safe HTTP, path and string helpers | any other layer |
| Application | `internal/application` | App manager and compiler, sessions, policy, hooks, background jobs | infrastructure, transport |
| Infrastructure | `internal/infrastructure` | Models, persistence, tool modules, workers, MCP, search | transport |
| Transport | `internal/transport` | HTTP API, realtime, service auth | |

The agent loop is a harness behind the public contract `pkg/harness` (`Factory`, `Host`, `Harness`). The default one lives outside the runtime, in the Go module `github.com/tidert/tidert/harness` at the root of the repository; the core module does not require it, and the archtest fails if the core imports it. A harness reaches the runtime only through `pkg/harness`: the packages under it re-export the part of the runtime a harness may use, the ones under `pkg/harness/harnesstest` what its tests may use. `pkg/harness/surface.txt` lists that surface; `go generate ./pkg/harness` rewrites the facades from it. Go's `internal` rule keeps the harness from reaching past it. The daemon, `cmd/tided`, is a third module that joins the two: it hands `hostwire.Build` to `server.Build` as the harness factory. To try another harness, give the daemon another factory.

## The path of a message

```
POST /v1/conversations/{id}/messages            internal/transport/server/apiv1_conversations.go
  └─ session message handler                    internal/transport/server/api_sessions.go  (postMessage)
       └─ session runner wakes a turn           runtime.TurnInput
            └─ Engine.Run                       ../harness/internal/runtime/engine.go
                 ├─ app definition (compiled)   internal/application/appmgr → internal/application/compiler
                 ├─ session state, event log    internal/application/sessionstore
                 ├─ model call                  internal/infrastructure/llm → tide-worker-llm
                 ├─ tool call                   ../harness/internal/runtime/tooldispatcher.go
                 │    ├─ policy and approval    ../harness/internal/runtime/policyeval.go, approval_card.go
                 │    └─ module.Invoke          pkg/module (in process, or a worker via internal/infrastructure/module/proxy)
                 └─ events published            → GET /v1/events, /v1/conversations/{id}/events (SSE)
```

1. **The API.** `/v1/*` is the public API (`internal/transport/server/apiv1_*.go`). Applications in production depend on it: a change only adds, never removes or renames ([Never break /v1](../CONTRIBUTING.md#never-break-v1)). It checks the caller's token and scopes (`apiv1_scopes.go`), then hands the message to the session handlers that the dashboard and the CLI also use.
2. **The turn.** The engine loads the compiled app, the session state and the agent, then loops: call the model, run the tools it asks for, feed the results back, until the agent answers or stops.
3. **Tools.** Every tool call goes through one dispatcher: policy, approvals, constraints, middleware, then the module. A tool declared with an approval pauses the turn; the turn resumes when the user decides (`POST /v1/conversations/{id}/approvals/{id}`).
4. **Events.** Everything the turn does is written to the session's event log and published. Clients follow it over SSE and resume after a reconnection from the last event id they saw.

## The hot-path rule

A turn, a message or a tool call never queries the database. Everything a turn reads comes from memory, kept fresh by table versions; the database is written in the background. Tests named `TestHotPath_` in `../harness/integration` fail as soon as a query appears on that path. CI runs them on SQLite and Postgres. Keep this rule when you touch the engine or the API.

## Apps and manifests

An app is a YAML manifest (`schema_version: 1`): agents, their model, the modules and tools they may use, approvals, context, channels. See `examples/` and `docs/language/`.

- `internal/application/compiler`: parses, validates and compiles a manifest into the definition the engine runs. Diagnostics point at the line in the YAML.
- `internal/application/appmgr`: installs, upgrades and lists apps. `internal/application/appmgr/builtins` holds the apps that ship with the runtime (chat, Studio builder…).

## Modules

A module is a set of tools the agents can call: `filesystem`, `bash`, `http`, `mcp`, `rag`, `web`, `browser`, `scheduler` and more, in `internal/infrastructure/modules/`.

- A module embeds `module.Base` from `pkg/module` (the SDK, Apache-2.0), registers its tools in its constructor and itself in an `init()` function.
- The daemon includes a module through a blank import in `cmd/tided/main.go`; a module that may run in a worker is also imported in `cmd/tide-worker/main.go`.
- An app enables it under `tools.modules` and grants its tools under `tools.capabilities.grant`.

To write one, follow [Write a module](../docs/howtos/write-a-module.md). For tools that live in your own product, you do not need a module: expose them over MCP and use the `mcp` module.

## Where things live

| Area | Directories |
|---|---|
| HTTP API, auth, token exchange | `internal/transport/server` (`apiv1_*`, `token_exchange.go`, `host_user.go`) |
| Realtime transport | `internal/transport/realtime` |
| Harness contract | `pkg/harness` (`Host`, `Harness`, `Factory`) |
| Agent loop (default harness) | `../harness/internal/runtime` (`engine.go`, `tooldispatcher.go`, `subagent.go`, `streaming.go`), assembled by `../harness/hostwire` |
| Sessions and event log | `internal/application/sessionstore`, `internal/infrastructure/persistence` |
| Context building, compaction | `../harness/internal/runtime/context`, `internal/application/contextcompact` |
| Models | `internal/infrastructure/llm` (providers in `internal/infrastructure/llm/bifrost`, tool-call parsing in `internal/infrastructure/llm/toolcall`) |
| Manifests | `internal/application/compiler`, `internal/application/appmgr` |
| Modules and SDK | `internal/infrastructure/modules`, `pkg/module`, `pkg/middleware` |
| Workers | `internal/infrastructure/worker` (process supervision), `internal/infrastructure/module/worker`, `internal/infrastructure/module/proxy` |
| MCP | `internal/infrastructure/modules/mcp`, `internal/infrastructure/mcphub`, `internal/infrastructure/mcpservers` |
| Knowledge base, search | `internal/application/kb`, `internal/infrastructure/indexer`, `internal/infrastructure/embeddings`, `internal/infrastructure/csearch` |
| Sandbox | `internal/infrastructure/modules/bash/sandbox.go` (`bwrap`), `internal/infrastructure/cgjail` (cgroups v2 limits) |
| Background jobs, channels | `internal/application/background`, `cmd/tide-background` |
| Config | `internal/platform/config`, `config.example.yaml` |
| Clients | `clients/cli`, `dashboard/` |
| Docs | `docs/` (the pages), `docs-web/` (the site) |

## Running the tests

The full suite is large. While you work, run the package you change:

```bash
go test ./internal/infrastructure/modules/http/...
go test -C harness -short ./internal/runtime/...
```

Before a pull request, run `go vet ./...` and the packages your change touches. CI runs `go test -short ./...` in each of the three modules (`.`, `harness`, `cmd/tided`) and the hot-path tests on SQLite and Postgres.
