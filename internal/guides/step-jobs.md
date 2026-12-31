---
topic: step-jobs
title: Step jobs
description: Make a job of steps, write a command step, keep only new items, check a value, do the same steps for each item of a list, ask a person between two steps, use a connection, test one step, read a failed try, retry from a step, and keep or undo a change.
---

# Step jobs

A step job is a job with a list of steps in place of a prompt. Trebi runs the steps on this machine, in order. It starts no agent for a command. Use a step job for a fixed list of commands. Use a prompt step only where a person would think. For a job with a prompt, see `trebi guide jobs-and-scheduling`.

## What a step job is

A step job has the top-level `steps:` key in `JOB.md`. It has no prompt and no `harness:`. The body of the file is notes for a person.

A step has one of seven types:

| Type | Keys | What it does |
|---|---|---|
| command | `run` | runs a command on this machine |
| check | `match`, or `run` and `match` | looks at a value, or runs a command; the run goes on when `match` is true, else the run is `skipped` |
| prompt | `prompt` or `prompt_file` | starts a child run of the agent of the job and waits for its outputs |
| job | `job` | starts a job of the workspace and waits for its outputs |
| ask | `ask` | asks a person, and the run waits for the answer |
| action | `connection` and `action` | does one action of a connection, sends a message, or uses a table of the job (`connection: records`), with no agent and no command |
| each | `for_each` and `steps` | does the same steps for each item of a list, one item after the other |

A step can declare `outputs:`. A later step reads them as `steps.<id>.<field>` in `inputs:`, in `if:`, and in `{{ }}`. A step reads also the inputs of the job (`inputs.<name>`), and `run.id`, `run.date`, and `run.job`. A step reads only the steps before it.

When a step fails, the run stops. Trebi then wakes the owner agent one time. This is the default of the job (`on_fail: agent`). The message names the failed step and holds the end of its log and of its printed output. Set `on_fail: alert` on the job to get only an alert in the Inbox. A step with `on_fail: continue` does not stop the run.

## Make a step job

```bash
trebi job create error-triage --agent watchtower --steps --every 1h
trebi job step list error-triage
```

`--steps` makes a job that runs steps. It takes no `--prompt`, `--harness`, or `--file`. A new step job has no step. Add one before the first run: the job does not run until it has a step.

## Add steps

```bash
trebi job step add error-triage errors --name "Get new errors" --run "./errors.sh" --output rows=integer --retry 3 --retry-delay 30s
trebi job step add error-triage triage --prompt-file triage.md --output severity=one-of:none,low,high --output title=line --output summary=text --required severity,title
trebi job step add error-triage ticket --job open-ticket --input title=steps.triage.title --if 'steps.triage.severity == "high"'
trebi job step add error-triage any --check "./errors.sh count" --match "parseInt(event.stdout, 10) > 0" --after errors
```

The first example is a command step. It tries three times, 30 seconds apart. `--output name=type` declares a field that the command gives. The types are `string`, `number`, `integer`, `boolean`, `list`, `line`, `text`, and `one-of:a,b,c`.

The second example is a prompt step. The agent of the job reads `triage.md` and gives three outputs. `--required` names the outputs that must have a value.

The third example is a job step. It calls the job `open-ticket` and gives it the title of the triage step. Its `if:` reads the severity of that step. A job of another agent of the workspace takes its full name (`--job <agent>/<job>`). That job runs as its own agent.

The fourth example is a check step. `match` reads `event.exit`, `event.stdout`, `event.stderr`, and `event.lines`. A bare name such as `exit` is an error. When the match is false, the run ends as `skipped`. To look at a value of an earlier step, use `--match` with no `--check` (see "Keep only new items"). `--after` puts the step after the step `errors`. With no position, the step goes last.

### Keep only new items

This job gets a list, keeps the items that it did not handle before, and stops when there is nothing to do. It starts no agent for that.

```bash
trebi job step add error-triage get --run "./errors.sh" --output rows=list --required rows
trebi job step add error-triage keep --connection records --action keep_new --input table=error_alerts --input items=steps.get.rows --input 'key=["id"]'
trebi job step add error-triage any --match "steps.keep.count > 0"
trebi job step add error-triage work --run "./handle.sh" --input rows=steps.keep.items --output last=string --required last
trebi job step add error-triage save --connection records --action save --input table=error_alerts --input 'key=["id"]' --input 'values={"id":"steps.work.last"}'
trebi job step add error-triage tidy --run "./tidy.sh" --if "always()"
```

```yaml
steps:
  - id: get
    run: ./errors.sh
    outputs:
      rows: {type: list, required: true}
  - id: keep
    connection: records
    action: keep_new
    inputs: {table: error_alerts, items: steps.get.rows, key: [id]}
  - id: any
    match: steps.keep.count > 0
  - id: work
    run: ./handle.sh
    inputs: {rows: steps.keep.items}
    outputs:
      last: {type: string, required: true}
  - id: save
    connection: records
    action: save
    inputs:
      table: error_alerts
      key: [id]
      values: {id: steps.work.last}
  - id: tidy
    if: always()
    run: ./tidy.sh
```

**A list.** An output of the type `list` holds a JSON list of objects, texts, or numbers. An empty list is a value. `steps.get.rows.count` is the number of items, in `if:`, in `match:`, in `inputs:`, and in `{{ }}`. A job input cannot be a list. Ids must be text: a whole number above 2^53 loses digits.

**Records.** `records` is a built-in connection. It needs no entry in `connectors:`. The table belongs to the job, and `trebi state` shows its rows.

| Action | Inputs | Gives |
|---|---|---|
| `keep_new` | `table`, `items`, `key`, `again_after`, `owner` | `items`, `count`, `total` |
| `find` | `table`, `where`, `since`, `limit`, `owner` | `items`, `count` |
| `save` | `table`, `key`, `values` | – |

- `keep_new` gives the items that the table does not have, in the same order. Two equal items count one time. It writes nothing, so save each item after its work. `key` lists the columns that make two items the same. A list of texts or numbers needs no `key`. With `again_after: 6h`, an item is new again 6 hours after its row was saved.
- `find` gives the rows, the newest first. `where` is a map of a column to its value. `since` takes a time such as `24h`. `limit` is 50, and 500 at most.
- `save` writes one row with the time of now, and replaces the row with the same key. Each name in `key` must be in `values`. Use the same `key` in `keep_new` and `save`.
- `owner` reads the table of another owner: the name of the agent of the job, or `<agent>/<job>` for a job of the same agent. A step writes only to the tables of its own job.
- A records step has fixed outputs. It takes no `outputs:`.

**A check on a value.** A step with `match:` and no command reads the steps before it, with the same rules as `if:`. It starts no process and has one try. When the match is false, the run ends as `skipped`, with no alert.

### Do the same steps for each item

This step runs its own steps one time for each item of a list. When the work on one item fails, the run goes on with the next item, and a retry does only the failed items.

```yaml
  - id: each
    name: Handle each problem
    for_each: steps.keep.items
    label: "{{ item.org }}"
    max: 20
    on_item_fail: continue
    steps:
      - id: cause
        prompt: "Find the cause of {{ item.error }}."
        outputs:
          side: {type: string, enum: [platform, customer]}
          text: {type: string, required: true}
      - id: tell
        connection: notify
        action: send
        inputs: {title: "A problem at {{ item.org }}", text: steps.cause.text, urgent: true}
      - id: remember
        connection: records
        action: save
        inputs: {table: error_alerts, key: [org, error], values: {org: item.org, error: item.error, side: steps.cause.side}}
```

```bash
trebi job step add error-triage each --for-each steps.keep.items --label "{{ item.org }}" --max 20 --steps '[{"id":"cause","run":"./cause.sh {{ item.error }}","outputs":{"text":{"type":"string"}}}]'
trebi job step add error-triage remember --connection records --action save --input table=error_alerts --input 'key=["error"]' --input 'values={"error":"item.error"}' --in each
trebi job step move error-triage tidy --in each --first
```

- `for_each` is a list of an earlier step (`steps.<id>.<list>`), or `run.events`: the events that started the run. A run with no event has an empty list. An empty list is no error.
- A step in it reads `item.<field>`, or `item` for a list of plain values. It also reads the steps before the loop, and the earlier steps of the same item. An event has the fields `event_id`, `connector`, `received_at`, `sender`, `room`, `room_name`, `thread`, `text`, `summary`, `vars`, and `raw`.
- `label` names an item in the run. With no `label`, the name is "Item 1".
- `max` is the most items that one run takes, 1 to 500. The default is 50. The run says how many items it left out.
- A failed step ends its item. A step with `on_fail: continue` goes on in the item. A false check ends the item as skipped. `on_item_fail: stop` does not start the next items after a failed item.
- The loop fails when an item failed, with the text "1 of 3 items failed". Add `on_fail: continue` to the loop to let the run go on.
- The loop gives `done` and `failed` (the numbers of items) and `results`: one `{name, state, outputs}` for each item. A later step reads `steps.each.results`, and not a step in the loop.
- When a step in the loop needs a login, the loop stops there. Each next item would fail with the same missing login.
- A loop holds no other loop and no ask step. An action in the state `ask` works: each item asks for its own approval, and the question names the item.

Save each item as the last step of the loop, as `remember` does. Then an item that fails is not saved, and the next run finds it again. A save after the loop does not know which items worked.

### A last step that always runs

A run can stop early. After a failure, only the steps whose `if:` calls `failed()` or `always()` run. After a false check, or a Reject that no later step reads, only the steps whose `if:` calls `always()` run. The last step does not change the end of the run: `failed` stays `failed`, and `skipped` stays `skipped`. When the last step itself fails, the run is `failed`.

### Repair a step that fails

`repairs: <step>` names an earlier step with `on_fail: continue`. The repair runs only when that step fails after all its tries. It takes no `if:`.

```yaml
  - id: get
    run: ./errors.sh
    on_fail: continue
    outputs:
      rows: {type: list, required: true}
  - id: get_again
    repairs: get
    prompt: Read the error page and give the rows.
    outputs:
      rows: {type: list, required: true}
```

The repair gives each required output of the first step with the same type. A later step reads `steps.get.rows` in the two cases. `steps.get.status` stays `failed`. When the repair fails too, the run stops there.

### Ask a person

An ask step puts an approval between two steps. It sends a question to the Inbox and to the phone, and the run waits there. After the answer, the same run goes on at the next step. No step runs two times. Requests are a Pro feature: with no plan, the run fails before its first step.

```bash
trebi job step add error-triage ask --ask "Open an issue for this error?" --input title=steps.triage.title --input summary=steps.triage.summary --after triage
trebi job step add error-triage where --ask "Which project gets the issue?" --option Web --option API --timeout 2h
trebi job step add error-triage words --ask "What does the issue say?" --answer text --no-answer reject
```

| Key | Meaning |
|---|---|
| `ask` | The question. `{{ }}` works as in a prompt. |
| `options` | 2 to 50 texts, or the list of an earlier step (`steps.<id>.<list>`). The person picks one. |
| `answer: text` | The person types a text. With no `options` and no `answer`, the person approves or rejects. |
| `items` | The list of an earlier step, with at most 200 items. The person approves or rejects each item. |
| `label` | The name of an item, for example `"{{ item.org }}"`. With no label, a text item shows its text, and another item shows its number. |
| `fields` | The texts that the person can change. An entry is a name, or a mapping with `name`, `label`, and `multiline`. |
| `inputs` | The values that show with the question, in order and with no labels. |
| `timeout` | The longest wait. The default is `24h`. |
| `no_answer` | `stop` (default) ends the run as failed. `reject` goes on as if the answer is Reject. |
| `while_waiting` | `hold` (default) or `release`. `release` lets the next runs of the job start while this run waits. |

The step gives two outputs. `answer` is `approve`, the option, or the text. After a Reject, it is `reject`. `note` is the note of the person. An ask step takes no `outputs`, no `retry`, and no `on_fail: continue`.

After a Reject, only a step whose `if:` reads `steps.<ask step>.` or calls `always()` runs, or a step that reads `steps.<ask step>.rejected`. When no later step reads the answer, the run ends as `skipped` with the end reason `check`, also when a step with `always()` ran. It sends no alert and wakes no agent. A plain `runs retry` of that run starts again at the first step and asks again. `runs retry --from <step>` does not pass a Reject. Start from the ask step or from a step before it.

```yaml
  - id: ask
    ask: Open an issue for this error?
    inputs: {title: steps.triage.title}
  - id: ticket
    run: ./ticket.sh
  - id: tell
    if: steps.ask.answer == "reject"
    run: ./tell.sh "No issue"
```

One question can hold a list. The person approves, changes, or rejects each item in one place:

```yaml
  - id: review
    ask: Which leads do we contact?
    items: steps.new.items
    label: "{{ item.org }}"
    fields:
      - {name: draft, label: Message, multiline: true}
    no_answer: reject
    while_waiting: release
  - id: send
    run: ./send.sh
    inputs: {leads: steps.review.approved}
```

The outputs are `approved` and `rejected`, which are lists of the items, and `note`. An approved item has the changed texts. A text that the person does not change keeps its value.

- The person sees each field of an item, also a list or an object. Only the texts in `fields` can change. When the values of all items are longer than 1 MiB, the step fails and asks nothing.
- With `no_answer: stop`, each item needs an answer before the person can submit. With `no_answer: reject`, an item with no answer counts as rejected.
- With no answer in time, `stop` fails the step, and `reject` puts all items in `rejected`.
- An empty list asks nothing. The step ends with the end reason `no_items` and two empty lists, and the run goes on. Put `if: steps.review.approved.count > 0` on the steps that need an item.
- When the person rejects all items, the answer is a Reject.
- More than 200 items, or a field that is not a text, a number, or a boolean, fails the step.
- A mail reply cannot answer items. The mail has the link of the request.

`fields` with no `items` shows one draft to edit. Each field starts with the input of the same name. The outputs are `answer`, `note`, and each field. After a Reject, the fields are not there.

```yaml
  - id: check
    ask: Send this reply?
    inputs: {text: steps.write.text}
    fields: [text]
```

The same from the command line:

```bash
trebi job step add leads review --ask "Which leads do we contact?" --items steps.new.items --label "{{ item.org }}" --long-field draft=Message --no-answer reject --while-waiting release
trebi request answer <id> submit --values-file answer.json
```

`answer.json` has the items by their position, for example `{"0": {"decision": "approve", "fields": {"draft": "Hello"}}, "1": {"decision": "reject"}}`.

`while_waiting: release` has two limits:

- After the answer, the run counts again and goes on at once. It can overlap another run of the job.
- `keep_new` does not save. The next run can ask about the same items again, unless the job saves them before the ask step.

The wait does not count in the time limit of the run. It goes on through a restart of Trebi. A start of the same job while a run waits follows `session.if_running`. The default `queue` can collect many starts behind one question. For a job that asks and runs often, set `session.if_running: skip`, or set `while_waiting: release` on the ask step.

Use an ask step for each approval. A command step cannot ask: `trebi request create`, an action that needs an approval, and a request for a secret fail with the error `step_cannot_ask`.

### Do an action of a connection

An action step does one action of a connection of the job or its agent. `trebi connector operations <connection>` lists the actions and their fields. A channel connection and `email` also have the action `send`.

```bash
trebi job step add error-triage ticket --connection github --action create_issue --input repository=acme/api --input title=steps.triage.title --input 'labels=["bug","steps.triage.severity"]' --output number=integer
trebi job step add error-triage tell --connection email --action send --input to=sam@example.com --input "subject=New error" --input 'text={{ steps.triage.summary }}'
```

```yaml
  - id: ticket
    connection: github
    action: create_issue
    inputs:
      repository: acme/api
      title: steps.triage.title
      labels: [bug, steps.triage.severity]
    outputs:
      number: {type: integer}
```

`inputs:` are the fields of the action. A field can be a list or a flat map, in each step type. A reference in a list or a map keeps its type, and `{{ }}` gives text. `--input` reads a value that starts with `[` or `{` as JSON for this step type only. The fields of `send` are:

| Field | Channel | Email |
|---|---|---|
| `to` | the id of a room | one or more addresses; required |
| `person` | the id of a person, in place of `to` | – |
| `subject` | – | text; required |
| `text` | text; `text` or `attachments` is required | Markdown; required |
| `format` | a text format of the connection | – |
| `attachments` | files of the workspace | files of the workspace |

The result is one JSON object. `outputs:` picks the fields that a later step reads. When the program gives a JSON list, the result is `items`, `text`, and `count`. When it gives another text, the result is `text` and `count`. A `send` gives `sent`, `held`, `outbox_id`, `message_id`, and `inbox_id`. Do not give an output the name `status` or `exit`: the values of the step with these names hide it.

- **Approval.** An action in the state `ask` waits for a person, as an ask step does, for 24 hours at most. After the approval, Trebi does the action one time. A Reject or no answer fails the step. An action in the state `off` fails the step.
- **Contacts.** The contact rule of the agent applies to each message. When Trebi holds a message for a person, the step ends `ok` with "Held for a person", and the run goes on. The step then gives `held`. When the rule refuses the recipient, the step fails.
- **Retry.** A `send` never makes a second message in the same run: a retry sends the same message. A new run (`runs retry --from <step>`) sends a new one. Another action that changes data gets no other try when its end is not known, for example at a time limit. Look at the connection before you retry. An action with `retry:` gets another try only after a clear failure.
- **Time limit.** The default `timeout` is 10 minutes. The wait for a person does not count.
- **Restart.** After a restart of Trebi, a wait, a read, and a `send` go on. Another action ends as `lost`, because it can be done already.

#### Call a tool of an MCP server

The tools of an MCP connection are actions too. `trebi connector operations <connection> --inspect` asks the server for its tools and their fields.

```bash
trebi job step add error-triage failures --connection warehouse --action database --input action=query --input 'input={"query":"SELECT org, error FROM failures"}' --output rows=list
```

```yaml
  - id: failures
    connection: warehouse
    action: database
    inputs:
      action: query
      input:
        query: SELECT org, error FROM failures
    outputs:
      rows: {type: list}
    retry: {attempts: 3}
```

The state of the tool (`on`, `ask`, `off`) applies, as it does for an agent. The approval request shows all the inputs. The result is the structured result of the tool. A tool that gives only text gives a JSON object, `items`, or `text`, as a program does. Each call opens its own session with the server.

| End of the call | What Trebi does |
|---|---|
| The tool gives a result | The step is `ok` |
| The tool gives an error, or the call did not go out | The step tries again, if it has tries left |
| The end is not known, and the tool says that it only reads | The step tries again, if it has tries left |
| The end is not known, and the tool can change data | The step fails, with no other try |

#### Notify me

`notify` is a built-in connection. Its action `send` notifies the people of the job, by their notification settings. It needs no entry in `connections:`.

```yaml
  - id: news
    connection: notify
    action: send
    inputs:
      title: steps.triage.title
      text: steps.triage.summary
      urgent: true
```

`title` is one line of 120 characters at most. `text` is Markdown. `urgent: true` notifies now; without it, the news goes into the daily email. The step gives `sent` and `ids`. A retry of the step does not notify two times in the same run.

### Read a page behind a login

The connection `browser` runs a script on a page in the browser where the user is logged in. It opens the page in a new tab, and closes that tab at the end.

```yaml
  - id: orders
    connection: browser
    action: run_script
    inputs:
      url: https://shop.example.com/orders
      values: {state: open}
      script: |
        if (document.querySelector("form.login")) loginNeeded();
        return [...document.querySelectorAll(".order")]
          .filter(o => o.dataset.state === values.state)
          .map(o => ({id: o.id, text: o.innerText}));
    outputs:
      items: {type: list}
      count: {type: integer}
```

- A list gives `items` and `count`. An object gives its fields. Another value gives `value`.
- Put each value of the run in `values`. The script reads it as `values.<name>`. `script` takes no `{{ }}` and no reference, because the text would run as code.
- `loginNeeded()` stops the script when the page asks for a login. The step then ends with the reason `login` and gets no other try. The owner gets a notice that names the site, and Trebi wakes no agent. After the login, use `trebi runs retry <run>`.
- A script can click and send, so a script whose end is not known gets no other try, also with `retry`. This is the case when the page changes, the tab or the browser closes, the result is not JSON, or the limit of 120 seconds ends. The program then exits with 76. An error that the script throws follows `retry`.

### A bad reference

Trebi checks each write to the steps. A step can read only the outputs that an earlier step declares, and the inputs of the job. The daemon refuses a bad reference, and the file does not change:

```text
error: steps.ticket.if: step ticket: a value from step triage that it does not give (cost)
```

Read the path first: `steps.<step>.<key>`. Then read the message: it names the step and the field. To see what a step gives, use `job step show`.

## Change, move and remove

```bash
trebi job step list error-triage
trebi job step show error-triage upload
trebi job step set error-triage upload timeout=5m retry.on_exit=1,75 --note "R2 resets at 400 MiB"
trebi job step move error-triage ticket --after triage
trebi job step remove error-triage old --force
```

`job step set` changes only the keys that you name. The other keys and the comments of the step stay. An empty value or `null` removes a key. A dotted key changes one part of a block: `retry.attempts`, `retry.delay`, `retry.backoff`, `retry.on_exit`, `inputs.<name>`, and `env.<name>`.

`--if-match <hash>` writes only when the file did not change. `job step list --json` gives the hash.

`job step remove` needs `--force`. Ask the person first. In a run, the daemon asks for no confirm. Ask the person all the same. `rm` is an alias of `remove`. When a later step reads a value of the step, the daemon refuses the write.

A job that follows a template refuses each write to its steps. Unlink it first with `job unlink`.

## Make a prompt step into its own job

```bash
trebi job step extract error-triage triage --to pick-worst-error
```

The new job is in the same agent and the same folder as the source job. It gets the prompt, the outputs, and the settings of the step. Each value that the prompt took from an earlier step or from an input of the job becomes an input of the new job. The step keeps its id. It becomes a Job step that calls the new job, so the later steps do not change. An undo of this change puts the Prompt step back. The new job stays.

## Write a command step

A command step gets its input on stdin and gives its outputs on stdout. Its log goes to stderr.

1. stdin holds one JSON object with the inputs of the step. This is so only when the step has `inputs:`.
2. stdout holds one JSON object with the outputs of the step. This is so only when the step has `outputs:`. Do not print other text there. Trebi keeps a copy of the printed output of each try. A key that the step does not declare is dropped, and a line in the log of the try says so. With `extract:`, Trebi reads plain text.
3. stderr is the log of the try. Put progress and debug lines there.
4. Exit code 0 is a pass. Another code is a failure. `retry.on_exit` names the codes that get another try. `allow_exit` names the codes that count as a pass. A printed output that does not fit the outputs fails the step with no retry.
5. Trebi quotes each `{{ }}` value in `run:` as one word. Do not put single quotes around it: that is an error.
6. `{{ secrets.NAME }}` becomes the environment key `TREBI_SECRET_NAME`. That key holds the secret. The value is never text in the command.
7. Text that a person or an agent wrote (a title, a summary, a message) goes in through stdin. It never goes in the command line.
8. Make a command idempotent when you can. A retry from a step runs it again.

A shell step:

```sh
#!/bin/sh
set -eu
input=$(cat)                                  # one JSON object when the step has inputs
echo "input: $input" >&2                      # the log of the try
count=$(./errors.sh count) || exit 3
printf '{"rows": %s}\n' "$count"              # the outputs
```

A Python step:

```python
import json
import sys

inputs = json.load(sys.stdin)                                     # the inputs of the step
print("bucket", inputs["bucket"], file=sys.stderr)                # the log of the try
rows = read_errors(inputs["bucket"])
json.dump({"rows": len(rows), "first": rows[0] if rows else ""}, sys.stdout)  # the outputs
```

### Use a connection

For one action or one message, use an action step (see "Do an action of a connection"). A command step and a check step have the connections of the job: those of the kit of the owner agent, and those of the `connectors:` list of `JOB.md`. They get the programs, the login, and the send mode of each connection, as an agent run of the job does. A command can call them:

```yaml
connectors: [slack]
steps:
  - id: tell
    run: trebi channel send --via slack --to '#ops' --text "$(./report.sh)"
```

An `env:` of the job or of the step wins over the environment of a connection. Trebi hides the secrets of a connection in the log and in the printed output. A connection with no login ends the run before its first step, with the end reason `connector_login`. Log in, then use `trebi runs retry <run>`.

When a step uses a connection that the job does not have, Trebi refuses the call. The step then ends with the reason `access` and the text "This job has no access to Slack.", and it gets no other try. Add the connection to `connectors:` of the job, then retry from the step. A command that handles the refusal and exits 0 passes.

## Test one step

```bash
trebi job step test error-triage ticket --from-run <run> --show
trebi job step test error-triage ticket --from-run <run>
trebi job step test error-triage ticket --input steps.triage.severity=high --input steps.triage.title="Disk almost full"
trebi job step test error-triage ticket --run-earlier
trebi runs list --role test
```

A test runs one saved step. There is no draft: apply your change to the step first. `--show` prints what the step starts with and runs nothing. Use it first.

The values of the step come from one of three sources:

- The values that you give with `--input`. A key is an input name of the step, a full reference `steps.<id>.<field>`, `item.<field>` for a step in a loop, or an input name of the job. A value for `steps.<id>.<field>` must fit the type of that output.
- The rows of a past run of the job, with `--from-run`.
- The steps before the step. They run first with `--run-earlier`.

Give `--from-run` or `--run-earlier`, not both. When a value has no source, the command names it and exits. Give the value with `--input`.

**A test runs the step for real.** A step that sends mail or writes a file does so in a test too.

A test is a run with the role `test`. It is not in the run counts, it sends no alert, and it wakes no agent. Its cost stays on the job. Trebi keeps the newest 20 tests of each job. A paused job can be tested. The step runs also when its `if:` is false. The first line of its log says so.

A test of a loop runs its first item only. A test of a step in a loop runs that step for one item: the first, or the one that `--item` names in the run of `--from-run`. A test has no events, so a loop over `run.events` needs `--from-run` or `--input item.<field>=<value>`.

A test of an action step does the action for real. `--show` says whether the action changes data and whether it is `on`, `ask`, or `off`.

A test of an ask step sends you the question. Its title starts with "Test: ", and it waits 10 minutes at most.

## Run and follow

```bash
trebi job run error-triage --follow
trebi job run error-triage --skip-checks
```

`--follow` prints one line for each step when the step ends, then the result line:

```text
run 01J8Z9K2M4QX7T3V5W7Y9ZABC started · 3 steps
✓ 1 errors Get new errors 2s
✓ 2 triage 41s
✕ 3 upload Upload try 1 of 3 failed
```

When an ask step waits, `--follow` prints a line with the request, for example `… 2 ask waits for you: trebi request show <id>`. `runs show` prints the same line.

`--skip-checks` starts a run that passes the check steps ("Run anyway"). Each check step is then `skipped` with the end reason `bypass`.

## Read a failed run

```bash
trebi runs steps <run>
trebi runs logs <run> --step upload --try 2
trebi runs logs <run> --step upload --try 2 --output
trebi runs logs <run> --step upload --follow
trebi runs steps <run> --item 3
trebi runs logs <run> --step cause@3
```

A loop step has one line for each item. `--item 3` lists the steps of item 3, and `cause@3` is the step `cause` of item 3.

`runs steps` lists each step with its status and its tries. A try holds its exit code, its end reason, its error, and the start of its printed output. The end reasons of a try are `exit`, `timeout`, `output`, `match`, `spawn`, `lost`, `kill`, `no_match`, `if`, `bypass`, `child`, `access`, `login`, `answered`, `rejected`, `no_answer`, `no_items`, and `items`. `items` is of a loop with a failed item. The four before it are of an ask step. `answered`, `rejected`, and `no_answer` are also of an action step that needs an approval. With `login`, a person must log in (see "Read a page behind a login"). With `access`, `refused` names the connection that the job does not have.

`runs logs --step` prints the log of one try. `--try 2` selects the second try. With no `--try`, you get the last try. `--output` prints the printed output in place of the log. `--follow` prints each new line until the run ends.

## Retry from a step

```bash
trebi runs retry <run> --from upload
trebi runs retry <run>
```

The steps before `upload` do not run again. The new run copies their final rows (status `copied`) and their outputs. The step `upload` and the steps after it run with the current job file. With no `--from`, a failed step run starts again at the step that failed. "Run from here" in the UI does the same on the newest run that reached the step.

A retry at a loop does only the items that did not end well: `trebi runs retry <run> --from each`. It copies each item that is done or skipped and that has the same value in the new list. A failed item goes on at its failed step. An action of a failed item with an unknown end runs again, so it can happen two times. When the loop ended well, all items run again. A retry cannot start at a step in a loop.

## Changes by agents

Each write to the steps by an agent or by the assistant is live at once. Trebi keeps a record of it: who made the change, the note, the difference of the file, and the first run after the change (the check run). The job page shows an open change on its step. A person keeps the change or undoes it. A change by an agent sends no alert.

```bash
trebi job step changes error-triage
trebi job step undo error-triage latest
trebi job step keep error-triage latest
```

`changes` lists the changes, newest first, with their check run. `--status kept` and `--status all` filter the list. `undo` puts the whole file back as it was before the change. When the job changed after it, the command fails and names the changes to undo first. `keep` closes the change. A person and the assistant can keep and undo. An agent can undo only its own change, and it cannot keep a change. `job set` and `job patch` on a step job make a change record too.

## Fix a failed step as an agent

When Trebi sends you a failed step, do these steps in order:

```bash
trebi runs steps <run>
trebi runs logs <run> --step upload
trebi job step set error-triage upload timeout=10m --note "The upload of R2 needs more time"
trebi job step test error-triage upload --from-run <run>
trebi runs retry <run> --from upload
```

1. Read the steps of the run. Find the failed step and its try.
2. Read the log of the failed try. The message that you got holds the end of it.
3. Change one step with `job step set`. Give a `--note` that says why.
4. Test the step with `job step test --from-run <failed run>`. A test runs for real.
5. Start again at the step with `runs retry --from`.

Use the step commands, not `job set`. They change one step and keep the rest of the file. Each change is live at once, and the person sees it with Keep and Undo.
