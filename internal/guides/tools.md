---
topic: tools
title: Tools of runs
description: What a workspace needs, how a run gets its tools, the Inbox questions about tools, and version changes.
---

# Tools of runs

A run sees only the tools that its workspace needs. It does not see each program of this machine. The run PATH has five parts, in this order:

1. The commands of the connections of the run.
2. The checked commands of a channel in Trebi send mode.
3. The tools that the workspace needs (a view folder that holds only these tools).
4. `trebi` and `agent-toolbed` (the Trebi binary).
5. The system folders `/usr/bin:/bin:/usr/sbin:/sbin`.

A job `env: PATH` replaces this PATH. Use it only when a person asks for it.

Trebi keeps the tools in agent-toolbed. The Trebi layer is `<toolbed home>/layers/trebi.yaml`; only the daemon writes it. The needs of a workspace are in `<workspace folder>/.agent-toolbed.yaml`. When the run folder is in a repository with its own `.agent-toolbed.yaml`, its needs join the needs of the workspace.

## Look at the tools

```bash
trebi tool ls --json
trebi tool show ffmpeg --json
trebi tool need ls --workspace reports --json
```

`state` is `ready`, `changed`, `two_copies`, `installs_on_use`, `needs_admin`, `no_source`, or `not_here`. `used_by` lists the workspaces that need the tool.

## Add a tool

```bash
trebi tool add ffmpeg --workspace reports
trebi tool need add jq --workspace reports
trebi tool need remove jq --workspace reports
trebi tool remove ffmpeg
```

`tool add` adds the tool to the Trebi layer when no layer names it, adds it to the workspace, and gets it on this machine. `tool remove` never removes the copy on this machine. It fails with `conflict` while a workspace needs the tool. `--from github:owner/repo` sets an exact source; use it only when the user asks for it.

## When a tool is missing

There are four cases:

- The workspace lists the tool and Trebi can get it with no admin rights. Trebi gets it before the run starts.
- The tool needs a system install. With Homebrew, Trebi installs it in the background and the launch waits. When the install needs admin rights, the Inbox shows the command with "Check again".
- Trebi finds no download of the tool for this machine. The launch waits with an Inbox question.
- The workspace does not list the tool. The agent calls a command, and the command is not found. Trebi asks in the Inbox ("This job needs ffmpeg"), and the run waits at the end of its turn.

A launch that waits ends with `tools_missing`. Its queue row waits with the block reason `tools_missing`. A run that waits for a question parks with the end reason `tool`. "Not now" ends it with `tool_declined`.

```bash
trebi tool ask add tas_01JB8ABC
trebi tool ask check tas_01JB8ABC
trebi tool ask dismiss tas_01JB8ABC
```

In a run, do not install a missing tool and do not look for another copy. Name the tool that you need and end your turn.

## Version changes

A tool on this machine can have another version than the other machines of the user. Each launch writes a `tools` run event, and the run chapters show one line: "himalaya 3.0.0 on this machine; the other machines use 1.2.0". The daemon checks the tools each 5 minutes (`toolbed.check_interval`) and raises one `tool_changed` item for each change.

```bash
trebi tool pin himalaya
trebi tool pin himalaya --keep
```

`pin` makes the other machines follow this machine. `pin --keep` keeps the earlier version as a second copy for jobs.

## Import and first start

```bash
trebi tool import --from runs --used-since 30d --dry-run --json
trebi tool import --from runs --yes
trebi tool sync --workspace reports
```

Import never installs. `--from runs` reads the commands of past runs and adds each tool to the workspaces whose runs used it. Other values (`claude`, `codex`, `shell`) read the session logs. At the first start, Trebi raises one `tools_found` item ("Trebi found N tools that your jobs use. Add them?"). Its body lists each tool with its version, its run count, and its workspaces. "Review" opens Settings › Tools, where the user checks the tools to add. "Add all" adds the listed tools (`select`). The strict PATH stays off until that item closes. To add some of them, run `trebi tool import --from runs --select <name> --yes`.

## Outside Trebi

```bash
trebi tool hooks --json
trebi tool hooks --on
```

`hooks --on` adds the hook entry of Claude and Codex, so their sessions outside Trebi also get the tools. Trebi never edits a shell file. For a plain shell, the user runs `agent-toolbed hook add --shell zsh`. In a run, `agent-toolbed which <command>` tells where a command comes from, and `agent-toolbed skills` gives the recipes of the library. A run cannot change the tools.

## Kill switch

`toolbed.strict_path: false` in the config gives runs the PATH of the daemon again. It is for an incident only. A restart of the daemon applies it.
