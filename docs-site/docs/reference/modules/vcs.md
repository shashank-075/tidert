---
id: vcs
title: vcs Module
sidebar_label: vcs
description: "Git and GitHub on the session's workspace: branch, commit, push, pull request."
---

# vcs

Source control on the session's workspace, with the user's connected GitHub
account for everything remote. The agent never handles a token.

## Requirements

- The user's GitHub account is connected to the runtime. The runtime's
  GitHub OAuth app is set with `TIDE_GITHUB_CLIENT_ID` and
  `TIDE_GITHUB_CLIENT_SECRET`.
- `git` is installed where the runtime runs.

`git_status` reports what is missing (`github_connected`, `repo_linked`,
`remote_ready`) before the agent asks the user for anything.

## Enable

```yaml
tools:
  modules:
    vcs: {}
  capabilities:
    grant:
      - module: vcs
```

## Actions

| Action | Risk | Parameters | What it does |
|---|---|---|---|
| `git_status` | low | none | GitHub connected, repository linked, remote ready, branch, uncommitted changes. |
| `link_repo` | medium | `repo` (required), `create`, `private` | Bind the workspace to an existing repository (`owner/name` or `name`), or create one. |
| `create_branch` | low | `name` (required) | Create or switch to a branch, keeping the changes. |
| `commit_push` | medium | `message` (required) | Stage everything, commit, push the current branch. Returns the commit SHA. |
| `open_pr` | medium | `title` (required), `body`, `base` | Open a pull request from the current branch. Returns its URL. |
| `git` | medium | `args` (list of strings, required) | Any git command, as argv. `-C`, `--git-dir` and `--work-tree` are refused, and so is the runtime's own `.tide/` folder. |
