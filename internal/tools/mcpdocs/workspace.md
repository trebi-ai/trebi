# workspace

Workspace operations: register and manage workspaces.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message"}}` unchanged, with `isError: true`.

There is no sticky workspace over MCP: `trebi workspace use` writes client-side CLI state, not daemon state. Pass `workspace` on each call that takes it, using the id from `list`.

## Actions

### list
List workspaces. Each row carries `job_count` and `running_count`.
- `limit` (number, optional): maximum rows to return.

### show
Read one workspace. The row carries the `contacts` of the workspace, so it shows what `patch` wrote. It carries `people`, and the admins of the workspace are the people with the role `admin`.
- `id` (string, required): workspace id.

### usage
Read what the runs of one workspace used in a window: the needs of the workspace. The reply is `{"workspace_id", "since", "runs", "skills", "connectors", "mcp", "tools"}`. `skills`, `connectors` and `mcp` hold the used items: `kind`, `name`, `given_runs`, `used_runs`, `calls`, and for a skill `ref`, `scope`, `path`, `hash` and `tool`; for a connector `id`, `slug` and `title`; an MCP server that is not a connector has `tool` (the tool of the set that brings it, when there is one). `tools` holds `name`, `manager`, `package`, `source`, `version`, `path`, `layer`, `coverage`, `commands`, `runs`, `calls`, `last_at` and `workspaces`. A move check reads the same data.
- `id` (string, required): workspace id or name.
- `since` (string, optional): for example `30d` (default) or `72h`.

### create
Register one directory as a workspace.
- `path` (string, required unless you mint one): absolute directory path.
- `name` (string, optional): display name. Required for a pathless add.
- `handle` (string, optional): the fixed name in the workspace email address, `<handle>-<token>@<domain>`. 2 to 20 characters: a-z, 0-9, and inner dashes. When absent, the daemon derives it from the name. After the workspace has an email address, it cannot change, except with `email.workspace_rotate`. Ask the user for it when they care how the address reads.
- `mkdir` (boolean, optional): create the directory when absent.
- `people` (array, required): the people of the workspace. Give at least one person with the role `admin`. Each entry is `{name, ids, role}`: `name` is the name of the person and must be unique, `ids` are the addresses and the `<connection>:<id>` entries of the person, and `role` is `admin` or `member` (the default is `member`). Trebi lowercases an address and trims it. Admins get the alerts of the workspace and can send mail to its assistant and agents. A name used twice, a bad id, a bad role, or no admin returns `validation` with `field: people`.

Pass `create: true` with `name` and no `path` to mint a folder under the trebi home.

### patch
Change one workspace.
- `id` (string, required): workspace id.
- `name` (string, optional): new display name.
- `handle` (string, optional): the fixed name in the workspace email address (see `create`). It works only while the workspace has no email address. After that, the call returns `conflict`. A bad handle returns `validation` with `field: handle`.
- `git_enabled` (boolean, optional): enable or disable git tracking.
- `alerts` (object or null, optional): the alert levels of the workspace, in `trebi.yaml` `alerts`: `{on: [<name>], inbox: [<name>], off: [<name>]}`. A name is a group (`failures`, `needs_you`, `health`, `usage`, `updates`, `email`) or an alert kind (see the `notify` docs). `on` sends a message, `inbox` shows in the inbox only, `off` shows nothing. A kind entry beats a group entry. A locked kind that needs a person cannot be in `off`. The object replaces the old one. `null` removes the key. A bad key, address, name, or locked kind returns `validation` with `field: alerts`. The old `contact` key returns `validation` with `field: contact`. The workspace row carries `alerts` when it is set.
- `notify` (list, optional): the workspace alert route; `null` inherits.
- `chains` (object, optional): the agent chain settings in `trebi.yaml` `agents.chains`. Give only the keys to change: `enabled` (agents can ask each other; default true), `max_hops` (depth limit, 1 to 20; default 5), `max_turns` (turn limit, 1 to 500; default 20), `max_usd` (cost limit; 0, the default, is no limit), `pair_per_hour` (asks from one agent to another in one hour, 1 to 1000; default 10). A value out of range returns `validation`. The workspace row carries the resolved `chains` block.
- `contacts` (list or null, optional): the people that agents and jobs of the workspace may send to and receive from, in `trebi.yaml` `contacts`. Each entry is an address, a `@domain` (exact domain, no subdomains), `<connection>:<id>`, or `<connection>:@<group id>`. The entry `<connection>:*` returns `validation`: only an agent can hold it. Trebi lowercases an address and a domain. The words `admins` and `workspace` return `validation` with `field: contacts`. `null` clears the list. The list replaces the old one. The workspace row carries `contacts`.
- `people` (list, optional): the people of the workspace, in `trebi.yaml` `people`: `[{name, ids: [<address>|<connection>:<id>], role: admin|member}]`. One entry links the ids of one person across channels, for example the phone and the LID form of one WhatsApp contact. `role` is `admin` or `member`; a person with no role is a member. At least one person must have the role `admin`. A session of an agent reads a chat row only when each person of its own chat heard that row, so this list decides which chats each session can read. Each name must be unique. Another kind of id or role returns `validation` with `field: people`. An empty list, a list with no admin, or `null` returns `validation` with `field: people`, because a workspace keeps at least one admin. The old `admins` key is gone: it returns `validation` with `field: admins` and names the change. The list replaces the old one. A run gets 403. The assistant must ask the user first: without `confirm` the call returns `validation` with `details.confirm_required`. The workspace row carries `people`.
- `confirm` (boolean, optional): the user agreed to the change of `people`. Only the assistant needs it.

### person_set
Change the role, the ids, or the notification order of one person of a workspace. The reply is the person: `{name, ids, role, notify?}`. To change one person, prefer this action to `patch`, because `patch` replaces the whole list.
- `workspace` (string, required): workspace id or name.
- `name` (string, required): the name of the person. Case does not matter.
- `role` (string, optional): `admin` or `member`. Admins get the alerts of the workspace. A role that leaves no admin, or another word, returns `validation` with `field: people`.
- `ids` (array, optional): the new ids of the person: addresses and `<connection>:<id>` entries. The list replaces the old one, so give each id of the person. A bad id returns `validation` with `field: people`.
- `notify` (object, optional): the notification order of the person. It has `order` (an array of `{via, after?, to?, daily?}`; `via` is `app`, `email`, or a connector name, and `after` is a duration such as `30m` or `2h`), `quiet` (`{from, to, zone?}` as HH:MM), `daily_at` (the times of the digest, HH:MM with commas), `groups` (`{group: now|daily|quiet|off}`), and `urgent` (`{payment, deadline, new_person, agent_says}`, all four). A part that it does not name keeps its value, and a part with the value `null` goes away. A problem returns `validation` with `field: people` and the message of each problem. Read the order first with `notify.person`.
- `confirm` (boolean, optional): the user agreed to the change. Only the assistant needs it: without `confirm` the call returns `validation` with `details.confirm_required`. A run gets 403.

Give `role`, `ids`, or `notify`. An unknown person returns `not_found`. The phone of a member can change only `notify`, and only for its own person.

### person_sign_in
Read the sign-in of one person for the apps in a browser. The reply is `{"person", "password": {"set", "changed_at"?, "changed_by"?}, "browsers": [{"id", "browser", "kept", "created_at", "last_seen_at", "expires_at"}]}`. A person is one name on this machine, also in two workspaces. No reply holds a password. The assistant cannot set a password: ask the user to set it in Trebi. An unknown person returns `not_found`. A run cannot do this.
- `name` (string, required): the name of the person. Case does not matter.

### person_password_remove
Remove the password of a person. Each browser of the person is signed out. The reply has the shape of `person_sign_in`.
- `name` (string, required): the name of the person.
- `confirm` (boolean, required): without it the reply is `confirm_required`. Set it after the user agrees.

### person_sign_out
Sign out one browser of a person, or all of them. The password stays. The reply has the shape of `person_sign_in`.
- `name` (string, required): the name of the person.
- `browser` (string, optional): the `id` of one browser. With no `browser`, each browser of the person is signed out.
- `confirm` (boolean, required): without it the reply is `confirm_required`. Set it after the user agrees.

### handle_check
Check a handle before `create` or `patch` uses it. The reply is `{"ok": bool, "reason": string}`. `reason` is `format` (not 2 to 20 characters of a-z, 0-9, and inner dashes), `taken` (another workspace on this machine has it), or `locked` (the workspace has an email address already).
- `handle` (string, required): the handle to check.
- `id` (string, optional): the workspace that would use it. Without it, `locked` does not apply.

### move
Move the workspace folder to a new absolute path and rewrite absolute path prefixes in its files (jobs, scripts). Connector `cwd` / command / env values that point at the old path are rewritten too. Historical run rows are left alone.
- `id` (string, required): workspace id.
- `path` (string, required unless `machine` is given): new absolute directory path.
- `mkdir` (boolean, optional): create the destination parent when absent.
- `dry_run` (boolean, optional): report rewrites without moving.
- `confirm` (boolean, required): ask the user first. Without it the call returns `validation` with `details.confirm_required`. Live runs in the workspace return `conflict`.

If the folder was already moved on disk and `trebi.yaml` still has this id, the call rebinds the registry to `path` and rewrites files there.

Pass `machine` instead of `path` to move the workspace to another machine of the account. The folder, all workspace rows with their history, and the secrets that the workspace uses go to that machine. A secret that exists there is kept. Connector logins do not move. The call returns 202 with a move `id`; follow it with `move_status` or the `workspace.move` bus topic. The source keeps a read-only copy: a write to it returns `archived`.
- `machine` (string, optional): machine id or name. It excludes `path`, `mkdir`, and `dry_run`.
- `copy_skills` (array, optional): global skills that the move copies to the other machine, by name. Take them from a `move_check`; the other machine gets each skill that it does not have.
- Errors: `not_connected` when the machine is not linked, `conflict` when a run is running or queued, `archived` when the workspace already moved.

### move_check
Ask the other machine whether it has the tools, the global skills, the MCP servers and the connectors that the runs of the workspace used in the window. Run it before `move` with `machine`. A gap is an answer, not an error: the reply says what to fix. The reply is `{workspace_id, machine_id, machine, state, since, items: [{kind, name, state, version, path, detail, runs, action, source}], fix, notes}`. `state` is `ready`, `fix` (at least one item has the action `get`, `copy` or `by_hand`), or `unknown` with `reason` (`offline`, `update_needed` when the other machine runs an older Trebi, or `error`). The state of an item is `found`, `missing`, `has_source` (the tool has a source that the other machine can use), `differs` (the other machine has its own copy of the skill), `logged_out`, or `unknown`. The action is `get` (add the tool to the tool file of the workspace with `move_fix`, the other machine gets it with the move), `copy` (copy the skill with the move through `copy_skills`), `by_hand` (a person copies the tool, then checks again), `login` (a person logs in to the connector after the move), or `none`.
- `id` (string, required): workspace id.
- `machine` (string, required): machine id or name.
- `since` (string, optional): for example `30d` (default) or `72h`.

### move_fix
Write each named tool with its source into the tool file of the workspace, so the other machine gets it with the move. With no tool, each tool whose action is `get`. The reply is `{tools: [{name, source}]}`: each tool of the reply is in the tool file of the workspace. Then run `move_check` again: those tools show the detail `listed` and the action `none`. It changes the tool file of the workspace, so it needs `confirm`.
- `id` (string, required): workspace id.
- `machine` (string, required): machine id or name.
- `tools` (array, optional): the names of the tools to add. Empty adds each tool that the other machine can get.
- `since` (string, optional): for example `30d` (default) or `72h`.
- `confirm` (boolean, required): ask the user first. Without it the call returns `validation` with `details.confirm_required`.
- Errors: `conflict` when no named tool has the action `get`.

### move_status
Read one move to another machine. The workspace row has `move_id`, the last move that this machine started for it.
- `id` (string, required): workspace id.
- `move` (string, required): move id from `move`.

The row has `phase`: `archive`, `send`, `restore`, `cloud`, `done`, or `failed` with `error`. To retry a failed move, call `move` again with the same `machine`.

### delete
Remove one workspace from Trebi. Destructive. The folder stays on disk unless `delete_folder` is true. Run rows stay.
- `id` (string, required): workspace id.
- `delete_folder` (boolean, optional): also delete the workspace folder on disk. Ask the user for this one too.
- `confirm` (boolean, required): ask the user first. Without it the call returns `validation` with `details.confirm_required` and a message that names what goes.

### folders_list
List the folders on this machine that are linked to workspaces. Each row carries the link id, the workspace, the absolute path, the main agent and its state, and the context level. The ids are what `folder_set` and `folder_remove` take.
- `id` (string, optional): workspace id. Without it, the action lists the links of all workspaces.

### folder_resolve
Read the exact text that a session in a folder linked to a workspace gets. The route never logs the message.
- `path` (string, required): absolute folder path.
- `message` (string, optional): a user prompt, to test the match line of a `matches` link.
- `context` (string, optional): preview another level: `none`, `pointer`, `matches`, or `full`.
- `detail` (boolean, optional): include the pointer and full token sizes and an example match line.

### folder_add
Link a folder on this machine to a workspace. The folder is not written to and `trebi.yaml` is not changed.
- `id` (string, required): workspace id.
- `path` (string, required): folder path on this machine; a leading `~` expands to the user home. The folder must exist. `/` and the home folder are refused.
- `agent` (string, required): main agent of the link, by name or id. It must be an agent of the workspace that is not archived.
- `context` (string, optional): `none`, `pointer` (default), `matches`, or `full`.

### folder_set
Change the main agent or the context level of one link.
- `id` (string, required): workspace id.
- `folder` (string, required): link id from `folders_list`.
- `agent` (string, optional): new main agent, by name or id.
- `context` (string, optional): new context level: `none`, `pointer`, `matches`, or `full`.

### folder_remove
Remove one link. The folder and the notes stay. Destructive.
- `id` (string, required): workspace id.
- `folder` (string, required): link id from `folders_list`.

### folder_apps
List the session start step of each AI app on this machine. The reply is `{apps: [{name, label, state, file, found, events}]}`. `state` is `on`, `off`, `outdated`, `untrusted`, or `unsupported`. `events` are the hook events that hold Trebi's entry.

### folder_apps_set
Turn the session start step of one AI app on or off. The switch applies to all workspaces on this machine and edits only Trebi's own hook entry.
- `app` (string, required): `claude` or `codex`. Gemini CLI has no session start step.
- `on` (boolean, required): true to turn it on, false to turn it off.

## Related guides

`getting-started`
