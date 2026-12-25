---
topic: requests
title: Requests
description: Ask a person for a decision from a job run, end the turn, and continue with the answer. Form actions let Trebi run the call on the answer.
---

# Requests

A request is a decision point that a job run opens for a person. It is a batch of forms: each form is one question. The run asks, ends its turn, and waits with status `parked`. Nothing runs while it waits. When the person answers all forms, Trebi continues the same session. The first prompt of the new run holds the answers. Requests are a Pro feature. When the plan grants requests, every job and agent run gets a short version of this guide at the end of its first prompt. A job prompt then states only what to ask.

## When to ask

- Ask before an action that a person must approve: a merge, a sent mail, a public comment, a payment.
- For a mail that a person must approve, bind the send or the save to an action of the form. Trebi then does it on the answer ("Let Trebi do the action").
- Ask when the job cannot continue without a fact that only a person has.
- A command step of a step job cannot open a request: the call fails with `step_cannot_ask`. Put an ask step before it (`trebi guide step-jobs`, "Ask a person").
- Do not ask for a thing that the job can decide alone. Every request stops the work until a person answers.

## One request for each turn

The `create` calls of one turn join one request. The first call opens the request. Each next call adds its forms while the request is pending. A request holds at most 10 forms. The person answers all forms together, so ask everything that the next step needs in the same turn. A chain limit request from Trebi is separate.

## Which type

| Type | Use | Payload |
|---|---|---|
| `confirm` | One action: merge PR #42, send this mail | none |
| `review` | A draft the person can change | `draft{format, text}`, `actions[]` |
| `choose` | One or more of a list | `options[]{id, label, detail, group, draft, calls}`, `multi`, `actions[]` |
| `form` | A few fields | `schema` (flat JSON Schema) |

## Ask from a job

```bash
trebi request create --type review --title "Reply to issue #812" \
  --draft-file out/reply.md --target "GitHub comment on trebi-ai/trebi#812" \
  --report out/triage.html --expires-in 24h
trebi request create --type confirm --title "Merge PR #42"
trebi request create --type choose --title "Which release?" --option v1=v0.14 --option v2=v0.15
trebi request create --type form --title "Ship details" --schema-file form.json
trebi request create --title "Ship the release" --forms-file forms.json
```

The flags make one form. `--forms-file` takes a JSON array of forms with the same fields as the MCP `create` action: `[{"type": "confirm", "title": "Tag v0.15"}, {"type": "choose", "title": "Which notes?", "options": [{"id": "a", "label": "Short"}]}]`.

After `create`, **end your turn**. Do not wait and do not poll. With the pane runtime, print the completion line. Trebi continues the session with the answers.

The answers arrive as one prompt that starts with `[trebi] The person answered request`. It has one fenced JSON block for each form, with `idx` and `decision`. The JSON is the source of truth:

- `approve`: do the action as proposed. For `review`, use your original draft.
- `edit`: use `text` exactly. Do not use your original draft.
- `reject`: do not do the action. Read `note`. Finish, or make a new request.
- `respond`: nothing is approved. Read `message` and continue.
- `choose`: continue with `choices`.
- `submit`: continue with `values`.
- A form with actions: `action` names the action that the person picked, and `results` holds each call with its `status`. Trebi did the action. Do not send or save the mail again ("Let Trebi do the action").
- `expired`: nothing is approved. The person did not answer in time.

## Answer as a person

```bash
trebi request list --status pending
trebi request show <id>
trebi request answer <id> approve --note "Ship it."
trebi request answer <id> edit --text-file reply.md
trebi request answer <id> edit --text-file reply.md --action send
trebi request answer <id> respond --message "Wait for the release notes."
trebi request answer <id> choose --choice v2
trebi request answer <id> choose --choice m1 --choice m2 --edit m2=edit.md --action send
trebi request answer <id> submit --values-file values.json
trebi request answer <id> --answers-file answers.json
trebi request dismiss <id>
```

The decision and its flags answer a request with one form. A request with more forms needs `--answers-file`: a JSON array with one answer for each form, `[{"idx": 0, "decision": "approve"}, {"idx": 1, "decision": "choose", "choices": ["a"]}]`. A form with actions needs `--action`, the id of the action that you pick. `--edit <option>=<file>` gives the changed text of one chosen option of a `choose` form; repeat it for each option that you change. `--answers-file` takes the same two fields as `action` and `edits` on an answer.

A job run cannot answer a request, not even its own. The run page shows the request in its Session tab with the reports and the decision controls. An email reply of `approve` or `reject` also answers a request with one form. A form with actions takes no answer by mail: Trebi replies with the link of the request, so pick the action in Trebi.

## Let Trebi do the action

A `review` form or a `choose` form can carry actions: buttons that each bind one operation call, for example "Save as draft", "Send now", and "Discard". The person changes the text, picks the action, and answers once. Trebi then runs the call with the text that the person saw. Use actions in place of a call that you would make after the answer, for example a Gmail send. The job does not send or save the mail itself: Trebi does it, and no second approval opens. An operation in state `ask` also runs this way, because the answer is the approval.

Actions come through `--forms-file` only. A forms file for one reply, a `review` form:

```json
[
  {"type": "review", "title": "Reply to Scott Lee", "summary": "Class: support question.",
   "draft": {"format": "markdown", "text": "Hi Scott,\n\nTwo things cause this error..."},
   "actions": [
     {"id": "draft", "label": "Save as draft", "default": true,
      "call": {"connection": "gmail", "operation": "reply", "input": {"id": "INBOX:4812", "html": "{{html}}"}}},
     {"id": "send", "label": "Send now", "detail": "Sends at once from your Gmail",
      "call": {"connection": "gmail", "operation": "reply_send", "thread": "RE: Sling CLI - passwords in plain text",
               "input": {"id": "INBOX:4812", "to": ["support@example.com"], "html": "{{html}}"}}},
     {"id": "discard", "label": "Discard"}
   ]}
]
```

```bash
trebi request create --title "Reply to Scott Lee" --forms-file reply-forms.json
```

A forms file for a batch, a `choose` form with `multi`. The `send` action has a pace, so the mails go out one at a time inside a window:

```json
[
  {"type": "choose", "title": "Pick the mails to send", "multi": true,
   "actions": [
     {"id": "send", "label": "Send now", "default": true,
      "pace": {"gap_min": "30s", "gap_max": "90s",
               "window": {"days": ["mon", "tue", "wed", "thu", "fri"], "from": "08:00", "to": "18:00", "time_zone": "America/Sao_Paulo"}}},
     {"id": "draft", "label": "Save as drafts"}
   ],
   "options": [
     {"id": "m1", "label": "Ana Souza", "detail": "ana@example.com", "group": "First mail",
      "draft": {"format": "markdown", "text": "Hi Ana,\n\nI saw your talk..."},
      "calls": {
        "send":  {"connection": "gmail-2", "operation": "send", "input": {"to": ["ana@example.com"], "subject": "Sling and your data team", "html": "{{html}}"}},
        "draft": {"connection": "gmail-2", "operation": "draft", "input": {"to": ["ana@example.com"], "subject": "Sling and your data team", "html": "{{html}}"}}}},
     {"id": "m2", "label": "Bruno Lima", "detail": "bruno@example.com", "group": "Follow-up",
      "draft": {"format": "markdown", "text": "Hi Bruno,\n\nA short follow-up..."},
      "calls": {
        "send":  {"connection": "gmail-2", "operation": "reply_send", "thread": "Sling and your data team", "input": {"id": "SENT:991", "html": "{{html}}"}},
        "draft": {"connection": "gmail-2", "operation": "reply", "input": {"id": "SENT:991", "html": "{{html}}"}}}}
   ]}
]
```

The person picks the mails, changes any of them, and picks one action for all the picks. A mail that the person does not pick gets no call. With a `pace`, Trebi puts the picked mails of that action into one batch. It sends one mail at a time. It waits a random time from `gap_min` to `gap_max` between two mails, and it sends only inside the `window`. With no `pace`, the mails go out one after the other.

Rules of a form with actions:

- The `id` of an action starts with a lower-case letter and continues with lower-case letters, digits, or `_`, at most 32 characters. A form has at most 5 actions. At most one is the `default`; with none, the first action is.
- `pace` on an action is optional. `gap_min` and `gap_max` are durations such as `30s` and `90s`, and `gap_max` defaults to `gap_min`. `window` is optional: `days` are `mon` to `sun`, `from` and `to` are `HH:MM`, and `time_zone` is an IANA zone. With no `time_zone`, Trebi uses the time zone of the user. Give a pace to a batch of mails to people, so the sends do not look like spam.
- A `review` form binds one `call` on each action. An action with no `call` runs nothing. A `choose` form binds the calls on each option: `calls` maps the id of an action to the call of that action for this option, so a first mail can use `send` and a follow-up `reply_send`.
- `detail` on an action is one line under the button (at most 200 characters). `group` on an option is a chip such as "First mail" (at most 40 characters). `thread` on a call is display text, for example the subject of the thread (at most 300 characters). Trebi never gives `group`, `detail`, or `thread` to the operation.
- A string input of a call that is exactly `{{text}}` gets the final text. `{{html}}` gets the final text as HTML. A call with a placeholder needs a draft. Do not put a placeholder in a recipient field.
- Trebi checks each call at `create`: the connection, the access of the run to it, the operation and its state, the input, and the recipients. A failed check returns 400 with the path of the call, for example `forms[0].actions[1].call`. A recipient outside the contacts does not fail the check: the form marks it, and the answer of the person releases the call.
- Only the person picks an action that messages people. The assistant and an email reply get 403 `forbidden`.

What the answer prompt carries: the JSON block of the form has `action` (the action that the person picked), `edits` (the changed text of each changed option), and `results`. `results` has one object for each call, with `status` (`done`, `failed`, `canceled`, or `refused`), `outbox_id`, `batch` (when the action has a pace), and `error`. The decision line says that Trebi did the action. Do not send or save the mail again. Read `results` to know what happened, and name a failed call to the user.

The job waits for the results: the run continues only when the last call ends, also for a batch that takes days. `trebi outbox ls --batch <batch>` lists the mails of a batch with the time of the next one.

Trebi makes one kind of request on its own: the approval of an operation call in state `ask` (`source: operation`). Its form carries the call in `payload.operation`: the recipients, the subject, the text, and the input. One approval allows one call with the same input. Only the person approves a call that messages people, in Trebi. The assistant and an email reply cannot approve it.
