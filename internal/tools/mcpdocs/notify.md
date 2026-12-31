# notify

Notify operations: tell people news, show and send the digest, read the alert route and the alert levels of a scope, list the groups and kinds, and send a test message along the route.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message"}}` unchanged, with `isError: true`.

An item reaches each of its people on the channels of the order of that person (see `person` below). A route adds copies of an alert: an ordered list of steps `{via, to}` with an explicit address or room. `via` is `email` or a connector with a `channel` block. For email, `to` is one address. For a connector, `to` is the channel ref, for example a phone number. The first step that sends stops the route. A failed step moves the alert to the next step. When no step is left, the alert stays in the inbox.

The route comes from the first layer that sets `notify`, in this order: the job, the owner agent, the workspace (`trebi.yaml`), and the global config (`notify.route`). With no layer set, the route is empty: each person gets the alert on the channels of their own order, and an alert mail goes to the email address of that person. `notify: []` adds no copy. An alert with no workspace goes to the admins of each workspace that it affects.

An alert kind belongs to one of eight groups: `failures`, `needs_you`, `jobs`, `health`, `usage`, `updates`, `email`, `apps`. Each kind has one level:
- `message` (the default): the alert shows in the inbox and Trebi sends it along the route.
- `inbox`: the alert shows in the inbox only. Trebi sends no mail or message. The item has `delivery: level_inbox`.
- `off`: Trebi shows nothing. It keeps one closed item for the kind, subject, and day, with `done_by: off` and `delivery: off`, and sends no mail, message, or push. An open item of the kind closes. Repeats fold into the one closed item.

The notice on a device follows the item: `message` and `inbox` show one, `off` does not.

The `alerts` key of a job, an agent, or a workspace holds `{on, inbox, off}`: lists of group names and kind names (`trebi notify groups` lists both). A kind name beats the group name in the same layer. The nearest layer decides: the job, then the owner agent, then the workspace, then the global config key `notify.alerts`. With no layer, the level is `message`.

Some kinds need a person: `waiting`, `request`, `route_wait`, `artifact_access`, `app_approval`, `send_held`, `tool_needed`, `email_held`, `agent_proposal`. They are locked. A kind entry for a locked kind in `off` returns `validation`. A group in `off` sets a locked kind of the group to `inbox`. The kind `doctor` (a problem that Trebi finds in its setup) never sends a message: its default is `inbox`, and `message` counts as `inbox`. `off` for `doctor` closes the open setup items and stops new ones. The kind `pause_ended` is `off` by default.

Each person also has an order: the channels that an item tries for that person, with a delay on each. Trebi sends an item on the first step. When the person does not see it, Trebi moves the item down the order after each delay. A step is `app` (the device that the person uses, see `settings`), `email`, or a connector name. The person also has quiet hours, the times of the digest, and the rules that make an item urgent. A person with no order takes the default: the app, then email after 30 minutes, or email at once when no device can show a notification. `person` reads the order with the problem of each step. Set the order with the `notify` input of `workspace.person_set`: `{order: [{via, after?, to?, daily?}], quiet: {from, to, zone?}, daily_at, groups: {group: mode}, urgent: {payment, deadline, new_person, agent_says}}`. A part that the input does not name keeps its value, and a part with the value `null` goes away. `urgent` always names all four switches. A phone of a member can change only its own order.

A device is a phone, a tablet, or a machine with the Trebi app. Trebi shows a notice on one device: the one that the person uses. A notice that nobody opens on a machine for 2 minutes goes to the phone. A notice goes away on all devices when the person opens the chat or answers. In the quiet hours, a notice has no sound, except an urgent one, and the email and the other channels wait. `settings` reads this and `settings_set` changes it. The quiet hours of `settings_set` replace those of `workspace.person_set`. To turn off the answers of one agent, use `agent.notify`.

There is no route that sets a level. Write the lists with `config.set` and the key `notify.alerts` (the value is the JSON object) for all workspaces, or with the `alerts` field of the workspace, agent, and job patch actions. `notify.alerts` takes effect at once. `config.unset` with the key `notify.alerts` removes it.

Presets: `groups` returns `presets`, each with an `alerts` value that the user can start from. `everything` is empty. `matters` puts the kinds of usage, backup, update, and skill notices in `inbox` and `pause_ended` in `off`.

Example: the user asks to stop the note "claude-zai resumed" and to keep the other usage notes in the inbox only.
1. Call `groups` and find the kind in the `usage` group: `pause_ended`.
2. Call `config.set` with `key: notify.alerts` and `value: {"inbox": ["usage"], "off": ["pause_ended"]}`.
3. Call `route` with `kind: pause_ended` and check `level: off` and `level_source: global`.

A digest is one email for each person, at the times of `daily_at` (default `08:00, 18:00`), for all workspaces. It holds what waits for the person, the jobs that stopped, and the news. The news of the jobs (`jobs` group) waits for it. News that an agent sends from a chat to a person who is not in that chat does not wait.

## Actions

### send
Put news in the Inbox of people. News from a chat goes out at once to each person in `to` who is not in that chat, on the channels of the order of that person. The quiet hours hold. Other news waits for the next digest: news of a job with no chat, news to a person who is in the chat, and news from a chat with a member that Trebi does not know. For a decision, use `request.create`. For an email, use `email.send`. For an answer that you need, use `question.ask`.

The reply is `{"ids": [...], "people": [{"person","inbox_id","state","via","at","silent","text"}]}`. `text` tells in one line what happened for the person. `state` is `sent` (the message went out on `via`), `app` (a notice went to the app), `waiting` (no message yet; the next try is at `at`), `sending` (the send is not done yet), `digest` (no message; the news waits for the next digest at `at`), `inbox` (no message; the news is only in the Inbox), or `failed`. Do not say that a person has a message unless `state` is `sent`.
- `title` (string, required): one line that tells the news, at most 120 characters.
- `workspace` (string, optional): workspace name or id. A run and an assistant have their own.
- `agent` (string, optional): the agent that tells the news. A run has its own.
- `to` (array, optional): people of the workspace, by name. Empty is the people of the agent, or the admins with no agent.
- `text` (string, optional): the details in Markdown, at most 10,000 bytes.
- `artifact` (string, optional): a page that the item opens: an id, a name, or `name@n`.
- `key` (string, optional): replace the open item with the same key.
- `urgent` (boolean, optional): send a notice to the app now, also in quiet hours.

### digest
Show the next digest of a person and send nothing. The reply is `{"person","to","next","empty","subject","parts":[{"title","lines":[{"title","label","ends","link"}],"more"}],"direct"}`. `empty` says that nothing is new, so no digest goes out.
- `person` (string, optional): the name of the person. It is required when more than one person has items.

### digest_send
Send the next digest of a person now. The input and the reply are those of `digest`. An empty digest is not sent.
- `person` (string, optional): the name of the person.

### route
Read the resolved route. The reply is `{"steps": [{"via","to","targets","problem"}], "source", "kinds": [{"kind","group","level","source"}], "level", "level_source"}`. A step with a `problem` is skipped at send time: `email_off`, `no_contact`, `unknown_connector`, or `no_channel`. `kinds` has one row for each alert kind. `source` is the layer that sets the level: `job`, `agent`, `workspace`, `global`, or `default`. `level` and `level_source` show only when `kind` is set.
- `workspace` (string, optional): workspace name or id.
- `agent` (string, optional): agent name, for example `cmo`.
- `job` (string, optional): job name. Needs `workspace`.
- `kind` (string, optional): an alert kind, for example `usage_warning`. The reply then gives its `level` in the scope. An unknown kind returns `validation` with `field: kind`.

### groups
List the eight alert groups. The reply is `{"groups": [{"group","label","description","kinds"}], "presets": [{"preset","label","alerts"}]}`, in display order. Each kind is `{"kind","label","locked","no_message","default_off","today","last_title"}`: `locked` kinds cannot be `off`, `no_message` kinds never send a message, `today` counts the alerts since midnight on this machine, `default_off` kinds are off when no layer names them, and `last_title` is the newest title. `default_mode` on a group is its mode when a person sets none. It takes no input.

### person
Read the notification order of one person. The reply is `{"rail": {order, quiet, daily_at, groups}, "source", "urgent": {payment, deadline, new_person, agent_says}, "problems": [{"step","code","message"}]}`. `source` is `set` or `default`. `rail` is the order that Trebi uses, so it is the default when the person set none. A problem is on a step (`step` is its index) or on the person (`step` is -1). The codes are `bad_via`, `delay_down`, `too_many_steps`, `locked_off`, `admin_group`, `bad_group`, `bad_time`, `no_push_plan` (an app step that sends no push: no cloud link or no plan), `no_phone` (the person has no paired device), and `no_contact` (the person has no address or no id on that channel).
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

### settings
Read what a person gets on the own devices. The reply is `{"answers","quiet":{"from","to","zone"},"devices":[{"id","name","platform","this","in_use","used_at","notify"}]}`. `answers` says that the person gets a notice when an agent answers. A `quiet` of `null` means no quiet hours. The device `local` is this machine.
- `person` (string, optional): the name of the person. Empty is the owner of this machine.

### settings_set
Change what a person gets on the own devices. A field that the input does not name keeps its value. The reply is that of `settings`.
- `person` (string, optional): the name of the person. Empty is the owner of this machine.
- `answers` (boolean, optional): a notice when an agent answers. A question of an agent always gives one.
- `quiet` (object, optional): `{from, to, zone?}`, for example `{"from": "22:00", "to": "07:00"}`. `null` turns the quiet hours off.
- `devices` (array, optional): `[{id, notify}]`, the switch of each device by its id from `settings`.

## Related guides

`inbox-and-alerts`
