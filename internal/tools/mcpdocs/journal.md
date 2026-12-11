# journal

Journal operations: search what happened, list and show rows, and write and delete notes. A note records what a run did, decided, booked, or asked. Trebi also writes journal rows for each message, run end, record change, and artifact save. Keep facts that stay true in MEMORY.md (Context, Lessons), and keep rows of data in the state tool.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message"}}` unchanged, with `isError: true`.

In a run, a note belongs to the job or agent of the run, and the people of its chat read it. Do not set `owner`, `workspace`, or `private` in a run. The assistant writes notes for its own workspace. A person outside a run names the owner and the workspace.

A job with `require_note` (the default) must write at least one note when its run sends a message, changes a record, or saves an artifact. Without a note, the run is asked to write one before it ends.

A run reads only the rows of its own family: its agent and the jobs of that agent. It reads a message row only when the people of that chat may read the chat of the run, and it reads all record rows (state and artifact) of the family. A job run also reads the imported notes of its own job. A person and the assistant read all rows.

## Actions

### recall
Search the journal and the live state records with words. Use it before you ask a person something that an earlier chat or run can answer. The reply is `{"results": [hit, …]}`, best first. A hit has `id`, `kind`, `at`, `owner`, `place`, `snippet`, `matched`, and `score`. A note, run, state, or artifact hit also has its `text`; a message hit shows only its `snippet`. `more` counts the other hits of the same chat. A live state record has an `sr_` id and the `ref` `<collection>/<key>`.
- `q` (string, required): the words to search. Case and accents do not matter. Common words such as "the" and "que" are left out. A word of 4 letters or more also matches as a prefix.
- `since` (string, optional): only rows at or after this time: `7d`, `12h`, `yesterday`, or a date.
- `kind` (string, optional): comma list of kinds: `message`, `run`, `state`, `artifact`, `asked`, `decided`, `booked`, `done`, `note`.
- `room` (string, optional): only the rows of one chat: `<connection>/<room id>` or a room id.
- `limit` (number, optional): hits, default 8, at most 20.
- `owner` (string, optional): outside a run, search only the family of this job or agent, or `assistant`. Not allowed in a run.
- `job` (string, optional): outside a run, only the rows of this job of the owner.
- `workspace` (string, optional): outside a run, the workspace id or name to search.

Ranking: each hit starts from its word score (BM25), divided by the best word score of its source, so the journal and the records compare. A note counts 2.0, a live record 1.8, an artifact 1.5, a run end 1.2, and a message or record change 1.0. The score halves each 7 days for messages and run ends, each 14 days for record changes, and each 30 days for notes, records, and artifacts. A hit in the chat of the run counts 50% more, a hit from the same person or the same job 30% more each.

### list
List the journal rows newest first, with no search. The reply is `{"results": [row, …], "next_cursor"?}`. Each row has `owner` (the name of its job or agent), `person_name`, `place_name`, and `private` (true when only some people of the household read it).
- `kind` (string, optional): comma list of kinds, for example `asked,decided,booked,done,note` for the notes.
- `owner` (string, optional): in a run, only the rows of this job or agent of the family, or `self`. Outside a run, the rows of the family of this job or agent, or `assistant`.
- `job` (string, optional): outside a run, only the rows of this job of the owner.
- `since` (string, optional): only rows at or after this time: `7d`, `12h`, `yesterday`, or a date.
- `room` (string, optional): only the rows of one chat: `<connection>/<room id>` or a room id.
- `limit` (number, optional): rows per page, default 50, at most 200.
- `cursor` (string, optional): `next_cursor` of the previous page.
- `workspace` (string, optional): outside a run, the workspace id or name.

### show
Show one hit in full. A message also gives up to 3 rows before and after it in its chat that you can read (`context`). An artifact row whose version is removed has `removed: true`. An `sr_` id gives the live state record. A row that you cannot read gives `not_found`.
- `id` (string, required): a `jr_` or `sr_` id from recall or list.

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
