# notify

Notify operations: read the alert route and the alert groups of a scope, list the groups, and send a test message along the route.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message"}}` unchanged, with `isError: true`.

An alert goes along a route: an ordered list of steps `{via, to}`. `via` is `email` or a connector with a `channel` block. For email, `to` is `recipients` (the default), `admins`, or one address. For a connector, `to` is the channel ref, for example a phone number. The first step that sends stops the route. A failed step moves the alert to the next step. When no step is left, the alert stays in the inbox.

The route comes from the first layer that sets `notify`, in this order: the job, the owner agent, the workspace (`trebi.yaml`), and the global config (`notify.route`). With no layer set, the route is `[{via: email, to: recipients}]`. `notify: []` sends nothing. The recipients are the `alerts.to` list. They follow the same order; with no `alerts.to` in any layer, the recipients are the admins of the workspace. The word `admins` in `alerts.to` stands for those admins. An alert that has no workspace goes to the admins of each workspace that it affects. Each address gets one mail. A mail to the admins of several workspaces shows all addresses to each reader.

An alert kind belongs to one of six groups: `failures`, `waiting`, `health`, `usage`, `updates`, `email`. The `alerts` key of a job, an agent, or a workspace holds `{to, off, on}`: `to` is the recipients, `off` and `on` are lists of groups. The first layer that names a group decides it: the job, then the owner agent, then the workspace. With no layer, the group is on. A muted alert still shows in the inbox, but Trebi sends no mail or message for it. Its delivery is `muted`. The phone push is not muted.

## Actions

### route
Read the resolved route. The reply is `{"steps": [{"via","to","targets","problem"}], "source", "recipients", "recipients_source", "admins", "alerts": [{"group","on","source"}], "muted", "muted_by", "muted_group"}`. A step with a `problem` is skipped at send time: `email_off`, `no_contact`, `unknown_connector`, or `no_channel`. `alerts` has one row for each group. `muted`, `muted_by`, and `muted_group` show only when `kind` is set and its group is off.
- `workspace` (string, optional): workspace name or id.
- `agent` (string, optional): agent name, for example `cmo`.
- `job` (string, optional): job name. Needs `workspace`.
- `kind` (string, optional): an alert kind, for example `usage_warning`. The reply then tells if the group of that kind is muted. An unknown kind returns `validation` with `field: kind`.

### groups
List the six alert groups. The reply is `{"groups": [{"group","label","description","kinds"}]}`, in display order. `kinds` lists the alert kinds of the group. It takes no input.

### test
Send one test message per usable step, or only for `step`. It tests every step and does not stop at a failure. Each step gets one attempt now. The reply is `{"route": {...}, "results": [{"step","outbox_id","status","error"}]}`. The rows show in the outbox with `purpose: test`.
- `workspace` (string, optional): workspace name or id.
- `agent` (string, optional): agent name.
- `job` (string, optional): job name.
- `step` (number, optional): the step index to test.

## Related guides

`inbox-and-alerts`
