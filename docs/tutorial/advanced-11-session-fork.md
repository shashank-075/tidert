---
id: advanced-11-fork
title: "Advanced 11 - Session forking"
sidebar_label: "Advanced 11: Session fork"
---

A TideRT session is a **stateful conversation thread**: turn
history, memory, working facts, workspace contents. Most apps
have one session per user per app. Some apps need to **branch
the conversation** - what would happen if the agent had
answered differently? what if the user picked option B instead
of A? what does the next 5 turns look like from this point
forward?

**Session forking** is the primitive. The daemon clones an
existing session at its current state, gives you a new
session_id, and lets you continue both branches independently.
The fork inherits the parent's full message history, memory
state, and workspace; new turns on either side don't affect
the other.

## When you'd use it

- **A/B testing prompts**. Fork after the system prompt loads,
  send the same user message to both branches with different
  follow-ups, compare outputs.
- **What-if exploration**. The user is about to make a decision
  ("delete this folder?"). Fork, run the destructive action on
  the fork, show the user the outcome, then either commit
  (delete on the original too) or discard (drop the fork).
- **Time-travel debugging**. Fork from a session that produced
  a buggy answer; replay with different tool params or a
  different model to find what would have worked.
- **Parallel exploration**. Fork into 5 branches, each
  exploring a different sub-question, merge the conclusions.
- **Per-user customisation of a shared template**. Fork a
  "demo" session into per-user copies; everyone starts with
  the same context but evolves independently.

## How to fork

Call the fork endpoint on an existing session. With the
developer API:

```bash
curl -X POST https://your-runtime/v1/conversations/$CONVERSATION/fork \
  -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" \
  -d '{"title": "Try option B"}'
```

Add `"before_seq": 24` to fork from an earlier point: the fork
keeps the events before that `seq` (a message's `seq`) and drops
the rest. On a local runtime the same call is
`POST /api/apps/{app_id}/sessions/{session_id}/fork`, with
`?before_seq=24` in the query.

You get a new session that starts with a copy of the parent's
history up to that point. From then on parent and fork evolve
independently.

## Live transcript

Sample transcript. The setup uses
`memory-bot` from [tutorial 2](02-conversation-with-memory.md):
an agent with the memory module, configured to remember facts
the user shares.

### Step 1 - plant a fact in the original session

```text
> My favorite color is purple. Just acknowledge with one word.

Noted.
```

The agent quietly called `Remember(content="User's favorite
color is purple")` before replying.

### Step 2 - fork

The fork call answers with the new `session_id`, its title
(`Fork of …`), `events_copied`, and `message_count`: the user
and assistant messages copied, here 2.

### Step 3 - the fork remembers

```text
[forked session]
> What's my favorite color?

Purple.
```

The fork inherited the memory facts from the parent. The agent
either had the colour fact still in working context (likely,
since the parent only had one turn) or recalled it via memory.
Either path produced the right answer.

### Step 4 - the original is unchanged

```text
[original session]
> What's my favorite color?

Purple.
```

The original session also answers correctly - it never
"shared" anything with the fork; it just kept its own state
intact while the fork went off independently.

If the original had received a different message between
steps 2 and 4 (say "actually I changed my mind, my favorite
is green"), the original would now answer "Green" and the
fork would still answer "Purple". The two branches diverge
the moment the fork happens.

## What gets forked

The fork copies the parent's event log, up to `before_seq` when
it is given. Everything the session keeps as events comes with
it:

- Message history and tool calls
- Memory state (goal, todos, facts)
- Token / cost counters, carried over from the copied history - a
  fork starts showing the same running total its parent had at
  the fork point, not zero

The workspace depends on the app's workdir. With
`workdir_mode: auto`, where each session has its own folder,
the fork gets a new folder with a copy of the parent's files.
With a fixed workdir, parent and fork share the same folder:
a file one of them writes, the other sees.

Per-app state is not session state and is never copied: the
knowledge base, the shared queue, channel subscriptions. Parent
and fork both use the one copy, so a change made from either
side is seen by both.

## Compose with other primitives

Forks pair well with several other primitives.

**With the dev CLI**, fork a saved session for replay-style
experimentation: `tide chat <app> -s <fork_id>` picks up the
conversation from the fork point.

## Persistence

Forks are stored like any other session. They show up in `GET /api/apps/{app_id}/sessions` for the
same app and the same user, like any other session. There's no
automatic expiry or cleanup of old forks - they stick around until
explicitly removed.

For test scaffolding or manual cleanup,
`DELETE /api/apps/{app_id}/sessions/{session_id}` removes a fork
(or any session) cleanly, including its event log.

## Going further

- The full session API surface (create, send, fork, compact,
  abort, delete):
  [API integration](../language/14-api-integration.md).
- The companion **compact** call (`POST /v1/conversations/{id}/compact`) that runs context
  compaction on a session without forking - useful when a
  long thread needs to shrink in place:
  [Context management](../language/06-context-management.md).
- The persistent event log a fork inherits from its parent:
  [Security 7 - Audit log](security-07-audit.md).
