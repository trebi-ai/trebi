# run

Run operations: list, inspect, and drive agent executions of jobs.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message"}}` unchanged, with `isError: true`.

A launch blocks until the queue accepts the run. Poll `show` for status changes.

A run is one harness session. Resume reopens the same run as a new turn: the run id stays, and `turn_count` goes up. A run between turns shows the status of its last turn. `duration_ms` is the active time of all turns, and the cost is the sum of all turns. `previous_run_id` names the run that a new session follows, for example a rerun. `backup_for` names the harness that a run stands in for, when a usage limit moved the job to its backup; it is absent otherwise.

## Actions

### list
List runs, newest first.
- `status` (string, optional): filter by effective status (a human outcome wins), for example `running`.
- `job` (string, optional): filter by job name.
- `workspace` (string, optional): filter by workspace id.
- `kind` (string, optional): filter by run kind.
- `owner` (string, optional): agent id or name; keep the runs of this agent and the runs of its jobs.
- `harness` (string, optional): filter by harness name.
- `model` (string, optional): filter by model.
- `conversation` (string, optional): filter by conversation id.
- `end_reason` (string, optional): filter by end reason, for example `sentinel`.
- `reason` (string, optional): filter by launch reason, for example `follow_up` or `manual`.
- `q` (string, optional): text match on the prompt preview, the job, or the id.
- `since` (string, optional): RFC3339 time, or a duration such as `24h` meaning "that long ago".
- `until` (string, optional): RFC3339 time, or a duration such as `1h`.
- `parent` (string, optional): a run id; list only the child runs of its Prompt steps, oldest first.
- `cursor` (string, optional): pagination cursor from a prior page.
- `limit` (number, optional): page size.
- `role` (string, optional): `test` keeps the runs that test a step, `all` keeps every role. Without it, the list has the normal runs only. The reply of the first page adds `counts`, the number of runs of each status that match the filter.

### create
Launch one run now. This action is the canonical launch; `job.run` calls it with the job in the path. To launch a folder agent, set `kind` to `agent` and pass the agent name as `job`.
- `job` (string, required): job name.
- `workspace` (string, optional): workspace id.
- `kind` (string, optional): run kind; `agent` launches a folder agent.
- `prompt` (string, optional): replace the job body for this run.
- `extra_prompt` (string, optional): append text to the job body for this run.
- `inputs` (object, optional): input name to value, as in `job.run`.
- `event` (string, optional): a stored event id; the run starts from the event, as in `job.run`.
- `route_id` (string, optional): with `event`, the id of the route to use.
- `force` (boolean, optional): with `event`, skip the trigger checks.
- `harness` (string, optional): override the harness for this run.
- `reason` (string, optional): launch reason; defaults to `manual`.
- `conversation_id` (string, optional): attach the run to one conversation.
- `idempotency_key` (string, optional): repeat-safe key; a repeat returns the first run.
- `dry_run` (boolean, optional): evaluate gates and return the plan without launching.
- `wait_ms` (number, optional): long-poll until the run ends, up to 120000 ms. The response is the final run row.
- `skip_checks` (boolean, optional): passes the check steps of a job that runs steps.

### show
Read one run. `folder_env` lists the key names that the run got from the `.env` file in its working dir, the skipped lines, and `overridden` (keys that a job value replaced). It never holds a value. `tools` lists the tools and the MCP servers that the run got (`needs`, `mcp`), and `left_out`: the items that are on but that the run did not get, each `{id, kind, name, reason}`. A `reason` is `login` (the server waits for a login) or `unsupported` (the harness takes no server).
- `id` (string, required): run id.
- `wait_ms` (number, optional): long-poll until the run ends, up to 120000 ms. The response is the final run row.

### timeline
Read the event timeline of one run.
- `id` (string, required): run id.

### turns
List the turns of one run, oldest first. The response is `{"turns": [...]}`. Each turn has `n`, `reason`, `status`, `end_reason`, `started_at`, `ended_at`, `duration_ms`, `session_id`, and `tokens`.
- `id` (string, required): run id.

### chapters
Read the story of one run: work chapters (tool steps under the closing words of the agent) and milestones (start, approval, request, sent to you, end). The response has `run_id`, `live`, `working_ms`, `waiting_ms`, `idle_ms`, `step_count`, `event_count`, and `chapters`. A run past the `keep_runs` count of its job returns 410 `pruned`.
- `id` (string, required): run id.

### resources
Read what one run was given and what it used: its skills, its connectors, and its tools. The response has `run_id`, `live` (the run has a session now, so the used set is not final), `complete` (the used set is final), `partial` (a part came from cut inputs), `summary`, `skills`, `connectors`, and `tools`. `summary` has `skills_given`, `skills_used`, `connectors_given`, `connectors_used`, `tools` (used tools that are not basic), `tools_basic`, and `tools_local`. Each list holds one item for each name. An item has `kind`, `name`, `given`, `used`, `count` (the calls), and `how` (`skill_tool`, `skill_read`, `mcp`, `trebi` for a call that goes through Trebi, or `command`). A skill item adds `ref`, `scope`, `source`, `path`, `tool`, and `connector`. A connector item adds `id`, `slug`, `title`, `operations` (`name` and `count` of each call through Trebi), `mcp_server`, `mcp_tools`, and `commands`. A tool item adds `coverage` (`workspace`, `trebi`, `local`, or `basic`), `commands`, `manager`, `package`, `version`, `layer`, `mcp_server`, `mcp_tools`, and `script_runner`. Use it to answer "what did this run use" and "which tools does only this machine have". The read of a run (`show`) adds `used`: the same `summary`, only when the run has a row.
- `id` (string, required): run id.

### transcript
Read the agent transcript of one run. Each entry has `run_turn`, the turn that wrote it.
- `id` (string, required): run id.
- `raw` (boolean, optional): return the raw transcript without formatting.
- `max_bytes` (number, optional): cap the body at this size; default 64 KB. A cut body returns `{"content": "…", "truncated": true}`.
A run past the `keep_runs` count of its job has `pruned_at` and no log: this call returns 410 `pruned`. Its row, status, times, and tokens stay.

### logs
Read the log tail of one run.
- `id` (string, required): run id.
- `max_bytes` (number, optional): cap the body at this size; default 64 KB. A cut body returns `{"content": "…", "truncated": true}`.

### kill
Stop one run, or several. Destructive.
- `id` (string, required unless `ids` is given): run id.
- `ids` (array, optional): kill several runs in one call. The reply carries `ok`, `count`, and `failed`, so a partial kill is visible.

### resume
Resume one interrupted run. The run reopens as its next turn.
- `id` (string, required): run id.

### replay
Replay one finished run from its first prompt.
- `id` (string, required): run id.

### retry
Retry one failed run from the point of failure. For a job that runs steps, the new run starts again at the step that failed, with the results of the steps before it. The reply is `{action: "retry_from_step", run, from_step, copied_steps}`. A step run that a missing login (`connector_login`) or a locked secret source (`secrets_locked`) ended before its first step starts again from the start, and the reply is the new run.
- `id` (string, required): run id.
- `from_step` (string, optional): a step id: start again at this step. The steps before it must have a result in the run. The job file must still have the step. At an `each` step, the items that ended done or skipped do not run again, and a failed item goes on at its failed step. A step in an `each` step returns 400 `validation`: start at the `each` step.

### mark
Override the outcome of a finished run, or clear an override. The machine
status and end reason stay as recorded; display, job health, and the inbox
read the outcome. This starts nothing.
- `id` (string, required): run id.
- `status` (string, optional; required unless `clear` is true): `success` (same as `complete`), `failed`, or `skipped`.
- `note` (string, optional): why the outcome changed.
- `clear` (boolean, optional): drop the override and restore the machine status.

### answer
Give the outputs of this run. Each call checks the values; end the turn after the reply says Outputs valid. Only a run can call it, and only for itself: the job declares the outputs in its `outputs:` block. The reply is `{valid, given, total, missing, message}`: `given` of `total` declared outputs have a valid value, and `missing` lists the required ones with no value. A later call adds to the earlier values, and `null` removes one. A name that the job does not declare, or a value that does not fit its field, returns 400 `validation` with `details.problems` and saves nothing: fix it and call again. When the turn ends with outputs that do not fit, the run gets one more turn with the reason, and then it fails with the end reason `output`. A run with no `outputs:` block returns 409 `no_outputs`.
- `id` (string, optional): run id; `self` or empty is the run that calls.
- `fields` (object, required): output name to value. A string value fits a number or boolean output when it parses.

### outputs
Read what a run gave, or what one step of a steps run gave. The response has `run_id`, `state` (`pending`, `valid`, or `invalid`), `values`, `fields` (the declared outputs, as the `inputs` of `job` `show`), and `problems` (`field`, `code`, `message`) after the outputs of the run did not fit. With `step`, it adds `step` and `try`. An unknown run, step or try returns 404. A run or a step with no outputs returns 409 `no_outputs`.
- `id` (string, required): run id.
- `step` (string, optional): a step id of a steps run.
- `try` (number, optional): the try of the step; the default is the last try.

### steps
List the steps of a run of a job that runs steps. The reply is `{run_id, runtime, steps, help}`. Each step has `step`, `index`, `name`, `type`, `status` (`pending`, `running`, `ok`, `failed`, `skipped`, `copied`, or `not_run`), `outputs`, `summary` (the short result), `duration_ms`, `cost_usd`, `max_tries`, `inputs`, `secrets`, `match`, `tries`, `copied_from`, `child_run_id`, `job_agent`, `connection`, `action`, `request_id`, and `waiting`. While `waiting` is true, the step waits for a person: read the question with `request.get` and its `request_id`. Each try has `try`, `status`, `end_reason`, `exit_code`, `error`, `started_at`, `ended_at`, `duration_ms`, `retry_at`, `log_bytes`, `out_bytes`, `stdout` (the start of the printed output), `outputs`, `match`, `held_id`, and `refused`. `held_id` is the Inbox item of a message that waits for a person. `refused` is the connection that Trebi refused the try, `{id, slug, title}`, or null. A try that failed on it has the end reason `access`: add the connection to `connectors` of the job, then retry from the step. `help` is the run that answers the help message about the failure of the run: `{agent, status, end_reason, duration_ms, cost_usd, text}`, or null. An `each` step has `items_total` (the length of the list) and `items`: each has `item` (1 is first), `name`, `status`, `error`, `at_step`, `duration_ms`, and `steps` (`step` such as `cause@3`, `name`, `type`, `status`, `summary`, `duration_ms`). A run with no steps returns 409 `conflict`.
- `id` (string, required): run id.
- `item` (number, optional): give the full steps of this item of an `each` step in place of the steps of the job.

### step_log
Read the log of one try of one step of a run. The reply is `{log, source, stream, offset, total, step, try, tries}`. `source` is `file`. A pruned run returns 410 `pruned`.
- `id` (string, required): run id.
- `step` (string, required): step id. `cause@3` is the step `cause` of item 3.
- `try` (number, optional): the try of the step; the default is the last try.
- `stream` (string, optional): `stdout` reads the printed output in place of the log. Use it when the log does not show what the step wrote.
- `max_bytes` (number, optional): cap the body at this size; default 64 KB. A cut body returns `{"content": "…", "truncated": true}`.

### message
Send one message to a run. A running run gets it in its current turn (`steered`), as a new turn (`prompted`), or after its current turn (`held`). A run that ended or waits on a request continues its session with the message (`resumed`). A request stays open. The reply is `{delivery, run_id, turn}`. A run with no session returns `resume_unsupported`. A run that starts or stops at that moment returns `conflict`.
The text must not contain the run completion sentinel (`TREBI_RUN_COMPLETE...`): only the agent reports that it finished, and a sentinel from you ends the run as complete with the work undone. If a run stalled, read its log and fix the blocker instead.
- `id` (string, required): run id.
- `text` (string, required unless `attachments` is set): message text.
- `attachments` (array, optional): files for the agent. Each item is an upload id from `file` `upload`, or the path of a file in the run workspace. A path outside the workspace returns `validation`.

### approve
Answer one approval request of a run.
- `id` (string, required): run id.
- `decision` (string, required): `allow` or `deny`.
- `approval_id` (string, optional): the row to answer; defaults to the pending one.

### approvals
List approval rows. The daemon opens a pending row with the question when a run
starts to wait, and the decision closes the same row.
- `state` (string, optional): `pending` or `decided`; both when absent.
- `cursor` (string, optional): pagination cursor.
- `limit` (number, optional): page size.

### stats
Read run counts, cost, and tokens. The response is `{range, totals, mtd,
days}`, with `totals` and `mtd` holding `runs`, `ok`, `failed`, `cost_usd`,
`tokens_billed`, `tokens_cached`, `tokens_input`, `tokens_output`,
`tokens_cache_read`, and `tokens_cache_creation`. `days` is one row per day of
the range, oldest first. Use it to answer "how much did we spend".
- `range` (string, optional): `24h`, `7d`, `30d`, or `mtd`; default `30d`.
- `workspace` (string, optional): filter by workspace id.
- `job` (string, optional): filter by job name.

### activity
Read the runs, tokens, cost, and planned fires of each agent, per time bin. The response is `{from, to, bin_ms, now, group, rows, runs, truncated}`. Each row has `key`, `kind`, `workspace_id`, `bins` (`i`, `done`, `failed`, `waiting`, `running`, `skipped`, `tokens`, `cost_usd`), and `due` (`i`, `n`, `fires`: the `job_id`, `at`, and `schedule` spec of each planned fire, in time order). A run counts in the bin of its start. Use it to answer "what did my agents do today".
- `range` (string, optional): `today`, `7d`, or `30d`; default `today`. The window ends at the next local midnight.
- `agent` (string, optional): agent id or name filter.
- `workspace` (string, optional): workspace id filter.
- `tz` (string, optional): IANA time zone name, for example `Europe/Berlin`; default is the zone of this machine.

### session_state
Read the live session state table of runs. The response is `{"sessions": {run_id: state}}`. No input fields.

## Related guides

`runs-and-debugging`, `step-jobs`
