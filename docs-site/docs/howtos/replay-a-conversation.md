---
id: replay-a-conversation
title: Replay a conversation on a new runtime or model
sidebar_label: Replay a conversation
---

A replay sends the user messages of a past conversation again, in order, to a
new conversation. Every tool the agent calls answers from what the original
conversation recorded. Nothing real is read or written: no mail is sent, no
record changes. Use a replay to compare a new runtime version or another model
with the original, on the same work.

Replays are on by default. When no replay is running, they cost one atomic load
per tool call. Turn them off with `replay.enabled: false`
(`TIDE_REPLAY__ENABLED=false`).

## Run one

1. Export the original conversation's session events, sub-agents included, one
   JSON object per line.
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

Approvals are granted automatically, because every tool answers from the
recording. Run replays on a test organization: the model calls are real and
cost money.

## How a tool call finds its answer

| Match | When |
|---|---|
| `exact` | The original called the same tool with the same arguments. |
| `same_tool_in_order` | The arguments differ: the next unused result of the same tool answers. |
| `repeat` | Every result of the tool was used, and one of them had the same arguments: it answers again. |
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
| `POST /v1/conversations/{id}/replay` | `agents:run` | Loads a recording (session events as JSON lines). Returns `tool_calls`, `tools`, `errored`. |
| `GET /v1/conversations/{id}/replay` | `conversations:read` | Counts how the calls were answered so far. |
| `DELETE /v1/conversations/{id}/replay` | `agents:run` | Forgets the recording. Deleting the conversation does too. |

The recording is held in memory, in the runtime that serves the conversation.
`replay.max_bytes` caps its size (0 = no cap).
