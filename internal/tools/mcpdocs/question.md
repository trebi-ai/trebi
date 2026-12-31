# question

Question operations: record a question that you sent to a person in a chat, ask a person of another chat, find a question later, and record its answer. Use a question when you need the answer in a later run. Trebi links a reply that quotes the question message, shows the open questions of a chat when an agent wakes there, and lists the questions of a job in its prompt.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message"}}` unchanged, with `isError: true`.

In a run, a question belongs to the job or agent of the run. Do not set `owner` or `workspace` in a run. The assistant asks for itself in its own conversation, so it can also leave them out. A person outside a run names the owner, the workspace, and the chat.

A run reads only the questions of its own family: its agent and the jobs of that agent. It reads a question only when the people of the chat of the question may read the chat of the run. A person and the assistant read all questions.

To ask a person who is not in your chat, call `ask` with `to` and send no message of your own. Trebi sends the question on the channels of that person. An answer from another chat or from the app comes back to the chat that asked as a message, one time.

The agent that reads the reply in the chat records it with `answer`. A job that asked finds the answer later with `list` or `show`, or in the `## Your questions` block of its prompt. The person can also answer in the app. An open question is an Inbox item of the people it waits for. A reply in the chat alone does not close the question and its item: record the answer with `answer`. Record an answer once; the second `answer` gives `conflict` with the reason `closed`.

A question has `id`, `owner`, `place` (`instance`, `room`), `place_name`, `subject`, `item`, `text`, `to`, `status` (`open`, `answered`, `closed`, `expired`), `answer`, `answered_by`, `close_reason`, `replied_at` (a reply quotes it), `messages` (the ask and remind messages), `asked_at`, `expires_at`, `closed_at`, and `revision`.

## Actions

### list
List the questions newest first. The reply is `{"questions": [question, …], "next_cursor"?}`.
- `owner` (string, optional): in a run, `self` for the questions of this job or agent. Outside a run, a job or agent name, or `assistant`: the questions of its family.
- `job` (string, optional): outside a run, only the questions of this job of the owner.
- `status` (string, optional): comma list: `open`, `answered`, `closed`, `expired`.
- `room` (string, optional): only the questions of one chat: `<connection>/<room id>` or `ui/<conversation id>`.
- `subject` (string, optional): only the questions with this subject.
- `due` (boolean, optional): only the open questions with no reply and no reminder for the time `age`.
- `age` (string, optional): the age of a due question, for example `6h` (default) or `1d`.
- `limit` (number, optional): rows per page, default 50, at most 200.
- `cursor` (string, optional): `next_cursor` of the previous page.
- `workspace` (string, optional): outside a run, the workspace id or name.

### show
Show one question. A question that you cannot read gives `not_found`.
- `id` (string, required): a `qs_` id.

### ask
Ask a person of another chat with `to`, or record a question after you send its message in your chat. The reply is the question, with its `id`. When an open question has the same subject, or the subject got an answer in the last 30 days, the reply is `conflict` with `details.reason` (`asked` or `answered`) and `details.existing`. Use the existing question, or set `again`.
- `text` (string, required): the question, as you asked it.
- `subject` (string, optional): your key of the question, for example a payment stem. It finds the question again and stops a second ask.
- `item` (number, optional): the item number in a message with more than one question.
- `to` (string, optional): a person of the workspace, by name. Trebi sends the question to a person who is not in the chat. Default: the people of the thread. A name that the workspace does not hold gives `validation`, and the message lists the people.
- `via` (string, optional): the connection of the chat. Default: the chat of the run or of the assistant.
- `room` (string, optional): the room id of the chat. Set it with `via`.
- `thread` (string, optional): the thread id in the chat.
- `message` (string, optional): the id of the message that asks. A reply that quotes it links to the question.
- `expires` (string, optional): time until the question expires: default `7d`, at most `30d`.
- `urgent` (boolean, optional): you mark the question urgent. An urgent item reaches the person in their quiet hours with a sound.
- `due` (string, optional): the time by which you need the answer: a length such as `2h`, or an RFC 3339 time such as `2026-12-20T18:00:00Z`. A time that passed gives `validation` with the field `due`. When the answer is due in less than two hours, the item is urgent for a person with the rule "a deadline" on.
- `again` (boolean, optional): ask a subject that is open or answered once more.
- `owner` (string, optional): outside a run, the job or agent name, or `assistant`. The default for the assistant is `assistant`.
- `workspace` (string, optional): outside a run, the workspace id or name of the owner.

### answer
Record the answer of an open question. Trebi also writes a `decided` journal row with the answer. The reply is the question.
- `id` (string, required): a `qs_` id.
- `text` (string, required): the answer.
- `by` (string, optional): who answered. Default: the job or agent of the run, the person of the phone, or `admins` for a person at the UI.
- `revision` (number, optional): give `precondition_failed` when the question changed after this revision.

### close
Close an open question that is no longer needed. The reply is the question.
- `id` (string, required): a `qs_` id.
- `reason` (string, optional): why the question is closed.
- `revision` (number, optional): give `precondition_failed` when the question changed after this revision.

### remind
Record a reminder that you sent for an open question. A reply that quotes the reminder also links to the question. The reply is the question.
- `id` (string, required): a `qs_` id.
- `message` (string, optional): the id of the reminder message.

## Related guides

`agents`, `jobs-and-scheduling`
