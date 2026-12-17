# follow_up

Follow-up operations: add, list, show, edit, run, cancel, and make a job of the one-time follow-up wakes of an agent. A follow-up is a text, a due time, an `if_missed` rule, and a session mode. At the due time Trebi starts one run of the agent with the text.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message"}}` unchanged, with `isError: true`.

Add a follow-up with `add`. The reply is the follow-up row with its `id`. Foreground timers and ticking are not follow-ups. Use a follow-up when a person or agent says "wake me later". Use a job trigger when the wake must repeat.

A follow-up has `id`, `workspace_id`, `agent_id`, `agent_name`, `text`, `due_at`, `timezone`, `if_missed` (`run` or `skip`), `session` (`new` or `continue`), `state` (`waiting`, `done`, `skipped`, or `canceled`), `source` (`kind`, `app`, `session`, `conversation_id`, `folder`, `run_id`, `agent_id`), `run_id`, `queue_id`, `job_id`, `fired_at`, `closed_at`, `created_at`, `updated_at`, and `revision`.

A person, an assistant session, MCP, and the CLI add follow-ups to any agent that their team lets them ask. In an agent run, `agent` defaults to the caller. An agent run can add follow-ups for itself, and for the agents that its team lets it ask. It can edit, run, and cancel only the follow-ups it made or that are for it. `make_job` makes a job of the agent from the text, with a schedule. It uses only the caller's own follow-up.

## Actions

### add
Agent, text, time. Records the source: the person, the app, the session, and the folder. Give exactly one of `in`, `at`, or `due_at`. The reply is the new follow-up.
- `agent` (string, required): the agent by name or id. In a run, defaults to the caller.
- `text` (string, required): the text of the run that the due time starts.
- `workspace` (string, optional): the workspace id or name. Default: the workspace of the run or of the agent.
- `in` (string, optional): a delay such as `30s`, `10m`, `2h`, `1d`, `2w`, `1mo`, or `1y`.
- `at` (string, optional): a local time such as `tomorrow 09:00`, `mon 09:00`, `12/25 09:00`, or `2026-12-25 09:00`.
- `due_at` (string, optional): an exact RFC3339 time.
- `if_missed` (string, optional): `run` or `skip` when Trebi was off at the due time. Default: `run`.
- `session` (string, optional): `new` or `continue`. Default: `new`. `continue` continues the session of the last run.
- `client_app` (string, optional): the app of the caller, for display.
- `client_session` (string, optional): the session of the caller, for display.
- `client_folder` (string, optional): the working folder of the caller, for display.

### list
Waiting, done, and canceled follow-ups. Filters: agent, workspace, state. The list is earliest due first. The reply is `{"follow_ups": [...], "next": "", "counts": {"waiting": 3}}`.
- `workspace` (string, optional): the workspace id or name.
- `agent` (string, optional): the agent by name or id.
- `state` (string, optional): comma list of `waiting`, `done`, `skipped`, `canceled`, or `all`.
- `due_before` (string, optional): RFC3339 time, or a duration such as `24h` meaning "that long from now".
- `limit` (number, optional): rows per page, default 50. `0` returns no rows and the counts.

### show
Show one follow-up.
- `id` (string, required): a `fu_` id.

### edit
Change the time or the text of a waiting follow-up. The reply is the updated follow-up.
- `id` (string, required): a `fu_` id.
- `in` (string, optional): a new delay, as in `add`.
- `at` (string, optional): a new local time, as in `add`.
- `due_at` (string, optional): a new exact RFC3339 time.
- `text` (string, optional): new text.

### run
Run it now. Returns the run. The reply is `{"follow_up": ..., "run": ...}`, or `{"follow_up": ..., "queue_id": ...}` when the agent is busy.
- `id` (string, required): a `fu_` id.

### cancel
Cancel a waiting follow-up. The row stays, as canceled. The reply is the follow-up.
- `id` (string, required): a `fu_` id.

### make_job
Make a job of the agent from the text, with a schedule. The follow-up leaves the waiting state as `done` and keeps its `job_id`. Give `every` or `cron`. The reply is `{"follow_up": ..., "job": ...}`.
- `id` (string, required): a `fu_` id.
- `every` (string, optional): a repeat such as `6h`, `day 09:00`, `weekday 09:00`, or `mon 09:00`.
- `cron` (string, optional): a cron expression.
- `name` (string, optional): the job name. Default: the first words of the text.

## Related guides

`agents`, `jobs-and-scheduling`
