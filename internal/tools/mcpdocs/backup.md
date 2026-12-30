# backup

Backup operations: keep a locked copy of each workspace in Trebi Cloud, one time each night. Needs the Trebi Pro Cloud plan. The copy holds the files, the agents, the jobs, the runs, and the settings of the workspace. This machine locks each copy with the recovery key before it sends it, so Trebi Cloud cannot read it.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message"}}` unchanged, with `isError: true`.

The recovery key opens a backup on another machine. No tool shows, makes, or changes it. For the key, send the user to Settings, Backups. Do not look for the key in a file, and do not ask the user to write it in a chat. `key_not_saved` means that the user must save the key there before backups can start. `key_missing` means that this machine has no key yet. `key_mismatch` means that another key made the backups of the account: the user enters that key there.

A set is one thing that a backup keeps: a workspace (its id is the workspace id), or what the workspaces of a machine share (`machine-<id>`). A set row has `set`, `kind` (`workspace` or `machine`), `name`, `on`, `agents`, `jobs`, `bytes`, `machine`, `machine_online`, `here` (`live`, `archived`, or `none`), `last_at`, `missed` (the nights without a backup), and `error` (`{code, message, need_bytes}`; `no_room` means that the set does not fit in the plan).

An operation has `id`, `kind` (`backup` or `save_file`), `state` (`running`, `done`, `failed`, or `canceled`), `phase`, `done_bytes`, `total_bytes`, `items` (one for each set, with its own `state` and `error`), `error`, `started_at`, and `ended_at`. A machine runs one operation at a time; a second one answers 409.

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

## Related guides

`setup`
