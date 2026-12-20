# outbox

Outbox operations: read, retry, release, and cancel outgoing messages. One outbox row is one channel reply, one email, or one alert notification.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message"}}` unchanged, with `isError: true`.

A row goes `pending` → `sending` → `sent`. A failed attempt sets `error` and `next_attempt_at` and keeps the row `pending`. After `max_attempts` the row becomes `failed`. The daemon sends each row at least once: after a crash, a row can go out two times.

A send of an agent or a job to a person outside its contacts stays `pending` with `hold_reason: not_in_contacts`. The daemon does not send a held row. Only a person decides: `release` sends it, `cancel` stops it. After 7 days the daemon cancels the row with the error `expired`. `retry` never sends a held, canceled, or expired row of this kind.

A batch is a group of rows that go out with one pace. Each row of a batch has `batch_id`. Only the head of a batch can go out: the row with the lowest id that is `pending` or `sending`. The head goes out after a random gap from the last send of the batch, and only in the window of the batch (its days, its hours, and its time zone). `next_attempt_at` is the earliest time of the head. `retry`, `cancel`, and `release` work on one row and keep this rule: a row of a batch that is not the head, or whose time did not come, stays `pending`. A cancel of the head makes the next row the head.

## Actions

### list
List outbox rows, newest first. The reply is `{"outbox": [...], "next_cursor"}`.
- `kind` (string, optional): `email` or `channel`.
- `status` (string, optional): `pending`, `sending`, `sent`, `failed`, or `canceled`.
- `purpose` (string, optional): `reply`, `send`, `alert`, `report`, or `test`.
- `workspace` (string, optional): workspace name or id.
- `conversation` (string, optional): conversation id.
- `inbox` (string, optional): inbox item id.
- `batch` (string, optional): batch id. Lists only the rows of that batch.
- `run` (string, optional): run id.
- `q` (string, optional): text to find in the room, the recipients, the connection, the subject, or the body. The match ignores case.
- `cursor` (string, optional): pagination cursor from a prior page.
- `limit` (number, optional): page size.
- `held` (boolean, optional): only the pending rows that wait for a person.

### get
Read one outbox row, with its body and its last error.
- `id` (string, required): row id.

### retry
Send a `failed` or `canceled` row again. Attempts go back to zero. Any other status returns 409 `conflict`. A row that waits for a person returns 409 `send_held`.
- `id` (string, required): row id.

### release
Send a held row. Only a person can do it: an agent run or the assistant gets `forbidden`. A row that is not held returns 409 `not_held`. The reply is `{"row", "added", "also_sent"}`. `added` lists the entries that the call put in the contacts of the agent. `also_sent` lists the other held rows of the same agent that the new entries allow: Trebi sends them too, and each item is `{"id", "status"}`. The row has `waiting`, the count of other held rows of the same agent.
- `id` (string, required): row id.
- `allow` (string, optional): `once` (the default) sends this message only. `contact` adds the room, the person, or the address to the `contacts` of the agent. `parent` adds the whole group of the room (`<slug>:@<group id>`) or the whole domain of the address. `connection` adds every room of the connection (`<slug>:*`); it works only for a connection that speaks as a bot. A level that the row does not have returns 400 `validation`. Read the levels of a row from the actions of its inbox item.

### cancel
Stop a `pending` or `failed` row. Any other status returns 409 `conflict`. Only a person can cancel a held row.
- `id` (string, required): row id.

## Related guides

`inbox-and-alerts`
