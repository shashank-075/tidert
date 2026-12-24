---
id: replay-a-conversation
title: Replay a conversation on a new runtime or model
sidebar_label: Replay a conversation
---

A replay sends the user messages of a past conversation again, in order, to a
new conversation, to compare a new runtime version, model or prompt with the
original on the same work. It runs in one of two modes:

- **Live** (the default): the tools run for real, and each call is set beside
  the call the original made. A tool that failed in the original shows whether
  it is fixed. Run live replays only on a runtime whose tools reach test
  systems, such as staging: the runtime refuses them unless `replay.live` is
  on (`TIDE_REPLAY__LIVE=true`).
- **Recorded**: every tool answers from what the original recorded, so
  nothing real is read or written. Use it where the data the conversation
  needs does not exist, or for a quick check.

In both modes, the tools that wait on the person (asking them a question, a
connection or a secret, a file, a reply on their channel) and the tools of
their device answer from the recording, since nobody is there.

Replays are on by default; live replays are off. When no replay is running,
replays cost one atomic load per tool call. Turn them off with
`replay.enabled: false` (`TIDE_REPLAY__ENABLED=false`).

## Run one

1. Export the original conversation's recording: its session events,
   sub-agents included, one JSON object per line.

   ```bash
   curl -s "https://runtime.example.com/v1/conversations/$CONVERSATION/export?format=events" \
     -H "Authorization: Bearer $KEY" -H "Runtime-User: $USER" > original.jsonl
   ```

   A caller exports only a conversation it may read. On the runtime's own
   machine the same events are in `events.jsonl` under `sessions.root`, one
   folder per conversation and per sub-agent.
2. Look at the plan. Nothing is sent without `-yes`:

   ```bash
   tided replay -events original.jsonl -runtime https://runtime.example.com \
     -model openai/gpt-6-luna -price-in 0.25 -price-out 2
   ```

   It prints the number of user messages and recorded tool results, the
   original's token count, and a cost estimate.
3. Run it with a token that has the `agents:run` scope:

   ```bash
   TIDE_REPLAY_TOKEN=… tided replay -events original.jsonl \
     -runtime https://runtime.example.com -model openai/gpt-6-luna -yes
   ```

`-agent` replays with another agent than the original's.
Approvals are granted automatically. Run replays on a test organization: the
model calls are real and cost money, and in live mode so are the tool calls.
Pass `-mode recorded` for a recorded replay.

A live replay ends with each tool call against the original's:

```
tool calls against the original: both_completed 3, fixed 1, not_called 1
  fixed          mcp_crm.gmail_create_draft: failed with "Write this mail in English", now completed
  not called     mcp_crm.find_deal {"venue":"Blitz"} (the original called it)
```

| Verdict | Meaning |
|---|---|
| `fixed` | The original call failed; this one completed. |
| `broke` | The original call completed; this one failed. |
| `still_failing` | Both failed. |
| `both_completed` | Both completed. |
| `new_call` | The original made no such call. |
| `not_called` | The original made this call; the replay did not. |

A call stands for the original's call of the same tool with the same
arguments, else for the next one of the same tool (`same_args` says which).

`-events` also takes a dataset case in the `tide.case.v1` format, as the
gateway freezes it (see below): any agent framework whose model calls go
through the gateway can be replayed on TideRT this way.

## Take the original up at a later message

To replay one day of a long conversation, start at one of its messages:

```bash
tided replay -events events.jsonl -from 153 -turns 33 -runtime … -token …
```

The new conversation first receives the original's history before message
153, as it stood then: its messages, tool results and compaction summaries,
renumbered so every reference stays right. Then messages 153 to 185 are sent
again. The history keeps the conversation's own title, model and workdir;
files the original wrote to its workdir are not copied. This needs the
runtime's own recording (session events), not a case the gateway froze.

The route behind it, `POST /v1/conversations/{id}/replay/history?before=N`,
takes the original's events (one JSON object per line) on a conversation
that has no message yet, on a runtime with replays on.

## Replay a whole dataset

:::note Enterprise feature
Replaying a whole dataset (the Replays page, `tided eval` and `tided eval-runner`) is an enterprise feature: free to read and try in development, a TideRT Enterprise subscription in production. Replaying one conversation is open source. See [Licensing](https://github.com/tidert/tidert/blob/main/LICENSING.md).
:::

The gateway keeps datasets of past conversations (the dashboard's Datasets
page). `tided eval` replays every case of one:

```bash
TIDE_REPLAY_GATEWAY=https://gateway.example.com TIDE_REPLAY_GATEWAY_KEY=… \
  tided eval -dataset 7 -runtime https://runtime.example.com \
  -model openai/gpt-6-luna -price-in 0.25 -price-out 2
```

Without `-yes` it prints the plan: each case, where its recording comes from
(the runtime's own recording when one was uploaded, else the turns the
gateway froze), and its estimated cost, from the original's tokens at the
given prices or else from what the original cost. With `-mode recorded`, a
case whose original made no tool call is skipped: with nothing recorded, its
tools would reach real systems. A live run ends with every case's tool calls
against the originals', counted by verdict.

With `-yes` and a runtime token, it replays the cases oldest first. Each
replay joins the experiment `dataset-ID` (or `-experiment`) as the variant
`-variant` (default: the model), linked to its original, so the Experiments
page compares them case by case. `-budget USD` stops the run before a case
that would take the spend past the budget. The spend is what the gateway
measured for the replays, or the estimate of the replays already run when
that is higher, since the gateway records its costs a few seconds late. If
the spend cannot be read, the run stops.

## Run replays from the dashboard

Started from the dashboard, a replay waits for a runner: `tided eval-runner`,
next to the runtime the replays should run on (for example a staging
runtime). It asks the gateway for a queued run every `-poll` (10 seconds),
replays its cases as `tided eval` does, and reports each conversation and its
tool call comparison back.

```bash
TIDE_EVAL_GATEWAY=https://gateway.example.com \
TIDE_EVAL_GATEWAY_KEY=…   # an API key with the evals:run scope
TIDE_EVAL_TOKEN=…         # a runtime token with agents:run
TIDE_EVAL_RUNTIME=http://127.0.0.1:8000 \
  tided eval-runner -agent assistant
```

When the replayed user's tools need their own short-lived credentials (an
application that hands the runtime each user's token, as for an automation),
the application serves them instead of a fixed token:

```bash
tided eval-runner -credentials-url https://app.example.com/api/replay/credentials?org=… \
  -credentials-key … -agent assistant
```

The runner POSTs `{"agent": "assistant"}` with the key as bearer; the
application gives the runtime the user's fresh credentials and answers
`{"token": "<runtime token>", "expires_in": 240}`. The runner asks again
before each message and every three quarters of `expires_in`, so a long turn
keeps valid credentials.

Before each message it reads the run's spend from the gateway and stops when
the budget is reached, when someone pressed Stop, or when the spend cannot be
read. A stopped case keeps the messages it replayed. `-once` plays the next
queued run, if any, and exits. Only a runtime with `replay.live` takes a run
whose tools run for real; on any other, its cases fail with `live_replay_off`.

## How a recorded replay answers a tool call

| Match | When |
|---|---|
| `exact` | The original called the same tool with the same arguments. |
| `repeat` | Every result of the tool was used, and one of them had the same arguments: it answers again. |
| `diverged` | The original called the tool with other arguments: the call fails with "not available during a replay" and names the original's arguments, rather than answer with another call's result. |
| `not_recorded` | Nothing above: the call fails with "not available during a replay" and says why. |

A result that failed in the original fails again with the same error. The
runtime's own tools (memory, sub-agents, tool search) run normally. Each tool
span in the trace carries `tide.tool.replay` with its match, and the turn
carries `tide.turn.replay`.

## Compare in the gateway

Pass `-experiment NAME -gateway URL -gateway-key KEY` to add the replay to a
gateway experiment as a variant (the model name, or `-variant`), linked to the
original conversation. The experiment then compares cost, latency, tool calls
and errors of the two.

## API

| Route | Scope | Does |
|---|---|---|
| `POST /v1/conversations/{id}/replay?mode=live\|recorded` | `agents:run` | Loads a recording (session events as JSON lines). Returns `mode`, `tool_calls`, `tools`, `errored`. `live` answers 403 `live_replay_off` unless `replay.live` is on; it accepts a recording without tool results. Default: `recorded`. |
| `GET /v1/conversations/{id}/replay` | `conversations:read` | Returns `mode`, how the calls were answered (`matches`), and for a live replay each call beside the original's (`calls`) with the count of each verdict (`verdicts`). |
| `DELETE /v1/conversations/{id}/replay` | `agents:run` | Forgets the recording. Deleting the conversation does too. |

The recording is held in memory, in the runtime that serves the conversation.
`replay.max_bytes` caps its size (0 = no cap).
