# journal

Journal operations: write and delete notes. A note records what a run did, decided, booked, or asked. Trebi also writes journal rows for each message, record change, and artifact of a run. Keep facts that stay true in MEMORY.md (Context, Lessons), and keep rows of data in the state tool.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message"}}` unchanged, with `isError: true`.

In a run, a note belongs to the job or agent of the run, and the people of its chat read it. Do not set `owner`, `workspace`, or `private` in a run. The assistant writes notes for its own workspace. A person outside a run names the owner and the workspace.

A job with `require_note` (the default) must write at least one note when its run sends a message, changes a record, or saves an artifact. Without a note, the run is asked to write one before it ends.

## Actions

### note
Write one note. The reply is the journal row, with its `id`.
- `text` (string, required): what happened, 1 to 2000 characters.
- `kind` (string, optional): `asked`, `decided`, `booked`, `done`, or `note` (default).
- `ref` (string, optional): an id that the note is about, for example a message, a record, or a booking.
- `owner` (string, optional): outside a run, the job or agent name, or `assistant`.
- `workspace` (string, optional): outside a run, the workspace id or name of the owner.
- `private` (boolean, optional): outside a run, only the admins read the note. Default: the household reads it.

### note_delete
Delete one note that you can read. A message, record, or artifact row cannot be deleted. Destructive.
- `id` (string, required): note id.

## Related guides

`agents`, `jobs-and-scheduling`, `assistant`
