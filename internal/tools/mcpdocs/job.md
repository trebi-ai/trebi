# job

Job operations: define, inspect, and drive scheduled agent work.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message"}}` unchanged, with `isError: true`.

A launch blocks until the queue accepts the run. Poll the `run` tool for status.

A job name is `<agent>/<job>`, for example `cmo/weekly`. A job outside the agent layout has the name `/` plus its folder, for example `/reports/digest`. Pass the full name in every `name` field.

A job definition carries YAML front matter. The `harness` field names the agent
tool that runs it. A job with no `harness` uses the harness of its agent, then
the daemon `defaults.command`. Leave it out unless the job needs another harness
than its agent. Set it only to a harness that the `harness` tool `list` action
reports with `auth_ok: true`. A run on a harness that cannot log in starts and
then ends with `session_gone`.

`harness` is a plain name or a mapping with a per-job model and effort override:

```yaml
harness: claude
# or
harness:
  name: claude
  model: opus
  effort: xhigh
  backup: false
```

`backup: false` keeps the job on its harness when that harness is near a usage
limit. Without it, the job moves to the backup harness of its harness (see the
`harness` tool, `patch`, `backup`). It falls through to the agent value, then
to `true`.

`model` and `effort` fall through to the agent `model` and `effort` when the job
and its agent use the same harness, then to `tools.<harness>.model|effort` in
`config.yaml` (set with the `config` tool). They are passed as launch flags for
that one session, never written to the vendor's own config file.

`artifacts` lists files of the working folder that Trebi saves as artifact versions at the end of a complete run. A run that saved the name itself with the `artifact` tool keeps its own version. A missing file sets the outcome note and opens an inbox item; the run status does not change.

```yaml
artifacts:
  - path: report.html          # relative to the working folder, required
    name: weekly-sales         # default: the file name without the extension
    title: Weekly sales report # default: the name
```

`inputs` declares the typed values that a job asks for, in form order. Each `{{name}}` in the prompt gets the value. An input has `type` (`string`, `number`, `integer`, or `boolean`), `label`, `help`, `required`, and `default`. A string input can have `enum` (the choices) and `format: multiline`. A number input can have `min` and `max`.

A route (in `routes/<connection>.yaml`) can set `inputs` (input name to a fixed value or a `{{ }}` template over the event, such as `{{sender}}` or `{{data.subject}}`). A cron or every trigger takes fixed values only. An input that the route does not fill takes the event field of the same name (`data.<name>`), then its default.

```yaml
inputs:
  body: {type: string, label: Email text, format: multiline, required: true}
  tone: {type: string, label: Tone, enum: [friendly, formal, short], default: friendly}
triggers:
  - event: gmail
    types: [mail.received]
    manual: true
  - event: slack
    inputs: {body: '{{text}}', tone: short}
```

A job with `thread: <conversation id>` adds the result of each complete run to that thread. Set it with `patch`.

## Actions

### list
List jobs. Each row carries `last_run_at`, `last_status`, `next_due_at`, `schedules` (`spec` and `timezone` of each schedule),
`tokens_30d` (`input`, `output`, `cache_read`, `cache_creation`, `billed`,
`cached`; the last 30 days), `recent_runs` (the last 14 runs, oldest first, each
with `id`, `status`, `state`, `started_at`, `duration_ms`, and `tokens`), `description`, and `triggers` beside the definition fields. `harness` is the harness
that a run uses, and `harness_source` tells where it comes from: `job`, `agent`,
`template`, or `default`. `link` is `linked`, `unlinked`, or `own`.
A person who is not a machine admin gets the jobs of the workspaces that they administer and the jobs of their agents. For a workspace that they do not administer, each row has only the names, the status, the times, the triggers, and the schedules.
- `workspace` (string, optional): filter by workspace id.
- `q` (string, optional): substring match on the job name.
- `harness` (string, optional): filter by the harness that a run uses.
- `active` (string, optional): `true` keeps active jobs, `false` keeps paused ones.
- `archived` (string, optional): `false` (the default) hides archived jobs, `true` shows only archived jobs, `all` shows both. Each row carries `archived_at`, `archived_with_agent`, and `run_count`. The reply carries `counts` (`current`, `archived`).

### show
Read one job definition. `description` is the description of the job file. `inputs` lists the inputs in form order: `name`, `label`, `help`, `type`, `required`, `default`, `enum`, `format`, `min`, `max`, and `declared` (`false` for a `{{placeholder}}` that the `inputs` block does not declare; it is free text). `outputs` lists the declared outputs in the same form, with no `default`; it is `[]` when the job declares none. `folder_env` describes the `.env` file in the working dir: `found`, `enabled`, `path`, `keys`, `skipped` (`line`, `reason`), `error`, and `overridden` (keys that `env` replaces). It never holds a value. `env_file` is the JOB.md key, or null. `harness`, `model`, and `effort` are the values of the job file. `resolved_harness`, `resolved_model`, and `resolved_effort` are the values that a run uses, and `harness_source`, `model_source`, and `effort_source` tell where each comes from: `job`, `agent`, or `default` (a model or effort of a backup harness has the source `backup`). `backup` is the job file value (`true`, `false`, or null), `resolved_backup` is the value that a run uses, `backup_source` tells where it comes from (`job`, `agent`, or `default`), and `runs_on_now` is `{harness, backup_for}` while a launch goes to a backup, else null. `archived_skills` lists the archived skills that the job asks for (`name`, `ref`, `scope`): the skills of its job and agent scopes, and the global skills that `skills:` names. A run does not use them. `routes` lists the routes that send messages to the job: each has `connection`, `id`, `gets`, `use_for`, `filters`, and `problems`. Change a route with `connector.routing_set`. `triggers` holds the schedules only. `handoff` has `setting` (the `team.handoff` key, or null), `routed` (a route sends messages to the job), and `allowed` (a run of the job may hand work to agents). A job that runs steps has also `connections`: the connections that its steps can use, `{slug, title, from}`. `from` is `agent` (the kit of the owner agent) or `job` (the `connectors` of the job).
- `name` (string, required): job name.
- `workspace` (string, optional): workspace id.

### usage
Read what the last runs of a job used: its skills, its connectors, and its tools. Each item counts the runs that give it and the runs that use it. The response has `job_id`, `runs` (the count of runs that the read covered), `since` (the start of the oldest of them; it is absent when the job has no run), `skills`, `connectors`, `tools`, `basic_tools`, and `hints`. Each list holds one item for each name, the most used first, and is never `null`. `basic_tools` is the count of basic tools that the runs used; they are not in `tools`. An item has `kind`, `name`, `given_runs`, `used_runs`, `calls`, and `coverage`. A skill item adds `ref`, `scope`, `path`, `hash`, and `tool` (the command that the skill is for). A connector item adds `id`, `slug`, and `title`; `name` is the id of the connector. A tool item adds `script_runner`. A hint has `kind`, `item_kind`, `name`, `given_runs`, `used_runs`, `tool`, and `tool_runs`. `kind` is `unused_connector` (the job gives the connector in at least 5 runs, and no run uses it; a connector that the runs of a step job have gets no such hint, because Trebi does not see the programs that a command runs), `unused_skill` (the job gives a Trebi skill in at least 5 runs, and no run reads it), or `skill_rarely_read` (the runs use the tool of the skill in at least 5 runs, and they read the skill in less than 1 of 5 of them; `tool` is the command and `tool_runs` the count of runs that use it). A hint needs at least 5 runs that give the item. Use it to answer "what does this job use" and "which given connector or skill can I remove". An unknown job returns `not_found`.
- `name` (string, required): job name.
- `workspace` (string, optional): workspace id.
- `runs` (number, optional): the count of runs to read, newest first. The default is 30 and the maximum is 200. Another value returns `validation`.

### create
Create one job. Give `prompt` plus a trigger and the daemon composes the front
matter, or give `content` for full control. Do not write YAML by hand when the
structured fields cover the job. Each job belongs to one agent, so give `agent`.
When the workspace has no agent, make one first with `agent.create`. When it has
more than one, ask the user which agent gets the job.
- `name` (string, required): job name.
- `workspace` (string, required): workspace id. The daemon resolves `""` to no workspace and answers 404.
- `prompt` (string, optional): job body; required when `content` is absent.
- `content` (string, optional): full job definition text with front matter; it wins over every structured field.
- `harness` (string, optional): agent tool that runs the job. Leave it out to use the harness of the agent.
- `model` (string, optional): job model override passed as a launch flag.
- `effort` (string, optional): job reasoning-effort override; valid levels depend on the harness.
- `description` (string, optional): description text.
- `cron` (string, optional): cron trigger, for example `0 3 * * *`.
- `every` (string, optional): interval trigger, for example `15m`.
- `inputs` (array, optional): the inputs block in form order. Each entry has `name`, `type`, and optional `label`, `help`, `required`, `default`, `enum`, `format`, `min`, `max`.
- `outputs` (array, optional): the outputs block in form order: the same entries as `inputs`, with no `default`. A prompt run gives these values with `run` `answer`; a step run takes them from its steps.
- `idempotency_key` (string, optional): repeat-safe key; a repeat returns the first job.
- `agent` (string, required): agent name. The job lands in the folder of the agent and the name becomes `<agent>/<name>`. A `name` that starts with `<agent>/` can take its place. With neither, the reply is `validation`. An unknown agent returns `not_found`.
- `folder` (string, optional): the folder of the job under its agent, for example `SEO`. One level; a `/` is an error. Use `content` with a `folder:` key instead when you give `content`.
- `steps` (array, optional): the steps of a job that runs steps in place of a prompt. Each item is a step object with the keys of `definition` in `step_add`. `[]` makes a step job with no step; add steps with `step_add`. With `steps`, give no `prompt` and no `harness`: the daemon returns `validation`.

### from_thread
Propose a repeated job from a chat with an agent. Nothing is made until `accept_draft`. The reply is a draft; read it with `agent.draft` until it is `ready` or `failed`.
- `conversation_id` (string, required): the thread.
- `cadence` (string, optional): `daily` or `weekly`; empty lets the proposal choose.

### accept_draft
Make the job of a ready draft. Its `thread` key posts each result to the thread. The reply carries `agent`, `conversation`, and `job`.
- `draft_id` (string, required): draft id.
- `proposal` (object, optional): the changed proposal; it replaces the stored one in full.

### move
Give a job another owner agent, another folder, or both. Use this action to move a job; never move a job folder on disk by hand, because the index does not follow it. With a new agent, the job folder moves to the folder of the new agent, under its last segment. The job keeps its ID, its schedules, its state, its memory, and its earlier runs. With the same agent, only the folder changes. The job runs with the settings, the connectors, and the email address of its new agent, so call it first with `dry_run: true` and show `changes` to the user. A live run returns `conflict`; so does an existing target. An unknown agent returns `not_found`. A job at the workspace root returns `validation`. A job outside an agent folder has a parse error and does not run; move it to an agent with this action to fix it. The reply is `{"id", "from", "to", "from_agent", "to_agent", "folder", "moved", "changes"}`; `changes` lists, in plain words, what the new agent changes for the job.
- `name` (string, required): job name.
- `agent` (string, optional): new owner agent name. Omit it to keep the owner. A job always belongs to an agent, so `""` returns `validation`, and a job with no owner needs this field.
- `folder` (string, optional): folder under the agent, one level. `""` removes it. Omit it to keep the folder when the agent stays; a job that changes agent has no folder unless you give one.
- `dry_run` (boolean, optional): return the reply with `"moved": false` and change nothing.
- `workspace` (string, optional): workspace id.

### validate_text
Check a job definition without writing a job. Call it before `create` when you
compose a definition yourself. The response is `{ok, error, markdown, issues}`, where
`markdown` is the text the daemon would write. `issues` lists `{path, code, severity, message}`; `path` names the key, such as `inputs.tone.default` or `triggers[2].inputs.body`. An `error` issue makes `ok` false. `warnings` repeats the messages of the `warning` issues, such as `{{text}}` in the prompt of a batch trigger.
- `prompt` (string, optional): job body.
- `content` (string, optional): full job definition text.
- `kind` (string, optional): `job` (default) or `agent`. Use `agent` to check `AGENT.md` text, which allows the `email`, `kit`, `budget`, and `report` keys.
- `name` (string, optional): job name used in the parse.
- `harness` (string, optional): agent tool that runs the job.
- `model` (string, optional): job model override passed as a launch flag.
- `effort` (string, optional): job reasoning-effort override.
- `description` (string, optional): description text.
- `cron` (string, optional): cron trigger.
- `every` (string, optional): interval trigger.
- `inputs` (array, optional): the inputs block in form order.
- `outputs` (array, optional): the outputs block in form order, as in `create`.
- `agent` (string, optional): agent name; the parse uses `<agent>/<name>`. Without it, and with a `name` outside an agent, the reply has the error that a job must be in an agent folder.
- `folder` (string, optional): the folder of the job under its agent, for example `SEO`. One level; a `/` is an error.
- `workspace` (string, optional): workspace id.
- `idempotency_key` (string, optional): accepted and ignored; validation writes nothing.
- `steps` (array, optional): the steps of a step job, as in `create`. The reply lists the issues of the steps.

### set
Replace one job definition.
- `name` (string, required): job name.
- `content` (string, required): full job definition text.
- `workspace` (string, optional): workspace id.
- `if_match` (string, optional): current hash from `show`; a stale value returns 412.

### patch
Change front matter fields of one job. Give at least one field. An unknown
field returns `validation`; it is never a silent success.
- `name` (string, required): job name.
- `disabled` (boolean, optional): stop or restart automatic scheduling.
- `harness` (string, optional): agent tool that runs the job; empty clears it, and the job uses the harness of its agent.
- `model` (string, optional): job model override; empty clears it.
- `effort` (string, optional): job effort override; empty clears it.
- `backup` (boolean or null, optional): `false` keeps the job on its harness near a usage limit; `true` or `null` removes the key, so the agent value or the default (move to the backup) applies.
- `title` (string, optional): display title.
- `description` (string, optional): description text.
- `thread` (string, optional): conversation id that gets the result of each complete run; empty clears it.
- `working_dir` (string, optional): run directory.
- `env_file` (boolean or null, optional): `false` stops the load of the `.env` file in the working dir; `true` loads it; `null` removes the key, so the agent value or the default (on) applies.
- `connectors` (list, optional): connector names that carry an `actions` block. A list that is not empty replaces the kit list; `[]` clears it. `kit` is not a patch field; the owner agent holds the kit.
- `continue_prompt` (string, optional): prompt sent after the run.
- `team.handoff` (boolean or null, optional): `true` lets a run of this job give work to its owner agent and to the agents that the owner can ask. `false` forbids it. `null` removes the key, so the trigger decides: a job that a route or an event starts may not, and other jobs may. Only a person or the assistant can change it. A run token gets `forbidden`.
- `alerts` (object or null, optional): `{on: [<name>], inbox: [<name>], off: [<name>]}`. The people of an item get it on the channels of their own order. `on` (message), `inbox` (inbox only), and `off` list groups (`failures`, `needs_you`, `health`, `usage`, `updates`, `email`) and alert kinds for this job. A kind entry beats a group entry. A locked kind that needs a person cannot be in `off` (see the `notify` docs). The object replaces the old one. `null` removes the key, so the agent and the workspace decide. A bad value returns `validation`. The old `contact` key returns `validation`. Only a person or the assistant can change it.
- `contacts` (list or null, optional): who this job can send to, in addition to its owner agent. Each entry is `admins`, `workspace`, an address, a `@domain`, `<connection>:<id>`, or `<connection>:@<group id>`. A bad entry returns `validation`. `null` removes the key. Only a person or the assistant can change it. A run token gets `forbidden`. The job row carries `contacts`.
- `keep_runs` (integer or null, optional): the count of finished runs of this job that keep their details (events, log, and session files). Older runs keep only their summary row. `0` keeps all. `null` removes the key, so the setting `defaults.keep_runs` (default 30) applies.
- `related` (boolean or null, optional): `false` turns off the "Related now" lines of the launches of this job. `null` removes the key, so the key of the owner agent, then the setting `defaults.related.enabled` (default true), applies.
- `memory` (boolean or null, optional): `true` gives the runs of this job the memory file; `false` turns it off. `null` removes the key, so the default (off for a job) applies. The option map stays a file edit.
- `folder` (string, optional): the folder of the job under its agent, for example `SEO`. One level; a `/` is an error. An empty value removes it.
- `inputs` (list or null, optional): replace the inputs block. Each entry has `name`, `type`, and optional `label`, `help`, `required`, `default`, `enum`, `format`, `min`, `max`. `null` or `[]` removes the block.
- `outputs` (list or null, optional): replace the outputs block: the same entries, with no `default`. `null` or `[]` removes the block. An `AGENT.md` has no outputs: the patch returns `validation`.
- `triggers` (list or null, optional): replace the whole trigger list. Each entry uses the JOB.md trigger keys (`cron` and `every`). Read the current list with `show` first. `null` or `[]` removes all triggers.
- `session` (object, optional): session fields `max_duration`, `idle_timeout`, `keep_alive`, `nudge`, `resumable`, `if_running` (`queue` (default), `skip`, or `replace`), `continue` (a duration such as `12h` or `7d`: an event with the same conversation key continues the session of the last run when that run ended inside this window; empty is off).
- `workspace` (string, optional): workspace id.
- `if_match` (string, optional): current revision; a stale value returns 412.

### delete
Remove the JOB.md of one job. Destructive. Run rows stay. When routes or rules name the job, `confirm_required` lists them in `details.routes` and `details.rules`, and a confirmed call removes them from routing in the same write.
- `name` (string, required): job name.
- `workspace` (string, optional): workspace id.
- `purge` (boolean, optional): remove the whole job folder, not only JOB.md. Run rows still stay.
- `confirm` (boolean, required): ask the user first. Without it the call returns `validation` with `details.confirm_required`.
- `if_match` (string, optional): current hash from the matching read action; a stale value returns 412.

### run
Launch one run of the job now. Trebi fills each input in this order: the `inputs` you give, the `inputs` map of the event trigger, the event field `data.<name>`, the default, then empty. A value that does not fit its input, or a required input with no value, returns 422 `invalid` with `details.fields` (input name to message). A dry run returns `inputs`: input name to `{value, source}`, where `source` is `given`, `map` (a template in the `inputs` map of the trigger), `literal` (a fixed value in that map), `name` (the event field `data.<name>`), `default`, or `empty`.
- `name` (string, required): job name.
- `workspace` (string, optional): workspace id.
- `dry_run` (boolean, optional): evaluate gates and return the plan without launching. Use it before the first real launch of a job this session created or edited.
- `prompt` (string, optional): replace the job body for this run.
- `extra_prompt` (string, optional): append text to the job body for this run.
- `inputs` (object, optional): input name to value. A string value fits a number or boolean input when it parses.
- `event` (string, optional): a stored event id. The run starts from the event, as a person: a route of the job must take the event, else 422 `event_not_accepted`. The run reason is `manual`, and its `trigger` has `event_id`, `route_id`, and `source: "manual"`.
- `route_id` (string, optional): with `event`, the id of the route to use. Default: the first route of the job that takes the event.
- `force` (boolean, optional): with `event`, skip the trigger checks; the event still fills the inputs.
- `harness` (string, optional): override the harness for this run.
- `kind` (string, optional): run kind; defaults to the job kind.
- `reason` (string, optional): launch reason; defaults to `manual`.
- `conversation_id` (string, optional): attach the run to one conversation.
- `idempotency_key` (string, optional): repeat-safe key; a repeat returns the first run.
- `wait_ms` (number, optional): long-poll until the run ends, up to 120000 ms. The response is the final run row.
- `skip_checks` (boolean, optional): passes the check steps of a job that runs steps. Each check step is `skipped` with the end reason `bypass`. The daemon ignores it for a job with a prompt.

### step_list
List the steps of a job that runs steps. The reply is `{job, workspace, hash, steps, issues, open_changes}`. `open_changes` lists the open changes of the job, in the shape of the items of `step_changes`. Each step has `id`, `index` (1 is first), `name`, `type` (`command`, `check`, `prompt`, `job`, `ask`, `action`, or `each`), `run`, `match`, `extract`, `allow_exit`, `prompt`, `prompt_file`, `job`, `job_agent` (the agent that owns the called job), `ask`, `items`, `label`, `fields`, `options`, `options_from`, `answer`, `no_answer`, `while_waiting`, `connection`, `action`, `for_each`, `max`, `on_item_fail`, `steps` (the steps of an `each` step, in the same shape; `index` counts in the loop), `harness`, `model`, `inputs` (name to its reference or its value as text), `input_values` (the inputs as the file has them, with lists and maps), `outputs`, `retry`, `timeout`, `on_fail`, `if`, `rules` (one plain sentence for each rule), and `used_by` (the steps that read a value of this step). `changed_by` is the newest open change that names the step, with `change_id`, `author_kind`, `author_name`, and `at`; it is null when no agent or the assistant changed it. `issues` lists the problems of the steps. A job that runs a prompt returns 409 `conflict`.
- `name` (string, required): job name.
- `workspace` (string, optional): workspace id.

### step_show
Read one step of a job, in the shape of an item of `step_list`. When a test of the step ended well, the reply also has `tested`: the output type of each value that the last such test gave, by name. Use it to declare the outputs of the step. An unknown step returns 404 `not_found`.
- `name` (string, required): job name.
- `step` (string, required): step id.
- `workspace` (string, optional): workspace id.

### step_add
Add one step to a job that runs steps. The daemon edits only the steps of the job file, checks the new file, and then writes it. A step that reads a value which no earlier step gives returns 400 `validation` with `details.issues`, and the file does not change. The reply is `{job, step, action, changed, index, hash, issues, change_id, undo}`: `index` is the position of the new step, `hash` is the new hash of the file, and `issues` holds the warnings of the new file. A job that follows a template returns 409 `conflict`: unlink it first. When a step reads a value of another step, put the step that gives the value first. Ask the user what each step does and in which order.

A write by an agent or the assistant makes a change record; the reply has `change_id`. Give a `note` that says why.
- `name` (string, required): job name.
- `definition` (object, required): the new step. Its keys are:
  - `id`: lowercase letters, digits, and `_`, at most 40 characters. Empty makes the id from `name`.
  - `name`: the name that a person reads.
  - `run`: the command of a command step. Give a command step exactly one output object on its last line when it declares `outputs`.
  - `match`: a check. The run goes on when the match is true, and is `skipped` when it is false. After a false check, only the steps whose `if` calls `always()` run. With `run`, the match reads the command: `event.exit` (the exit code), `event.stdout`, `event.stderr`, and `event.lines`. Write `event.exit === 0`, not `exit === 0`. With no `run`, it is a check on a value: the match reads the steps before it, for example `steps.keep.count > 0`. Such a step starts no process and takes no `retry`, `timeout`, `inputs`, or `outputs`. Prefer it to a command that only looks at a value.
  - `extract`: reads the printed output of `run` as the outputs, for a text output.
  - `prompt`: the prompt of a prompt step. The owner agent runs it. `prompt_file` reads the prompt from a file of the job folder.
  - `job`: the name of a job of the workspace. The step waits for the outputs of that job.
  - `ask`: the question of an ask step. The run waits until a person answers, then goes on at the next step. The step gives the outputs `answer` (`approve`, the option, the text, or `reject`) and `note`. After a Reject, only a step whose `if` reads `steps.<ask step>.` or calls `always()` runs, or a step that reads `steps.<ask step>.rejected`. When no later step reads the answer, the run ends as `skipped`. It needs the Pro plan: without it, the reply has the warning `plan_required`.
  - `items`: for an ask step, a reference to a list of an earlier step (`steps.<id>.<list>`), with at most 200 items. The person approves or rejects each item in one question. The outputs are `approved` and `rejected` (lists of the items, with the changed texts put in) and `note`. An empty list asks nothing and the run goes on. All items rejected is a Reject. `label` names an item, for example `{{ item.title }}`.
  - `fields`: for an ask step, the texts that the person can change: names, or `{name, label, multiline}`. With `items`, a field is a key of each item. With no `items`, the question shows one draft: each field starts with the input of the same name, and the outputs are `answer`, `note`, and each field.
  - `options`: 2 to 50 texts to pick from, or a reference to a list of an earlier step (`steps.<id>.<list>`). `step_list` gives the reference in `options_from`. `answer`: `text` when the person types the answer. With neither, the person approves or rejects.
  - `no_answer`: `stop` (the default) or `reject`, for an ask step that gets no answer in its `timeout` (24 hours by default). With `items` and `reject`, the person can leave out items, and they count as rejected.
  - `while_waiting`: `hold` (the default) or `release`, for an ask step. With `release`, the next runs of the job start while this run waits. After the answer, the run goes on at once and can overlap another run. The next run can ask about the same items, because `keep_new` saves nothing: save the items before the ask step.
  - `connection` and `action`: an action step. It does one action of a connection of the job or its agent, with no agent and no command. `connector.operations` lists the actions; its `inputs` are the fields of the action. A channel connection and `email` also have the action `send`. Its fields for a channel: `to` (a room id) or `person`, `text`, `format`, `attachments` (files of the workspace). Its fields for `email`: `to` (a list), `subject`, `text` (Markdown), `attachments`. The result is one object, and `outputs` picks its fields; `send` gives `sent`, `held`, `outbox_id`, `message_id`, and `inbox_id`. An action in the state `ask` waits for a person. A held message ends the step `ok`. A retry in the same run does not send a message two times. A wrong connection, action, or field is the issue `step_connection`, `step_action`, or `step_action_input`.
  - A connection with an MCP server: `action` is the name of a tool, and `inputs` are its fields. `connector.operations` with `inspect` lists the tools. The result is the structured result of the tool, or its text as `text` and `count`; a JSON list is `items`, `text`, and `count`. An error of the tool uses one try. When the tool does not say that it only reads and Trebi cannot see how a call ended, the step fails with no other try.
  - `connection: notify` with `action: send`: notifies the people of the job, with no entry in the connections of the job. Its fields are `title` (one line, required), `text` (Markdown), and `urgent` (`true` notifies now; without it, the news goes into the daily email). It gives `sent` and `ids`. A retry in the same run does not notify two times.
  - `connection: records`: the built-in tables of the job, with no entry in the connections of the job. It takes no `outputs`. `keep_new` (`table`, `items`, `key`, `again_after`, `owner`) gives the items of a list that the table does not have, and writes nothing. `find` (`table`, `where`, `since`, `limit`, `owner`) gives rows, the newest first. `save` (`table`, `key`, `values`) writes one row, and each name in `key` must be in `values`. `keep_new` and `find` give `items` and `count`; `keep_new` gives also `total`. `owner` reads the table of another owner: the name of the agent of the job, or `<agent>/<job>` for a job of the same agent. Save an item only after its work is done.
  - `for_each` and `steps`: does the same steps for each item of a list, one item after the other. `for_each` is `steps.<id>.<list>` of an earlier step, or `run.events` (the events that started the run). `steps` is a list of step objects with these same keys, at least one. A step in it reads `item.<field>` (or `item` for a list of plain values), the steps before the loop, and the earlier steps of the same item. It takes no `ask`, no other `for_each`, and no `on_fail: agent`. `label` names an item, for example `{{ item.org }}`. `max` is the most items of one run, 1 to 500 (default 50). `on_item_fail` is `continue` (the default) or `stop`. The step gives `done`, `failed`, and `results` (`{name, state, outputs}` for each item), and it fails when an item failed. Save each item as the last step in `steps`. A wrong loop is the issue `step_loop`.
  - `harness` and `model`: the agent tool and the model of a prompt step. The default is the agent of the job.
  - `inputs`: input name to a reference (`steps.<id>.<output>`, `inputs.<name>`, or `run.id`, `run.date`, `run.job`) or to a value. A value can be a list or a flat map of texts, numbers, and booleans. `{value: <value>}` gives a text that reads as a reference. The inputs of an ask step show with the question.
  - `outputs`: output name to `{type, label, required, enum, format, min, max}`, as the `outputs` of `create`. The type `list` is a JSON list; only an output takes it, and it takes no `enum`, `format`, `min`, or `max`. `steps.<id>.<list>.count` is its length. Ids in a list must be text: a whole number above 2^53 loses digits.
  - `allow_exit`: the exit codes that count as success.
  - `retry`: `{attempts, delay, backoff, on_exit}` or one number of attempts. `attempts` is the total number of tries, 10 at most.
  - `timeout`: the time limit of the step, for example `20m`.
  - `on_fail`: `stop`, `continue`, or `agent`.
  - `if`: a condition that reads the steps before it, for example `steps.triage.severity == "high"` or `failed()`. `always()` runs the step also when the run stops early: after a failure, a false check, or a Reject. Use it for a last step. The run keeps its own end.
  - `repairs`: the id of an earlier step with `on_fail: continue`. This step runs only when that step fails after all its tries. It gives each required output of that step with the same type, and later steps read them as `steps.<failed step>.<field>`. It takes no `if`.
  - `cwd` and `env`: the folder and the environment values of the command.
- `after` (string, optional): put the step after this step id.
- `before` (string, optional): put the step before this step id.
- `to` (string, optional): `first` or `last`. With no position, the step goes last.
- `in` (string, optional): the id of an `each` step. The step goes into its `steps`, last, or first with `to`. `after` and `before` also find a step in a loop.
- `note` (string, optional): why the step changed. The job keeps it with the change.
- `if_match` (string, optional): current hash from `step_list` or `show`; a stale value returns 412.
- `workspace` (string, optional): workspace id.
Examples of each type: a command step `{"id": "dump", "run": "pg_dump -Fc out.dump", "outputs": {"size": {"type": "integer"}}}`; a check step `{"id": "ready", "run": "pg_isready", "match": "event.exit === 0"}`; a prompt step `{"id": "triage", "prompt": "Read the tickets and set severity.", "outputs": {"severity": {"type": "string", "enum": ["none", "low", "high"]}}}`; a job step `{"id": "send", "job": "ops/notify", "inputs": {"title": "steps.triage.title"}}`; an ask step `{"id": "ask", "ask": "Open an issue for this error?", "no_answer": "stop"}`; an action step `{"id": "ticket", "connection": "github", "action": "create_issue", "inputs": {"title": "steps.triage.title", "labels": ["bug"]}, "outputs": {"number": {"type": "integer"}}}`; a records step `{"id": "keep", "connection": "records", "action": "keep_new", "inputs": {"table": "tickets", "items": "steps.dump.tickets", "key": ["id"]}}`; a step with an MCP tool `{"id": "failures", "connection": "warehouse", "action": "database", "inputs": {"action": "query", "input": {"query": "SELECT org, error FROM failures"}}, "outputs": {"rows": {"type": "list"}}}`; a step that notifies `{"id": "news", "connection": "notify", "action": "send", "inputs": {"title": "The sync is done", "urgent": true}}`; a check on a value `{"id": "any", "match": "steps.keep.count > 0"}`.

### step_set
Change keys of one step. The daemon changes only these keys, so the other keys and the comments of the step stay. The reply is as `step_add`, and `changed` lists the keys that changed.

A write by an agent or the assistant makes a change record; the reply has `change_id`. Give a `note` that says why.
- `name` (string, required): job name.
- `step` (string, required): step id.
- `set` (object, required): key to its new value. A key is one of the keys of `definition` in `step_add`, or a dotted key: `retry.attempts`, `retry.delay`, `retry.backoff`, `retry.on_exit`, `inputs.<name>`, and `env.<name>`. The value `null` removes the key.
- `note` (string, optional): why the step changed.
- `if_match` (string, optional): current hash from `step_list` or `show`; a stale value returns 412.
- `workspace` (string, optional): workspace id.

### step_remove
Remove one step of a job that runs steps. Destructive. When a later step reads a value of this step, the daemon returns 400 `validation` with `details.issues` and the step stays.

A write by an agent or the assistant makes a change record; the reply has `change_id`. Give a `note` that says why.
- `name` (string, required): job name.
- `step` (string, required): step id.
- `confirm` (boolean, required): ask the user first. Without it the call returns `validation` with `details.confirm_required`.
- `note` (string, optional): why the step was removed.
- `if_match` (string, optional): current hash from `step_list` or `show`; a stale value returns 412.
- `workspace` (string, optional): workspace id.

### step_move
Move one step to another position. The reply is as `step_add`, and `index` is the new position. Give one of `after`, `before`, and `to`, or `in` with or without `to`.

A write by an agent or the assistant makes a change record; the reply has `change_id`. Give a `note` that says why.
- `name` (string, required): job name.
- `step` (string, required): step id.
- `after` (string, optional): put the step after this step id.
- `before` (string, optional): put the step before this step id.
- `to` (string, optional): `first` or `last`.
- `in` (string, optional): the id of an `each` step: move the step into it. `after` a top-level step moves it out.
- `note` (string, optional): why the step moved.
- `if_match` (string, optional): current hash from `step_list` or `show`; a stale value returns 412.
- `workspace` (string, optional): workspace id.

### step_changes
List the changes of a job that runs steps, or read one change. A change is a write that an agent or the assistant made. It says who made it, why, what is different, and how the first run after it went (the check run). A person keeps a change or undoes it. The list answer is `{changes, next_cursor}`. Each change has `id`, `job`, `path`, `action`, `steps` (the ids of the changed steps), `keys`, `author` (`kind` is `agent` or `assistant`, with `name`, `agent`, `agent_id`, `run_id`, and `conversation_id`), `trigger_run_id` (the failed run that woke the agent), `note`, `status` (`open`, `kept`, or `undone`), `before_hash`, `after_hash`, `added`, `removed`, `can_undo`, `undo_blocked_by` (the open changes to undo first), `check_run`, `decided_by`, `decided_at`, `created_at`, and `revision`. `check_run` is null until a run of the job starts after the change; else it has `id`, `kind`, `status`, `end_reason`, `started_at`, `ended_at`, and `steps` (the changed steps, each with `step`, `name`, `status`, and `tries`). One change adds `diff` (a unified diff of the job file, cut at 400 lines) and `truncated`.
- `name` (string, required): job name.
- `change` (string, optional): the id of one change. Without it, the action lists the changes.
- `status` (string, optional): `open` (the default), `kept`, `undone`, or `all`.
- `limit` (number, optional): page size.
- `cursor` (string, optional): the `next_cursor` of the last page.
- `workspace` (string, optional): workspace id.

### step_keep
Keep one change of a job that runs steps. The change closes, and its check run stays as it is now. An open change stays open when a newer change comes: keep each one. A run token gets 403 `forbidden`, because an agent does not approve its own change. An unknown change returns 404 `not_found`. A change that is kept or undone returns 409 `conflict`.
- `name` (string, required): job name.
- `change` (string, optional): the id of the change. `latest` (the default) is the newest open change.
- `workspace` (string, optional): workspace id.

### step_undo
Put the job file back as it was before one change, and close the change. Undo puts back the whole job file as it was before the change. It fails when the job changed after it; undo the newer change first. A 409 `conflict` has `details.blocked_by` with the changes to undo first. The undo makes no new change record. The answer is `{change, hash}`; `hash` is the new hash of the file. Only the agent that made the change, the assistant, and a person can undo. Another agent gets 403 `forbidden`. With no open change, `latest` returns 404 `not_found`.
- `name` (string, required): job name.
- `change` (string, optional): the id of the change. `latest` (the default) is the newest open change.
- `workspace` (string, optional): workspace id.

### step_test
Test one saved step of a job that runs steps. A test runs the step for real. A step that sends mail, writes files, or does an action of a connection does so in a test too. A test of an ask step sends the person a question that starts with "Test: " and waits 10 minutes at most. Use `show` first. An unknown step returns 404 `not_found`: apply a change to the step first.

The test is a run with the role `test`. It shows on the job page only. It is in no run count, it sends no alert, and it wakes no agent. Its cost stays in the cost of the job. A paused job can be tested. The step runs also when its `if:` is false, and the first line of its log says so.

The inputs of the step come from one of three sources:
1. Type them in `inputs`. A key is an input name of the step, a full reference `steps.<id>.<field>`, `item` or `item.<field>` for a step in an `each` step, or an input name of the job. A value for `steps.<id>.<field>` must fit the type of that output, else the reply is 400 `validation` and the message names the key.
2. `from_run`: the steps before the tested step are the rows of a past run of this job. The run must be of this job and must run steps, else 400 `validation`.
3. `run_earlier`: the steps before the tested step run first, then the run stops.

A test of an `each` step runs its first item only. A test of a step in it runs that step for one item. A test has no events, so an `each` step over `run.events` needs `from_run` or typed `item` values.

Give `from_run` or `run_earlier`, not both. When a value that the step reads has no source, the reply is 400 `validation` with `details.missing`, the list of its references (for example `["steps.dump.path"]`). With `show`, the reply is 200 with the same `missing`.
- `name` (string, required): job name.
- `step` (string, required): step id.
- `inputs` (object, optional): input name or reference to its typed value.
- `from_run` (string, optional): the id of a past run of this job.
- `item` (number, optional): with `from_run`, the item of that run for a step in an `each` step. The default is 1.
- `run_earlier` (boolean, optional): run the steps before the tested step first.
- `show` (boolean, optional): print what the step starts with, and run nothing. The reply is `{show: true, step, type, command, stdin, prompt, job, inputs, env, working_dir, if, if_result, missing}`. `env` holds names, never a value. `prompt` is the question of an ask step. An action step adds `connection`, `action`, `action_label`, `readonly`, and `state` (`on`, `ask`, or `off`; absent when the action is not known). `if_result` is null when the step has no `if:` or when a value that it reads is not there.
- `wait_ms` (number, optional): wait for the test to end, up to 60000 ms. The reply is then `{run, step, show: false}` with the run as it is after the wait.
- `workspace` (string, optional): workspace id.

### step_extract
Move a Prompt step into a new job ("make it a job"). Give only a name. The new job is in the same agent as the source job, and it runs in the same folder, so its prompt reads the same files. It gets the prompt, the outputs, and the settings of the step. Each value that the prompt took from an earlier step, from an input of the job, or from the run becomes an input of the new job. The step becomes a Job step that calls the new job with those values. The step keeps its id, so the later steps do not change. The reply is `{job, path, hash, step, source_hash, inputs, outputs, warnings, change_id}`: `job` is the full name of the new job, `hash` is the hash of its file, `source_hash` is the new hash of the source job, `inputs` and `outputs` are the contract of the new job, and `warnings` is text for the person.

Only a Prompt step can become a job: another step returns 409 `conflict`. A name that another job of the agent has returns 409 `conflict`. A prompt that uses a value that a called job cannot get (for example an event field) returns 400 `validation` with `details.refs`: give each value to the step as an input first. A later step that reads a field that the step does not give returns 400 `validation` with `details.issues`, and nothing is written. An agent run cannot copy a connection that sends directly: it gets 403 `forbidden`. Ask the person to do it.

A write by an agent or the assistant makes a change record; the reply has `change_id`. Give a `note` that says why. Undo puts back the Prompt step. The new job stays as a job that no step calls.
- `name` (string, required): job name.
- `step` (string, required): the id of the Prompt step.
- `to` (string, required): the short name of the new job. It has no slash and does not start with a dot.
- `note` (string, optional): why the step became a job.
- `if_match` (string, optional): current hash from `step_list` or `show`; a stale value returns 412.
- `workspace` (string, optional): workspace id.

### pause
Stop automatic scheduling of one job.
- `name` (string, required): job name.
- `workspace` (string, optional): workspace id.
- `if_match` (string, optional): current hash from the matching read action; a stale value returns 412.

### unpause
Restore automatic scheduling of one job.
- `name` (string, required): job name.
- `workspace` (string, optional): workspace id.
- `if_match` (string, optional): current hash from the matching read action; a stale value returns 412.

### archive
Archive one job. An archived job keeps its files, memory, and runs, but it never starts: the schedule stops, the waiting queue rows end, and a new run returns `archived` (409). A live run finishes. The open inbox items of the job close, except a request or approval of a live run. The job keeps its name. The reply is `{"name", "archived_at", "queue_dropped"}`. An agent run archives only its own jobs.
- `name` (string, required): job name.
- `workspace` (string, optional): workspace id.
- `if_match` (string, optional): current hash from the matching read action; a stale value returns 412.

### unarchive
Restore an archived job. The schedule resumes with no catch-up run. A paused job stays paused. A job of an archived agent returns `archived` (409): unarchive the agent, or move the job to another agent.
- `name` (string, required): job name.
- `workspace` (string, optional): workspace id.
- `if_match` (string, optional): current hash from the matching read action; a stale value returns 412.

### unlink
Make one linked job an own copy of its template job. The daemon writes the composed prompt into the job file, drops the link, and remembers the template revision in `unlinked_from`. The reply is `{name, unlinked_from}`. An agent run cannot call it.
- `name` (string, required): job name.
- `workspace` (string, optional): workspace id.

### relink
Make an unlinked job follow its template job again. The old text becomes the notes of the job with `move_to_notes`, else it goes away. A job that is not unlinked returns `conflict`. The reply is the job compare view, as in `template`. An agent run cannot call it.
- `name` (string, required): job name.
- `workspace` (string, optional): workspace id.
- `ref` (string, optional): `<template>/<job>` to follow instead of the remembered one.
- `move_to_notes` (boolean, optional): keep the own prompt as the notes of the job.

### template
Compare one job with its template job. The reply has `linked`, `ref`, `job`, `revision`, `current_revision`, `changed_since`, `template_prompt`, `own_prompt`, `template_steps`, `own_steps` (the steps of each side, empty for a job with a prompt), `notes`, `suggested_triggers`, and `triggers_differ`. A job that was never linked returns `not_found`.
- `name` (string, required): job name.
- `workspace` (string, optional): workspace id.

### rename
Change the last part of a job name. The job folder moves with `JOB.md`, `MEMORY.md`, and the other files. The job keeps its ID, its owner, its schedules, and its earlier runs; resume of an earlier run uses the new folder. Only the last segment changes: `cmo/weekly` with `to: "digest"` becomes `cmo/digest`. A live run returns `conflict`; so does an existing target. A job at the workspace root returns `validation`. The reply is `{"id", "from", "to"}` with the full old and new names.
- `name` (string, required): job name.
- `to` (string, required): new last segment; lowercase letters, digits, and hyphens, up to 64 characters.
- `workspace` (string, optional): workspace id.

### validate
Check one job or agent definition without running it. The response is `{ok, error, issues, warnings}`, as in `validate_text`. Warnings can include `completion_sentinel`, `send_unchecked`, `send_tool_hidden`, and `send_mode_unused`.
- `name` (string, required): job or agent name (for example `cmo`).
- `workspace` (string, optional): workspace id.

### simulate
Test one job against stored events. It never starts a run. For each event, it runs the trigger checks and fills the inputs. The reply is `{summary, results, issues}`. `summary` has `events`, `matched`, `ready`, and `missing` (input name to the count of events that leave it empty). Each row of `results` has `event_id`, `route_id`, `manual`, `gate` (`matched`, `stage`, `error`), `inputs` (name to `{value, source}`), `missing` (required inputs with no value), `asks` (the inputs that the run form asks for when you give no value), `ready` (true when the trigger takes the event and each required input has a value), and `prompt_preview` with `preview`. `issues` is as in `validate`. Give `job` or `content`. With `content`, give `job` too to use the routes of that job.
- `workspace` (string, optional): workspace id.
- `job` (string, optional): a saved job name.
- `content` (string, optional): a draft JOB.md text; test it before you save it.
- `event_ids` (array, optional): stored event ids. Without it, the newest events of the connections of the event triggers.
- `since` (string, optional): RFC3339 time or a duration such as `24h`, without `event_ids`.
- `limit` (number, optional): events to test, default 20, at most 50.
- `route_id` (string, optional): the id of the route to use. Default: the first route of the job that takes each event.
- `inputs` (object, optional): input values, as in `run`.
- `preview` (boolean, optional): add `prompt_preview`, the prompt with the inputs filled in.

### schedules
List due times of scheduled jobs.
- `workspace` (string, optional): filter by workspace id.
- `due_before` (string, optional): RFC3339 time, or a duration such as `24h`; keeps rows due at or before it.
- `limit` (number, optional): page size.

### memory_show
Read the structured memory file of one job. The response carries `content`, `doc`, `issues`, `legacy`, and `options`. A missing file reads as the empty skeleton.
- `name` (string, required): job name.
- `workspace` (string, optional): workspace id.

### memory_set
Replace the whole MEMORY.md of one job. The daemon returns `validation` with the issues unless `force` is true.
- `name` (string, required): job name.
- `content` (string, required): full file text. Keep the two sections in order: Context, Lessons. Record what a run did with `journal.note`. Keep records in `trebi state`, not in memory.
- `workspace` (string, optional): workspace id.
- `if_match` (string, optional): current hash from `memory_show`; a stale value returns 412.
- `force` (boolean, optional): write the file even when it has validation issues.

### memory_validate
Check memory text against the file rules. The response is `{valid, issues, legacy}`.
- `name` (string, required): job name.
- `workspace` (string, optional): workspace id.
- `content` (string, optional): file text to check instead of the stored file.

### memory_set_context
Replace the Context section of job memory.
- `name` (string, required): job name.
- `body` (string, required): section body. An explicit `""` clears the section.
- `workspace` (string, optional): workspace id.

### memory_lesson_add
Append one lesson to job memory. Lessons carry a stamp and are never pruned by age.
- `name` (string, required): job name.
- `text` (string, required): lesson text.
- `at` (string, optional): entry stamp, `YYYY-MM-DD HH:MM` or `YYYY-MM-DD`; defaults to now.
- `workspace` (string, optional): workspace id.

### memory_lesson_delete
Remove one lesson from job memory. Destructive.
- `name` (string, required): job name.
- `entry_id` (string, required): lesson id from `memory_show`.
- `workspace` (string, optional): workspace id.

### memory_clear
Rewrite job memory as the empty skeleton. Destructive.
- `name` (string, required): job name.
- `workspace` (string, optional): workspace id.
- `confirm` (boolean, required): ask the user first. Without it the call returns `validation` with `details.confirm_required`.
- `if_match` (string, optional): current hash from the matching read action; a stale value returns 412.

## Related guides

`jobs-and-scheduling`, `getting-started`, `step-jobs`
