# notify

Notify operations: read the alert route and the alert levels of a scope, list the groups and kinds, and send a test message along the route.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message"}}` unchanged, with `isError: true`.

An alert goes along a route: an ordered list of steps `{via, to}`. `via` is `email` or a connector with a `channel` block. For email, `to` is `recipients` (the default), `admins`, or one address. For a connector, `to` is the channel ref, for example a phone number. The first step that sends stops the route. A failed step moves the alert to the next step. When no step is left, the alert stays in the inbox.

The route comes from the first layer that sets `notify`, in this order: the job, the owner agent, the workspace (`trebi.yaml`), and the global config (`notify.route`). With no layer set, the route is `[{via: email, to: recipients}]`. `notify: []` sends nothing. The recipients are the `alerts.to` list. They follow the same order; with no `alerts.to` in any layer, the recipients are the admins of the workspace. The word `admins` in `alerts.to` stands for those admins. An alert that has no workspace goes to the admins of each workspace that it affects. Each address gets one mail. A mail to the admins of several workspaces shows all addresses to each reader.

An alert kind belongs to one of six groups: `failures`, `needs_you`, `health`, `usage`, `updates`, `email`. Each kind has one level:
- `message` (the default): the alert shows in the inbox and Trebi sends it along the route.
- `inbox`: the alert shows in the inbox only. Trebi sends no mail or message. The item has `delivery: level_inbox`.
- `off`: Trebi shows nothing. It keeps one closed item for the kind, subject, and day, with `done_by: off` and `delivery: off`, and sends no mail, message, or push. An open item of the kind closes. Repeats fold into the one closed item.

The phone push follows the item: `message` and `inbox` push, `off` does not.

The `alerts` key of a job, an agent, or a workspace holds `{to, on, inbox, off}`. `to` is the recipients. `on`, `inbox`, and `off` are lists of group names and kind names (`trebi notify groups` lists both). A kind name beats the group name in the same layer. The nearest layer decides: the job, then the owner agent, then the workspace, then the global config key `notify.alerts`. The global key holds only `{on, inbox, off}`; it takes no `to`. With no layer, the level is `message`.

Some kinds need a person: `waiting`, `request`, `route_wait`, `artifact_access`, `app_approval`, `send_held`, `tool_needed`, `email_held`, `agent_proposal`. They are locked. A kind entry for a locked kind in `off` returns `validation`. A group in `off` sets a locked kind of the group to `inbox`. The kind `doctor` (a problem that Trebi finds in its setup) never sends a message: its default is `inbox`, and `message` counts as `inbox`. `off` for `doctor` closes the open setup items and stops new ones.

Each person also has an order: the channels that an item tries for that person, with a delay on each. Trebi sends an item on the first step. When the person does not see it, Trebi moves the item down the order after each delay. A step is `app` (the paired phones of the person), `email`, or a connector name. The person also has quiet hours, the time of the daily email, and the rules that make an item urgent. A person with no order takes the default: the app, then email after 30 minutes, or email at once when a push cannot reach them. `person` reads the order with the problem of each step. Set the order with the `notify` input of `workspace.person_set`: `{order: [{via, after?, to?, daily?}], quiet: {from, to, zone?}, daily_at, groups: {group: mode}, urgent: {payment, deadline, new_person, agent_says}}`. A part that the input does not name keeps its value, and a part with the value `null` goes away. `urgent` always names all four switches. A phone of a member can change only its own order.

There is no route that sets a level. Write the lists with `config.set` and the key `notify.alerts` (the value is the JSON object) for all workspaces, or with the `alerts` field of the workspace, agent, and job patch actions. `notify.alerts` takes effect at once. `config.unset` with the key `notify.alerts` removes it.

Presets: `groups` returns `presets`, each with an `alerts` value that the user can start from. `everything` is empty. `matters` puts the kinds of usage, backup, update, and skill notices in `inbox` and `pause_ended` in `off`.

Example: the user asks to stop the note "claude-zai resumed" and to keep the other usage notes in the inbox only.
1. Call `groups` and find the kind in the `usage` group: `pause_ended`.
2. Call `config.set` with `key: notify.alerts` and `value: {"inbox": ["usage"], "off": ["pause_ended"]}`.
3. Call `route` with `kind: pause_ended` and check `level: off` and `level_source: global`.

## Actions

### route
Read the resolved route. The reply is `{"steps": [{"via","to","targets","problem"}], "source", "recipients", "recipients_source", "admins", "kinds": [{"kind","group","level","source"}], "level", "level_source"}`. A step with a `problem` is skipped at send time: `email_off`, `no_contact`, `unknown_connector`, or `no_channel`. `kinds` has one row for each alert kind. `source` is the layer that sets the level: `job`, `agent`, `workspace`, `global`, or `default`. `level` and `level_source` show only when `kind` is set.
- `workspace` (string, optional): workspace name or id.
- `agent` (string, optional): agent name, for example `cmo`.
- `job` (string, optional): job name. Needs `workspace`.
- `kind` (string, optional): an alert kind, for example `usage_warning`. The reply then gives its `level` in the scope. An unknown kind returns `validation` with `field: kind`.

### groups
List the six alert groups. The reply is `{"groups": [{"group","label","description","kinds"}], "presets": [{"preset","label","alerts"}]}`, in display order. Each kind is `{"kind","label","locked","no_message","today","last_title"}`: `locked` kinds cannot be `off`, `no_message` kinds never send a message, `today` counts the alerts since midnight on this machine, and `last_title` is the newest title. It takes no input.

### person
Read the notification order of one person. The reply is `{"rail": {order, quiet, daily_at, groups}, "source", "urgent": {payment, deadline, new_person, agent_says}, "problems": [{"step","code","message"}]}`. `source` is `set` or `default`. `rail` is the order that Trebi uses, so it is the default when the person set none. A problem is on a step (`step` is its index) or on the person (`step` is -1). The codes are `bad_via`, `delay_down`, `too_many_steps`, `locked_off`, `admin_group`, `bad_group`, `bad_time`, `no_push_plan` (an app step that sends no push: no cloud link or no plan), `no_phone` (the person has no paired phone), and `no_contact` (the person has no address or no id on that channel).
- `workspace` (string, required): workspace name or id.
- `person` (string, required): the name of the person. Case does not matter.

An unknown person returns `not_found`.

### test
Send one test message per usable step, or only for `step`. It tests every step and does not stop at a failure. Each step gets one attempt now. The reply is `{"route": {...}, "results": [{"step","via","outbox_id","status","error"}]}`. The rows show in the outbox with `purpose: test`. With `person`, the steps are those of the order of the person: the reply is `{"rail": {...}, "results": [...]}` as for `person`, an app step sends a test push, and a step with a problem is `skipped` and names its code.
- `workspace` (string, optional): workspace name or id. It is required with `person`.
- `agent` (string, optional): agent name.
- `job` (string, optional): job name.
- `person` (string, optional): test the order of this person of the workspace.
- `step` (number, optional): the step index to test.

## Related guides

`inbox-and-alerts`
