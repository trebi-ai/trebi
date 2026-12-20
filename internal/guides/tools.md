---
topic: tools
title: Tools of runs
description: What a workspace needs, how a run gets its tools, the Inbox questions about tools, version changes, and the global instructions of each harness.
---

# Tools of runs

A run gets the programs of this machine first, then the tools that its workspace needs. This is append mode, the default. The run PATH has six parts, in this order:

1. The commands of the connections of the run.
2. The checked commands of a channel in Trebi send mode.
3. The PATH of the daemon. The copies of the user come first.
4. `trebi` and `toolbed` (the Trebi binary).
5. The tools that the workspace needs (a view folder that holds only these tools), when the workspace has needs.
6. `<toolbed home>/bin`. A tool that is not on this machine installs at its first call.

Strict mode (`toolbed.strict_path: true`) gives a run only the tools that its workspace needs. Its PATH has parts 1 and 2, then the view folder, `trebi` and `toolbed`, and the system folders `/usr/bin:/bin:/usr/sbin:/sbin`. A restart of the daemon applies the setting. In both modes, Trebi starts the harness program (for example `codex`) by its full path, so a strict run can start the copy of the user.

A job `env: PATH` replaces this PATH. Use it only when a person asks for it.

Trebi keeps the tools in toolbed. The Trebi layer is `<toolbed home>/layers/trebi.yaml`; only the daemon writes it. The needs of a workspace are in `<workspace folder>/.toolbed.yaml`. When the run folder is in a repository with its own `.toolbed.yaml`, its needs join the needs of the workspace.

An agent can carry its own set in `agents/<name>/toolbed.yaml` (or in the `toolbed.yaml` of its linked template). Its runs get the commands, skills, and MCP servers of that set. Use `trebi agent tool ls|add|rm <agent> [name] [--from source] --workspace <ws>`; add and remove change only the agent file.

## Look at the tools

```bash
trebi tool ls --json
trebi tool show ffmpeg --json
trebi tool need ls --workspace reports --json
```

`state` is `ready`, `changed`, `two_copies`, `installs_on_use`, `needs_admin`, `no_source`, or `not_here`. `used_by` lists the workspaces that need the tool.

Each tool also shows its parts: `skills` (each with `name`, `apps`, `state`, `source?`), `mcp` (`kind`, `apps`, `state`, `file?`), and `login` (`kind`, `state`, `expires_at?`, `place?`). `state` is `placed`, `yours_wins`, `changed`, `add_by_hand`, or `not_placed`; a login `state` is `logged_in`, `needs_login`, `expired`, or `unknown`; `place` is `tool` or `trebi`. `trebi tool ls` shows the Skill, MCP, and Login columns.

## Log in and token values

```bash
trebi tool login himalaya
trebi tool logout himalaya
trebi tool env set slack-cli SLACK_TOKEN --value-file ./token.txt
trebi tool env remove slack-cli SLACK_TOKEN
```

`tool login` starts the login and prints the address to open when the login goes through the browser. An OAuth server returns `{url, flow?, done}`; a tool whose program has a connector starts the connector login. A tool with its own `login:` command and no connector returns `conflict`: the user runs `toolbed login <name>` in a terminal. A token tool asks for the value with `tool env set`. The value never comes back in any reply. `tool logout` ends the login in the store or through the connector. The assistant uses `tool.login`, `tool.logout`, `tool.env_set` (with `value_file` through the local bridge), and `tool.env_remove`; over `/mcp` a raw `value` is refused.

## Add a tool

```bash
trebi tool add ffmpeg --workspace reports
trebi tool need add jq --workspace reports
trebi tool need remove jq --workspace reports
trebi tool remove ffmpeg
```

`tool add` adds the tool to the Trebi layer when no layer names it, adds it to the workspace, and gets it on this machine. `tool remove` never removes the copy on this machine. It fails with `conflict` while a workspace needs the tool. `--from github:owner/repo` sets an exact source; use it only when the user asks for it.

## When a tool is missing

In append mode, a missing tool never stops a launch. A tool that the workspace needs and that is not on this machine installs at its first call, from `<toolbed home>/bin`. A command that no tool has fails in the run as in a shell.

In strict mode, there are four cases:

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

In a strict run, do not install a missing tool and do not look for another copy. Name the tool that you need and end your turn.

## Version changes

A tool on this machine can have another version than the other machines of the user. Each launch writes a `tools` run event, and the run chapters show one line: "himalaya 3.0.0 on this machine; the other machines use 1.2.0". The daemon checks the tools each 5 minutes (`toolbed.check_interval`) and raises one `tool_changed` item for each change.

```bash
trebi tool pin himalaya
trebi tool pin himalaya --keep
```

`pin` makes the other machines follow this machine. `pin --keep` keeps the earlier version as a second copy for jobs.

## Import and the tools that only this machine has

```bash
trebi tool used --since 30d
trebi tool import --from runs --used-since 30d --dry-run --json
trebi tool import --from runs --yes
trebi tool sync --workspace reports
```

Each run stores the tools that it used. `trebi tool used [-w workspace] [--since 30d]` lists the tools that runs used and that no tool list of Trebi or of a workspace has. The column "Add to" gives the target: the one workspace that used the tool, Trebi when more workspaces use it, or none when no source is known.

Import never installs. `--from runs` reads the same view and adds each tool to its target. Other values (`claude`, `codex`, `shell`) read the session logs. To add some of the tools, run `trebi tool import --from runs --select <name> --yes`.

## Outside Trebi

```bash
trebi tool hooks --json
trebi tool hooks --on
```

`hooks --on` adds the hook entry of Claude and Codex, so their sessions outside Trebi also get the tools. Trebi never edits a shell file. For a plain shell, the user runs `toolbed hook add --shell zsh`. In a run, `toolbed which <command>` tells where a command comes from, and `toolbed skills` gives the recipes of the library. A strict run cannot change the tools.

## Global instructions of each harness

Claude, Codex, and the other harnesses read a global instruction file, for example `~/.claude/CLAUDE.md` and `~/.codex/AGENTS.md`. Trebi can keep one copy of that text and link the file of each harness to it. Then each harness reads the same rules.

```bash
trebi tool instructions --json
trebi tool instructions diff codex
trebi tool instructions import claude --dry-run
trebi tool instructions import claude --yes
trebi tool instructions set own --harness claude --harness codex
trebi tool instructions set --off
trebi tool instructions scan . --fix
```

`instructions` shows the source, the one copy, and the state of the file of each harness: `linked`, `missing`, `same`, `differs`, or `unsupported`. `diff` shows the text change of each file with other text than the one copy. `import <harness>` adopts the file of that harness as the one copy and links the file of each target harness to it. A file with other text stays. `set <source>` sets the source (`own`, `local:<path>`, or `github:<owner>/<repo>[/<path>][@<ref>]`) and the harnesses that link to it. `set --off` removes the entry, and each link becomes a plain file again. `scan [root]` lists each `CLAUDE.md` and `GEMINI.md` below the folder; with no root, it scans the current folder. `scan --fix` replaces each file with other text than the `AGENTS.md` next to it by the one line `@AGENTS.md`, with a backup.

`import` and `scan --fix` change files. Run them with `--dry-run`, show the plan to the user, and ask before you run them with `--yes`. With neither flag, the command prints the plan and asks "Apply?" on a terminal; with no terminal, it prints the line with `--yes` and exits 2. The assistant uses `tool.instructions`, `tool.instructions_diff`, `tool.instructions_set`, `tool.instructions_import`, and `tool.instructions_scan`. `instructions_import` and `instructions_scan` with `fix` answer `confirm_required` with the plan when they have no `confirm`: show the plan to the user and repeat the call with `confirm: true`.
