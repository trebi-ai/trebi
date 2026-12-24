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

### used
List the tools that runs used in a window and that no tool list of Trebi or of a workspace has. The reply is `{"since", "workspaces": [{"id", "name", "runs"}], "tools": [{"name", "manager", "package", "source", "version", "path", "layer", "commands": [{"name", "path", "count"}], "runs", "calls", "last_used_at", "workspaces", "target": {"kind", "workspace_id", "workspace_name"}}]}`. `target.kind` is `workspace` (the one workspace that used the tool: add it there with `add` and `workspace`), `trebi` (more workspaces use it: add it to Trebi), or `none` (no source is known: the user must give one). A tool with a target that is not `none` is a candidate for `add`. Use it to answer "which tools does only this machine have" and to add them one at a time.
- `workspace` (string, optional): the workspace id or name; empty reads each workspace.
- `since` (string, optional): for example `30d` (default) or `72h`.

### hooks
Read the state of "Use these tools in Claude and Codex outside Trebi". The reply is `{"state", "harnesses": [{"name", "state"}], "shell_command"}`. `state` is `on`, `off`, `partial`, or `unavailable`.

### hooks_set
Turn the tools on or off for Claude and Codex sessions outside Trebi. Trebi changes only the hook entry of each harness, never a shell file. The reply is the hook state.
- `on` (boolean, required): true to turn on.

### instructions
Read the global instructions: the source, the one copy, and the global instruction file of each harness on this machine, for example `CLAUDE.md` of Claude and `AGENTS.md` of Codex. The reply is `{"source", "copy", "hash", "files": [{"harness", "path", "state", "installed", "target", "copy", "note"}], "notes"}`. `source` is `own`, `local:<path>`, or `github:<owner>/<repo>[/<path>][@<ref>]`, and empty when Trebi does not manage the instructions. `state` is `linked` (a link to the one copy), `missing`, `same` (a file with the text of the one copy), `differs` (a file with other text), or `unsupported` (the harness has no global instruction file). `target` is true for a file that sync links.

### instructions_diff
Show the text change of each harness file that has other text than the one copy. `before` is the one copy and `after` is the harness file; each is base64 of the bytes. With `harness`, only that harness. The reply is `{"items": [{"harness", "path", "state", "before", "after"}]}`. Tell the user which file differs. To make that text the one copy, use `instructions_import`.
- `harness` (string, optional): the harness name, for example `codex`.

### instructions_set
Set the source of the global instructions and the harnesses that link to it, or remove the entry with `off`. Trebi writes the entry to the tool config of the user with a backup, then links the file of each target harness to the one copy. A file with other text stays. The reply is `{"harness", "from", "copy", "backup", "config": {"file", "changed"}, "sync": [{"harness", "path", "from", "action", "backup", "error"}]}`. `action` is `link`, `replace`, `keep`, `leave` (the file has other text and stays), or `release` (a link becomes a plain file again).
- `from` (string, required unless `off`): the source: `own`, `local:<path>`, or `github:<owner>/<repo>[/<path>][@<ref>]`.
- `harnesses` (array, optional): the harnesses that link to the one copy, for example `["claude", "codex"]`. With none, each harness on this machine with a global instruction file links.
- `off` (boolean, optional): remove the entry. Each link becomes a plain file again. Send no `from` and no `harnesses` with it.
- `dry_run` (boolean, optional): show the change and write nothing.

### instructions_import
Adopt the global instruction file of a harness as the one copy. Trebi backs up the tool config and the old copy, writes the file as the one copy, and links the file of each target harness to it. This call changes the global instructions of each target harness: call it with `dry_run` first, show the plan to the user, and repeat it with `confirm: true` only when the user agrees. Without `confirm`, the reply is `400 validation` with `details.confirm_required` and `details.plan`. The reply is the report of `instructions_set`, with `harness` and `from` of the adopted file.
- `harness` (string, required): the harness that owns the file, for example `claude`.
- `confirm` (boolean, optional): the user agreed to the plan.
- `dry_run` (boolean, optional): show the plan and write nothing.

### instructions_scan
Scan a folder for the instruction files of a repository: each `CLAUDE.md` and `GEMINI.md` below the folder. The walk skips `.git`, `node_modules`, `vendor`, and each hidden folder. With `fix`, each file that has other text than the `AGENTS.md` next to it becomes a stub with the one line `@AGENTS.md`, and Trebi backs up each old file. With `fix`, call it with `dry_run` first, show the plan (`fixed`) to the user, and repeat it with `confirm: true` only when the user agrees. Without `confirm`, the reply is `400 validation` with `details.confirm_required` and `details.plan`. Without `fix`, the call writes nothing. The reply is `{"root", "files": [{"path", "name", "state", "extra"}], "fixed": [{"path", "backup"}]}`. `state` is `stub`, `linked` (a link to the `AGENTS.md` next to it), `differs` (other text; `extra` counts the lines that `AGENTS.md` does not have), or `alone` (no `AGENTS.md` next to it).
- `root` (string, required): the absolute path of the folder.
- `fix` (boolean, optional): replace each file that differs with the stub.
- `confirm` (boolean, optional): the user agreed to the plan.
- `dry_run` (boolean, optional): list the fixes and write nothing.

### items
List the skills, the MCP servers, and the instruction sections that runs can get. Trebi reads them from the harnesses of this machine and never changes them; `origin` is `machine` for these and `trebi` for the items that Trebi keeps. The reply is `{"items": [item], "harnesses": [{"name", "label", "base", "default", "instructions", "instructions_path", "loads_itself"}], "reviewed", "attention": {"review", "logins", "new"}, "errors": [{"harness", "kind", "path", "message"}]}`. An item has `id`, `kind` (`skill`, `mcp`, or `instruction`), `name`, `description`, `origin`, `source`, `found_in` (the harnesses that hold it), `on` (the choice for all harnesses), `exceptions` (harness name to true or false), `on_harnesses`, `runs_on` (the same in words), `locked`, `kept`, `new`, `editable`, `removable`, `mcp` (`{transport, address, has_key, login}`), and `instruction` (`{lines, whole}`). `login` is `none`, `in`, `out`, `ended`, or `unknown`. `loads_itself` lists the kinds that a harness always loads from its own folder; a choice cannot stop these.
- `refresh` (boolean, optional): read each file again.

### item_get
Read one item with its path, its text, and its hash. `variants` lists the content of each harness when the harnesses hold different content.
- `id` (string, required): the item id, from `items`.

### items_set
Turn items on or off for runs. All changes apply, or none. A change with no `harness` sets the choice for all harnesses, and `exceptions` replaces all exceptions. A change with `harness` sets the exception of that harness; `on: null` removes it. The harness name is the exact name: a variant does not follow its base. The reply is `{"items", "undo", "attention"}`. To bring back the state of before, send `undo` as `changes`. An item that is always on replies `409 conflict`.
- `changes` (array, required): `[{"id", "on", "harness", "exceptions"}]`.

### item_add
Add an item that only runs use. It is on for all harnesses. It does not change a file of a harness. A name that exists replies `409 conflict`. A server that needs a key belongs in the file of a harness: a `source` with a key replies `400 validation`. The reply is the item with its text.
- `kind` (string, required): `skill`, `mcp`, or `instruction`.
- `name` (string, required): the name. A skill name has only small letters, digits, and dashes.
- `source` (string, required): the full path of a folder or a git link of a skill, the address or the command of a server, or the text of an instruction.

### item_edit
Change the text of an instruction that Trebi keeps. An item of this machine replies `409 conflict`: copy it with `item_copy`. When the text changed after the read, the reply is `412 precondition_failed`.
- `id` (string, required): the item id.
- `text` (string, required): the new text.
- `hash` (string, required): the `hash` of `item_get`.

### item_remove
Remove an item that a person or the assistant added. An item of this machine, of a connector, or of Trebi itself replies `409 conflict`; turn it off with `items_set`. Destructive.
- `id` (string, required): the item id.
- `confirm` (boolean, required): ask the user first. Without it the call returns `validation` with `details.confirm_required`.

### item_copy
Make a copy of an instruction that runs use, and turn the original off. Then change the copy with `item_edit`. The file on this machine stays as it is. The reply is `{"copy", "original"}`.
- `id` (string, required): the item id.
- `name` (string, optional): the name of the copy. The default is "X (copy)".

### item_login
Start the login of a remote MCP server. One login is for all runs. The reply is `{url?, flow?, done}`: the user opens `url` in the browser. A server that needs no login replies `409 conflict`.
- `id` (string, required): the item id.

### item_logout
End the login of a remote MCP server. Runs do not get the server until the next login. The reply is the item.
- `id` (string, required): the item id.

### items_preview
Show what a run of one harness gets now. The reply is `{"harness", "text", "sections": [{"id", "name", "origin"}], "machine_text", "machine_path", "skills": [name], "mcp": [name], "left_out": [{"id", "kind", "name", "reason"}]}`. `text` is the instructions of the run, and `machine_text` is the file that the harness reads outside Trebi. `reason` is `login` or `unsupported`.
- `harness` (string, required): the harness name.

### items_seen
Mark the new items as seen. With `reviewed`, also end the first review and close its Inbox item. Call it only when the user looked at the items.
- `reviewed` (boolean, optional): the user agrees with the choices.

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
