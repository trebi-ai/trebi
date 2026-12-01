# outbox

Outbox operations: read, retry, release, and cancel outgoing messages. One outbox row is one channel reply, one email, or one alert notification.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message"}}` unchanged, with `isError: true`.

A row goes `pending` → `sending` → `sent`. A failed attempt sets `error` and `next_attempt_at` and keeps the row `pending`. After `max_attempts` the row becomes `failed`. The daemon sends each row at least once: after a crash, a row can go out two times.

A send of an agent or a job to a person outside its contacts stays `pending` with `hold_reason: not_in_contacts`. The daemon does not send a held row. Only a person decides: `release` sends it, `cancel` stops it. After 7 days the daemon cancels the row with the error `expired`. `retry` never sends a held, canceled, or expired row of this kind.

## Actions

### list
List outbox rows, newest first. The reply is `{"outbox": [...], "next_cursor"}`.
- `kind` (string, optional): `email` or `channel`.
- `status` (string, optional): `pending`, `sending`, `sent`, `failed`, or `canceled`.
- `purpose` (string, optional): `reply`, `send`, `alert`, `report`, or `test`.
- `workspace` (string, optional): workspace name or id.
- `conversation` (string, optional): conversation id.
- `inbox` (string, optional): inbox item id.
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
Send a held row. Only a person can do it: an agent run or the assistant gets `forbidden`. A row that is not held returns 409 `not_held`. The reply is `{"row", "added"}`; `added` lists the addresses that the call put in the contacts of the agent.
- `id` (string, required): row id.
- `add_contact` (boolean, optional): also add the outside recipients to the `contacts` of the agent that sent the message. Without it, the call sends this message only.

### cancel
Stop a `pending` or `failed` row. Any other status returns 409 `conflict`. Only a person can cancel a held row.
- `id` (string, required): row id.

## Related guides

`inbox-and-alerts`
