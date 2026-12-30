# backup

Backup operations: keep a locked copy of each workspace in Trebi Cloud, one time each night. Needs the Trebi Pro Cloud plan. The copy holds the files, the agents, the jobs, the runs, and the settings of the workspace. This machine locks each copy with the recovery key before it sends it, so Trebi Cloud cannot read it.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message"}}` unchanged, with `isError: true`.

The recovery key opens a backup on another machine. No tool shows, makes, or changes it. For the key, send the user to Settings, Backups. Do not look for the key in a file, and do not ask the user to write it in a chat. `key_not_saved` means that the user must save the key there before backups can start. `key_missing` means that this machine has no key yet. `key_mismatch` means that another key made the backups of the account: the user enters that key there.

A set is one thing that a backup keeps: a workspace (its id is the workspace id), or what the workspaces of a machine share (`machine-<id>`). A set row has `set`, `kind` (`workspace` or `machine`), `name`, `on`, `agents`, `jobs`, `bytes`, `machine`, `machine_online`, `here` (`live`, `archived`, or `none`), `last_at`, `missed` (the nights without a backup), and `error` (`{code, message, need_bytes}`; `no_room` means that the set does not fit in the plan).

An operation has `id`, `kind` (`backup`, `save_file`, or `restore`), `state` (`running`, `done`, `failed`, or `canceled`), `phase`, `done_bytes`, `total_bytes`, `items` (one for each set, with its own `state` and `error`), `error`, `started_at`, and `ended_at`. A machine runs one operation at a time; a second one answers 409.

## Actions

### status
Show if backups are on, the state (`off`, `idle`, `running`, or `problem`), the time of the next one and of the last good one, the room used, and each set of this machine.

### set
Turn the backups of this machine, or single sets, on or off. The backups in Trebi Cloud stay. After `enabled: true`, each set that has no backup starts within a minute.
- `enabled` (boolean, optional): backups on this machine.
- `sets` (object, optional): set to boolean, such as `{"<workspace id>": false}`. A set that is not named stays.

### run
Start a backup now. It answers with an operation; follow it with `op`.
- `set` (string, optional): one set. Default: each set that is on.

### storage
Show the room used and what uses it: the largest folders of each workspace (`bytes` in the backup, `disk_bytes` on the disk, `out`), then the rest. The sizes are of the last backup.

### leave_out
Leave a folder or a file out of the next backups, or put it back. The files on the disk do not change.
- `workspace_id` (string, required): workspace id.
- `path` (string, required): path in the workspace, such as `videos/raw`.
- `out` (boolean, optional): default true. False puts it back.

### sets
List all sets of the account, also those of other machines. `key_ok` is false when this machine cannot open them.

### days
List the backups of a set, the newest first. Trebi keeps each backup for 2 days, then one a day for 30 days, then one a month for 12 months.
- `set` (string, required): the set.

### delete_set
Delete all backups of a set in Trebi Cloud. The workspace on this machine stays. Ask the user first.
- `set` (string, required): the set.
- `confirm` (boolean, required): must be true; without it the API answers `validation` with `details.confirm_required`.

### op
Show one operation.
- `id` (string, required): operation id.

### cancel
Stop an operation. The last good backup stays.
- `id` (string, required): operation id.

### save_file
Write one workspace to one locked file on this machine, such as on an external disk. The recovery key opens it. It answers with an operation.
- `workspace_id` (string, required): workspace id.
- `path` (string, optional): the full path of the file, or of a folder. Without it, the user downloads the file in Settings, Backups.

### day
Show what one backup holds and what changed since: `parts` (each agent, then `shared` for the other files, with `files_changed`) and `compare` (`runs_since`, `files_changed`, `running_now`). Show this to the user before a restore.
- `set` (string, required): the set.
- `day` (string, required): the id of a backup, or a date such as `2026-12-26`.

### files
List the files of one part of a backup: `files` (`path`, `size`, `modified_at`) and `next`.
- `set` (string, required): the set.
- `day` (string, required): the id of a backup, or a date.
- `part` (string, required): an agent, or `shared`.
- `after` (string, optional): the `next` of the page before.

### open_file
Tell what a locked `.trebi-backup` file on this machine holds. `key_ok` is false when the recovery key of this machine does not open it.
- `path` (string, required): the full path of the file.

### restore
Put back workspaces, or agents of one workspace. Ask the user first: the changes after the backup go away. Trebi saves the present state before it changes a workspace, so the user can go back. It answers with an operation; a fault leaves the workspace as it was.
- `items` (array, required without `file`): `[{"set", "day"}]`. `day` is the id of a backup or a date; without it, the newest backup. On a new machine, name each workspace and the machine set.
- `file` (string, optional): the full path of a `.trebi-backup` file, in place of `items`.
- `parts` (array of strings, optional): only these agents, or `shared`. Needs one item and a workspace that is on this machine. The runs and the journal stay as they are.
- `stop_runs` (boolean, optional): stop the runs and chats that work now. Without it, they give `workspace_busy` with `details.runs`.
- `take_over` (boolean, optional): take the workspace from the machine that has it. Without it, that gives `taken_elsewhere` with `details.machine` and `details.online`. The other machine stops its jobs and keeps a read-only copy. Ask the user for this one by name.
- `keep_paused` (boolean, optional): default true. The jobs wait until `start`.
- `confirm` (boolean, required): must be true; without it the API answers `validation` with `details.confirm_required`.

Other refusals: `no_space` (`details.need_bytes`, `details.free_bytes`), `bad_backup`, and `newer_version` (update Trebi on this machine first).

### needs
List what the restored workspaces need on this machine: `needs` (`kind`, `name`, `title`, `detail`, `count`, `done`, `link`) and `paused` (the workspaces that wait). The kinds are `harness_login`, `connection_login`, `program`, `phone`, `hooks`, and `addresses`.

### start
End the pauses of the restores, so that the jobs run. It answers `{started}`. Work that came due during the pause does not run later.

## Related guides

`setup`
