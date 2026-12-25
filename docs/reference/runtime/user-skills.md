---
id: user-skills
title: User skills
sidebar_label: User skills
description: Skills your users write themselves, known by the agent and loaded when they apply.
---

# User skills

A user skill is a short procedure one of your users wrote: how they want their
titles, their reports or their replies done. The agent knows which ones exist
and loads the one that applies, whether or not the user names it.

Skills your app ships are described in [Skills](../../language/21-skills.md).

## Turn them on

```yaml title="app.yaml"
dev:
  allow_user_skills: true
```

It is off by default. A user's skills belong to that user and to that app: no
other user sees them. A user's skill takes the place of the app's skill of the
same name, for that user only.

## How the agent uses them

1. **It knows them.** Every turn, the system prompt lists the name and the
   description of each of the user's skills, never their instructions.
2. **It loads the one it needs.** When a description covers the work to do, or
   when the user asks for the skill, the agent calls `use_skill` and gets the
   instructions.
3. **It loads it again when needed.** The list carries the date of the last
   change, so the agent sees that a skill changed during a conversation. It also
   loads the skill again when its text has left the context, after a compaction
   for example.

The description decides when a skill is used. Write when it applies, not what
it is called:

| | |
| --- | --- |
| Good | `When creating or renaming a calendar event.` |
| Weak | `My calendar rules` |

A skill is the user's wish. The prompt says it never overrides the rules of the
app; what an agent may really do stays decided by its
[permissions](../../language/11-security.md).

The list costs no database read: names and descriptions are kept in memory,
loaded when the runtime starts and updated by each change. The instructions of
a skill are read from the database the first time an agent loads that version.

## Manage them from your server

These calls act for the user named by `Runtime-User` (or for the user whose
token you send).

| Call | |
| --- | --- |
| `GET /v1/agents/{agent}/skills` | The user's skills: name, description, `updated_at`. |
| `GET /v1/agents/{agent}/skills/{name}` | One skill, with its instructions. |
| `PUT /v1/agents/{agent}/skills/{name}` | Creates the skill (`201`) or replaces it (`200`). |
| `DELETE /v1/agents/{agent}/skills/{name}` | Deletes it. |

```bash
curl -X PUT https://agents.example.com/v1/agents/my-shop-42be/skills/event-titles \
  -H "Authorization: Bearer sk_..." -H "Runtime-User: user_482" \
  -H "Content-Type: application/json" \
  -d '{"description":"When creating or renaming a calendar event.",
       "instructions":"Title: city, then venue. Never the name of a person."}'
```

| Field | |
| --- | --- |
| `name` (in the path) | 1 to 64 characters among `a-z`, `0-9` and `-`, starting with a letter or a digit. |
| `description` | Required, up to 300 characters. |
| `instructions` | Required, plain markdown. |

An agent that does not allow user skills answers `403 user_skills_disabled`.
`DELETE /v1/users/{id}` erases the user's skills with the rest.

## Let the user pick one

A message sent with `"skill": "/event-titles"` to
`/api/apps/{app_id}/sessions/{id}/messages` applies that skill to that message,
without waiting for the agent to choose it.

## In the traces

Each load is a `use_skill` call in the turn's trace, with the skill's name in
`tide.skill.name`. A user who says their skill was ignored can be answered by
looking for it in that turn.
