# tool

Tool operations: the programs that the runs of this machine can use. By default a run gets the programs of this machine first, then the tools that its workspace needs; a missing tool installs at its first call and never stops a launch. In strict mode (`toolbed.strict_path: true`), a run sees only the tools that its workspace needs, plus the tools of the connections of the run and the system folders. Then Trebi gets a missing tool before the run starts when it can. A tool that needs admin rights, or that has no download for this machine, makes the launch wait with an Inbox question. When an agent calls a command that is not in the workspace, Trebi asks in the Inbox ("This job needs ffmpeg") and the run waits.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message"}}` unchanged, with `isError: true`.

A tool has `name`, `version`, `here` (a copy is on this machine), `state`, `installed_by`, `source`, `layer` (`yours`, `trebi`, `repository`, or `workspace`), `lock_version` (the version that the other machines use), `kept_version`, `used_by` (workspace ids), `state_paths`, `skills` (`[{name, apps, state, source?}]`), `mcp` (`{kind, apps, state, file?}`), and `login` (`{kind, state, expires_at?, place?}`). `skills[].state` and `mcp.state` are `placed`, `yours_wins`, `changed`, `add_by_hand`, or `not_placed`. `mcp.kind` is `local`, `remote`, or `token`. `login.kind` is `tool`, `oauth`, or `token`; `login.state` is `logged_in`, `needs_login`, `expired`, or `unknown`; `login.place` is `tool` or `trebi`. `state` is `ready`, `changed` (this machine has another version than the other machines), `two_copies`, `installs_on_use`, `needs_admin`, `no_source`, or `not_here`. An ask has `id`, `run_id`, `workspace_id`, `job_name`, `tool`, `case` (`undeclared`, `needs_admin`, or `no_source`), `command`, `status` (`open`, `added`, `ready`, or `dismissed`), `created_at`, `answered_at`, and `revision`.

## Actions

### list
List the tools of Trebi, of the user, and of each workspace. The reply is `{"items": [tool], "hooks": {"state", "harnesses", "shell_command"}}`.

### get
Read one tool. An unknown name replies `404 not_found`.
- `name` (string, required): the tool name.

### add
Add a tool to the tools of Trebi and get it on this machine. With `workspace`, the workspace also needs it. The reply is the tool. When the tool config of the user turns off the tools of Trebi, or when Trebi finds no download, the reply is `409 conflict`.
- `name` (string, required): the tool name, for example `ffmpeg`.
- `from` (string, optional): the exact source, for example `github:slingdata-io/sling-cli`. Only for a user who asks for it.
- `workspace` (string, optional): the workspace id or name that needs the tool.

### remove
Remove a tool from the tools of Trebi. Trebi never removes the copy on this machine. When a workspace still needs the tool, the reply is `409 conflict` with `details.workspaces`; remove it from those workspaces first (`need_remove`).
- `name` (string, required): the tool name.

### pin
End a version change of a tool. With `keep: false`, the other machines follow the version of this machine. With `keep: true`, jobs keep the earlier version as a second copy. When the versions agree, the reply is `409 conflict`.
- `name` (string, required): the tool name.
- `keep` (boolean, optional): keep the earlier version for jobs.

### sync
Get the tools of one workspace, or of all workspaces and of Trebi. The reply is `{"tools": [{"name", "case", "version", "command", "error"}]}`.
- `workspace` (string, optional): the workspace id or name.

### import
Add the tools that past runs or agent sessions used. Import never installs. `from: ["runs"]` reads the runs of this machine and also adds each tool to the workspaces whose runs used it. Other values are the session logs (`claude`, `codex`, `shell`). Use `dry_run` first and show the candidates to the user. The reply is `{"candidates": [{"name", "group", "version", "source", "sessions", "projects"}], "added": [name]}`.
- `from` (array, optional): `runs`, or session log labels.
- `used_since` (string, optional): for example `30d` (default) or `72h`.
- `select` (array, optional): only these candidates.
- `dry_run` (boolean, optional): show the candidates and add nothing.

### hooks
Read the state of "Use these tools in Claude and Codex outside Trebi". The reply is `{"state", "harnesses": [{"name", "state"}], "shell_command"}`. `state` is `on`, `off`, `partial`, or `unavailable`.

### hooks_set
Turn the tools on or off for Claude and Codex sessions outside Trebi. Trebi changes only the hook entry of each harness, never a shell file. The reply is the hook state.
- `on` (boolean, required): true to turn on.

### login
Start the login of a tool. An OAuth server returns `{url, flow?}` to open in the browser. A tool whose program has a connector starts the connector login and returns `{url?, flow?, done}`. A tool with its own `login:` command and no connector returns `409 conflict`: log in from a terminal with `toolbed login <name>`. A tool that needs a token value returns `400 validation`: set it with `env_set`. The reply is `{url?, flow?, done}`.
- `name` (string, required): the tool name.

### logout
End the login of a tool. An OAuth or token login logs out in the login store; a tool login logs out its connector. A tool with no connector returns `409 conflict`. The reply is the tool.
- `name` (string, required): the tool name.

### env_set
Set one value of the token that an MCP server of a tool needs. The key must be in the `env` list of the tool entry. The value never comes back in any reply. Use `value_file` through `trebi mcp serve` on the machine of the user; the remote endpoint refuses it and refuses a raw value. The reply is the tool.
- `name` (string, required): the tool name.
- `key` (string, required): the env name of the tool entry.
- `value_file` (string, optional): path to a file that holds the value. It works only through `trebi mcp serve` on the machine of the user. The remote endpoint refuses it.

### env_remove
Remove one value of the token that an MCP server of a tool needs. The reply is the tool.
- `name` (string, required): the tool name.
- `key` (string, required): the env name of the tool entry.

### needs
Read the tools that a workspace needs. The reply is `{"needs": [name], "repository_needs": [name]}`. `repository_needs` are the tools of the repository that holds the workspace folder.
- `workspace` (string, required): the workspace id or name.

### need_add
Add a tool to the needs of a workspace. The reply is the needs.
- `workspace` (string, required): the workspace id or name.
- `name` (string, required): the tool name.

### need_remove
Remove a tool from the needs of a workspace. The reply is the needs.
- `workspace` (string, required): the workspace id or name.
- `name` (string, required): the tool name.

### ask_add
Answer "Add" to a tool ask: Trebi adds the tool to its tools and to the workspace, then the waiting run continues. A closed ask replies `409 conflict`.
- `id` (string, required): the ask id, from the Inbox item.

### ask_check
Check again after a person installed the tool. The reply is the ask; its `status` is still `open` when the tool is not on this machine yet.
- `id` (string, required): the ask id.

### ask_dismiss
Answer "Not now" to a tool ask. The waiting run ends, and a waiting launch does not start.
- `id` (string, required): the ask id.

## Related guides

`tools`, `mcp-basics`
