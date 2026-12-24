---
id: security-06-sandbox
title: "Security 6 - defense in depth beyond the app"
sidebar_label: "Security 6: Beyond the app"
---

TideRT's security model has two layers, both of which run
in-process and are described in full in
[Security Architecture](../language/11-security.md):

1. **`tools.capabilities`** - the gate chain that decides which
   actions an agent can call (grant / approve / deny / risk caps).
   See [tutorials 1-2](security-01-approval.md) and the full gate
   list in [Security](../language/11-security.md#how-a-tool-call-is-gated---the-gate-chain).
2. **Tool hooks** - a `gate` action on `tool_start` refuses a granted
   tool, or a shell command by its text. See
   [Tool hooks](../language/31-tool-hooks.md).

Both run as regular Go code in the same process as the agent loop.
Two more layers sit below them.

## The workspace

`runtime.workdir_mode` (see
[App Configuration](../language/02-app-config.md)) resolves and
creates the directory an agent's tools work in. The filesystem
tools stay inside it: a path outside is refused, absolute or
relative. An agent asking for a file of the daemon's own directory
gets:

```text
tool=filesystem.read: zz-probe.txt: no such file under the workspace — run glob to find the exact path first
```

A hook's tool calls run in the same workspace. `bash.run` starts
in it too, and refuses a command that names the daemon's `.tide`
directory. Without the sandbox below, though, a shell command can
still read anything the daemon's user can.

## The command sandbox (Linux)

On Linux, the daemon can run every agent command - `bash.run`,
and the git, language-server and function processes the modules
start - inside [bubblewrap](https://github.com/containers/bubblewrap)
with a seccomp filter. It is off by default. Turn it on before
starting the daemon:

```bash
export TIDE_SANDBOX=bwrap
```

`bwrap` must be installed. If the sandbox cannot start, commands
are refused instead of running without it. Inside, a command:

- sees the system's programs (`/usr`, a few files of `/etc`)
  read-only, and none of the users' directories;
- can write only to the session's workspace and a private `/tmp`,
  as uid 1000 with `HOME=/tmp/home` and a cleared environment;
- runs under resource limits (by default 2 GB per file, 4096 open
  files, no core dumps; `TIDE_SANDBOX_LIMITS` replaces them, in
  `prlimit` syntax).

With the sandbox on and network allowed only to other apps, a
probe command run by an agent printed:

```text
uid=1000
home=/tmp/home
ls: cannot access '/home': No such file or directory
touch: cannot touch '/usr/x': Read-only file system
net=no
```

Commands reach the internet unless `TIDE_SANDBOX_NETWORK_APPS`
lists the only apps that may (comma-separated, `*` for all).
`TIDE_SANDBOX_PROBE_ADDR` names an internal address, such as the
daemon's own; if a command with network access could connect to
it, commands are refused, so a missing firewall rule is caught
instead of leaving the server's internal services reachable.

For a boundary around the daemon itself, run it inside a
container or a VM as well.
