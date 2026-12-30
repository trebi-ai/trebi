# request

Request operations: a job run asks a person for a decision, then continues with the answer. Requests are a Pro feature. When the linked Trebi Cloud plan does not grant `requests`, `create` returns 402 `plan_required`; answer, dismiss, and the reads still work.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message","details"}}` unchanged, with `isError: true`.

A request is a batch of forms. Each form has one type. `confirm` asks for one action. `review` carries a draft that the person can change. `choose` lists options. `form` asks for a few fields. `items` holds one row for each item of a list, or one draft; only an ask step of a step job makes it (`job.step_add` with `items` or `fields`). The person answers each form with one decision: `approve`, `edit`, `reject`, `respond`, `choose`, or `submit`. The person answers all forms of a request together. Trebi closes a request with no answer as `expired`.

The `create` calls of one turn join one request. The first call opens the request. Each next call while it is pending adds its forms at the next `idx`. A request holds at most 10 forms.

A `review` form or a `choose` form can carry actions: buttons that each bind one operation call, for example "Save as draft", "Send now", and "Discard". The person changes the text, picks the action, and Trebi runs the call with the text that the person saw. The run does not call the operation after the answer. Use actions when a send or a save needs the approval of a person.

Trebi also opens a request on its own (`source: operation`) when the run calls an operation in state `ask`. Its form carries the call in `payload.operation`: the connection, the operation, the input, the recipients, the subject, and the text. One approval allows one call with the same input.

End your turn after `create`. Do not wait and do not poll. Trebi stops the run and continues the same session when the person answers. The first prompt of the new run starts with `[trebi]` and holds one fenced JSON block for each form.

## Actions

### create
Open a request for the calling run, or add forms to its pending request. Only a job run can create one: the call needs a run token. A command step of a step job cannot ask: the call returns 409 `step_cannot_ask`. Add an ask step before it (`job.step_add` with `ask`). The reply is `{"request": {...}, "next": "end_turn", "message"}`.
- `title` (string, optional): one line that says what the person decides. The default is the title of the first form. A call that joins a pending request keeps its title.
- `summary` (string, optional): Markdown context for the whole request.
- `expires_in` (string, optional): a duration such as `24h`. The default is `requests.expire_after` (168h).
- `payment` (boolean, optional): the request is about money: a payment or an order. The item of the request is urgent for a person with the rule "a payment or an order" on.
- `urgent` (boolean, optional): you mark the request urgent. The item is urgent for a person with the rule "the agent says so" on.
- `forms` (array, required): one or more forms. Each form has these fields:
  - `type` (string, required): `confirm`, `review`, `choose`, or `form`.
  - `title` (string, required): one line that says what the person decides.
  - `summary` (string, optional): Markdown context for this form.
  - `target` (string, optional): what the action touches, for example a PR or a mail address.
  - `draft` (object, optional): for `review`: `{"format": "text" | "markdown", "text": "..."}`.
  - `options` (array, optional): for `choose`: one object for each option. Each option has these fields:
    - `id` (string, required), `label` (string, required), `detail` (string, optional).
    - `group` (string, optional): a short label, for example "First mail" or "Follow-up". Trebi shows it as a chip. Maximum 40 characters.
    - `draft` (object, optional): `{"format", "text"}`: the text of this option, which the person can change in the answer. Maximum 64 KiB.
    - `calls` (object, optional): for each `id` in `actions`, the call that the pick of that action runs for this option: `{"<action id>": {"connection", "operation", "input", "thread"}}`. An option with no entry for the picked action plans no call.
  - `multi` (boolean, optional): for `choose`: the person can pick more than one option.
  - `schema` (object, optional): for `form`: a flat JSON Schema. Each property is a string (with optional `enum` or `format: multiline`), number, integer, or boolean. `required` is supported.
  - `actions` (array, optional): for `review` and `choose`: the buttons that the person picks from, in display order. At most 5. The answer names the pick in `action`. Each action has these fields:
    - `id` (string, required): `^[a-z][a-z0-9_]{0,31}$`, unique in the form.
    - `label` (string, required): the text of the button, for example "Send now".
    - `detail` (string, optional): one line under the button. Maximum 200 characters.
    - `default` (boolean, optional): the button that is selected first. At most one action; with none, the first action.
    - `call` (object, optional): for `review` only: the call that Trebi runs when the person picks the action. An action with no `call` runs nothing, for example "Discard".
    - `pace` (object, optional): puts the calls of the action into one outbox batch, so they go out one at a time. `{"gap_min": "30s", "gap_max": "90s", "window": {"days": ["mon", "tue", "wed", "thu", "fri"], "from": "08:00", "to": "18:00", "time_zone": "America/Sao_Paulo"}}`. `gap_min` and `gap_max` are durations, and `gap_max` defaults to `gap_min`. `window` is optional: `days` are `mon` to `sun`, `from` and `to` are `HH:MM`, and `time_zone` is an IANA zone. With no `time_zone`, Trebi uses the time zone of the user. Give a pace to a batch of mails to people, so the sends do not look like spam.
  - `allow` (array, optional): narrow the decisions the person can give. A decision that the type does not support is refused. A form with `actions` must allow `approve` or `edit` (`review`), or `choose` (`choose`).
  - `report` (string, optional): an `.html` or `.md` file inside the run working dir. Trebi copies it at create time and shows it next to the form. Maximum 5 MiB.

A call is `{"connection": "<slug or id>", "operation": "<name>", "input": {…}, "thread": "<text>"}`. `input` is the full input of the operation. `thread` is display text, for example the subject of the mail thread. Its maximum is 300 characters. Trebi never gives it to the operation.

Placeholders: a top-level string value of `input` that is exactly `{{text}}` gets the final text. A value that is exactly `{{html}}` gets the final text as an HTML fragment: Markdown through the mail style of Trebi, or plain text with line breaks. The final text is the `text` of an `edit` answer, else the draft. Do not put a placeholder in a recipient field. A call with a placeholder needs a draft: the `draft` of the form on `review`, or the `draft` of the option on `choose`.

Trebi checks each call at `create`: the connection, the access of the run to it, the operation and its state, the input, and the recipients. A failed check returns 400 `validation` on the path of the call, for example `forms[0].actions[1].call` or `forms[0].options[3].calls.send`. The message is in user words. On success, each call in the reply holds the fields that Trebi sets: `connection_id`, `connection_title`, `operation_label`, `recipients`, `outside` (recipients outside the contacts of the job), `subject`, `from`, and `sends`. Trebi also sets `sends: true` on an action whose call messages people.

Person-only rule: only the person picks an action with `sends: true`. That answer from the assistant returns 403 `forbidden`; tell the user to pick it in Trebi. The other actions stay open to the assistant. A mail reply to a form with actions, or to a form of type `items`, answers nothing: Trebi replies with the link of the request.

### get
Read one request with its forms. A run token reads only the requests of its own job. After an answer that picked an action, the request has `actions_state`: `running` while a call is not final, then `done`. Each form with calls then has `results`: one object for each planned call, with `action`, `option` (`choose`), `connection`, `operation_label`, `recipients`, `status` (`planned`, `queued`, `done`, `failed`, `canceled`, or `refused`), `outbox_id` (once queued), `batch` (when the action has a pace: the id of its outbox batch), `error` (on `failed`, `refused`, or `canceled`), and `output` (the JSON output of the call, at most 16 KiB). Each change of the results emits `request.results` on the bus. `outbox` with action `list` and `batch` lists the rows of a batch with the time of the next one.
- `id` (string, required): request id.

### list
List requests, newest first. The reply is `{"requests": [...], "next_cursor"}`.
- `status` (string, optional): `pending`, `answered`, `expired`, `dismissed`, or `cancelled`.
- `run` (string, optional): run id.
- `job` (string, optional): job name.
- `workspace` (string, optional): workspace id or name.
- `cursor` (string, optional): the `next_cursor` of a prior page.
- `limit` (number, optional): page size.

### report
Read the report snapshot of one form as raw text.
- `id` (string, required): request id.
- `idx` (number, required): the form index.
- `max_bytes` (number, optional): cut the body at this size.

### answer
Answer a pending request. Give one answer for each form. A missing, repeated, or bad form answer returns 400 `validation` with each problem. A job run cannot answer. The assistant can, and the answer records `by: assistant`. Two answers are for the person only, and the assistant gets 403 `forbidden` for them: `approve` on a form that approves a call that messages people (`source: operation` with `payload.operation.sends: true`), and the pick of an action with `sends: true`. Reject such a form, or tell the user to open it in Trebi. A closed request returns 409 `request_closed` with the request in `details`.
- `id` (string, required): request id.
- `forms` (array, required): one answer for each form. Each answer has these fields:
  - `idx` (number, required): the form index.
  - `decision` (string, required): `approve`, `edit`, `reject`, `respond`, `choose`, or `submit`.
  - `text` (string, optional): for `edit`: the changed draft. It must differ from the draft.
  - `message` (string, optional): for `respond`: the reply to the job. Nothing is approved.
  - `choices` (array, optional): for `choose`: option ids.
  - `values` (object, optional): for `submit`: the form values. For a form of type `items`: `{"<item id>": {"decision": "approve" | "reject", "fields": {"<name>": "<changed text>"}}}`. `payload.items` has the ids. Give only the fields that change, and none on a rejected item. Each item needs a decision, but with `payload.partial` an item that you leave out counts as rejected. The decision `reject` rejects all items.
  - `note` (string, optional): a note to the job.
  - `action` (string, optional): the `id` of the action that the person picked. It is required for `approve`, `edit`, and `choose` on a form with `actions`. A form with no `actions` refuses it, and so do `reject` and `respond`. `approve` keeps the draft as it is; `edit` gives the changed text in `text`.
  - `edits` (object, optional): for `choose`: `{"<option id>": "<changed text>"}` for each chosen option that the person changed. Each key must be in `choices`, and its option must have a `draft`. The text must differ from the draft. An option that is not in `edits` keeps its draft.
- `if_match` (string, optional): the request revision. A stale one returns 412, for example when a form joined after you read the request.

After an answer that picked an action, Trebi closes the request and runs each call that the action binds, one time, as the person, through the outbox. The run continues only when the last call ends, also for a batch that takes days. Its prompt holds the answer with `action`, `edits`, and `results`, and the decision line says that Trebi did the action: the run does not send or save the mail again. A failed call shows in the outbox (`outbox`, action `list`) by its `outbox_id`. A call that Trebi refuses (for example an operation that is off) has the status `refused` and an `error`.

### dismiss
Close a pending request with no answer. The run does not continue.
- `id` (string, required): request id.

## Related guides

`requests`
