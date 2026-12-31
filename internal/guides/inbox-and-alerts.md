---
topic: inbox-and-alerts
title: Inbox and alerts
description: Choose between an email, news, and a request, drain the inbox, handle approvals, tell people news, read and send the digest, read the alert feed, set the alert route, and retry failed sends.
---

# Inbox and alerts

The inbox is a queue you drain. Alerts are a read-only feed of every firing.

## Email, news, or a request

Choose the command by what the person must do:

| The person | Command | What happens |
|---|---|---|
| must decide something | `trebi request create` | An item under "Needs you", with the answer buttons |
| wants to know, and it can wait | `trebi notify send` | An item under "Updates", and a line in the next digest |
| must hear what a person in your chat asks you to tell them | `trebi notify send --to <person>` | An item under "Updates", and a message at once on the channels of that person |
| must know now | `trebi notify send --urgent` | The same, with a push to the phone at once |
| asked for an email, or must get it when it cannot wait | `trebi email send` | An email at once, always |

## News and the digest

```bash
trebi notify send --title "The pool filter is due" --text "Order **two** filters."
trebi notify send --title "The weekly report is ready" --artifact weekly
trebi notify send --title "Prices of today" --key prices --to Emma
trebi notify digest show            # the next digest of the one person with items
trebi notify digest send Fritz      # send it now
trebi notify settings               # the notifications on your devices, and the quiet hours
trebi notify settings --quiet 22:00-07:00 --answers off
trebi workspace person set <ws> Fritz --daily-at 08:00,18:00
```

`--title` is one line of at most 120 characters. `--text` is Markdown of at most 10,000 bytes. For more, save an artifact and name it with `--artifact`. In a run, the workspace and the agent come from the run. With no `--to`, the news goes to the people of the agent. `--key` replaces the open item with the same key, so news that repeats is one item. To send an email, use `trebi email send`.

News goes out at once when you send it from a chat and the person that it names is not in that chat. Trebi uses the channel order of the person, for example WhatsApp or email, and the quiet hours hold. Other news waits for the digest: news of a job with no chat, news to a person who is in your chat, and news from a chat with a member that Trebi does not know.

The command prints one line for each person. With `--json`, `people` has the `state` of each person:

| State | What happened |
|---|---|
| `sent` | The message went out on the channel in `via` |
| `app` | A notice went to the app of the person |
| `waiting` | No message was sent yet. Trebi tries at the time in `at` |
| `sending` | The send is not done yet |
| `digest` | No message was sent. The news waits for the next digest |
| `inbox` | No message was sent. The news is only in the Inbox |
| `failed` | The send failed. The news is in the Inbox |

Do not say that a person has a message unless the result says `sent`. For each other state, tell what the line says. Do not send the same news again on a different channel.

A person gets one digest for all workspaces, at 08:00 and 18:00 when the person set no times. It has three parts: what waits for the person, the jobs that stopped, and the news. Each part shows at most five lines, then a count for each label. With nothing new, no digest goes out. An item that the person saw is not news.

Each item has a `label`: the folder of its job, else the title of its agent, else `Apps` or `Trebi`. The Inbox and the digest group by it. Set the folder with `trebi job move <job> <folder>`.

## Inbox

```bash
trebi inbox ls --needs --json      # the items that need you
trebi inbox ls --updates --json    # the news
trebi inbox ls --unread --json
trebi inbox ls --kind approval --json
trebi inbox ls --done --json
trebi inbox ls --person Fritz --json
trebi inbox show <id> --json
trebi inbox read <id>...
trebi inbox unread <id>...
trebi inbox archive <id>...
trebi inbox archive --all --kind health
trebi inbox unarchive <id>...
```

Each item names its people (`people`: a name and a role, `admin` or `member`). Failures, health, usage, and updates are for the admins. An approval or a request is for the people of its agent. A question is for the person it names, or for the people of its thread. The phone of a person shows only the items that name the person. `trebi inbox ls --person <name> --json` lists the items of one person.

Kinds: `approval` | `request` | `failure` | `health` | `watchdog` | `escalation`. An item is open (in the inbox) or Done. Read state is separate from Done state. `archive` moves items to Done; `unarchive` moves them back. `--all` acts on every open item, or one kind with `--kind`. Trebi closes an item when its cause goes away (`done_by: system`). An archive of an open approval, request, or question needs `--yes`: the run or the question still waits after the archive. `needs_action` marks an open approval, an open request, and an open blocker or critical alert. Trebi deletes a Done item after `inbox.done_retention` (default 720h).

## Approvals (runs)

An approval inbox item points at a blocked run. Decide on the run:

```bash
trebi runs approvals --state pending --json
trebi runs approve <id> --decision allow
trebi runs approve <id> --decision deny
```

A pending row carries the question the agent asked. See `trebi guide runs-and-debugging`.

## New skills (agents and jobs)

When an agent or job run creates a skill, an approval item of alert kind `skill_created` opens. The body holds the note of the run and the scope. The actions are "Change scope…", "Open", and "Approve" (only when the skill is pending). A pending skill does not reach runs until a person approves it:

```bash
trebi skill approve <name> --scope agent --owner <agent> --workspace <ws>
trebi skill move <name> --scope agent --owner <agent> --workspace <ws> --to-scope workspace --to-owner <ws>
```

The item closes when the skill is approved, moved, or deleted. See `trebi guide skills-secrets-config`.

## Requests (jobs)

A request inbox item points at a request that a job run opened. `request_id` on the item names it. Answer the request, not the item: Trebi closes the item when the request closes.

```bash
trebi inbox ls --kind request --json
trebi request show <request_id>
trebi request answer <request_id> approve
trebi request dismiss <request_id>
```

An email reply to the request mail also answers a request with one form: `approve` or `reject` on the first line, or one option for a `choose` form. Any other reply goes to the job as a message. A request with more forms takes no answer by mail. The approval of a call that messages people also takes no answer by mail; open the link in the mail to approve it in Trebi. See `trebi guide requests`.

## Questions (chats)

A question that a job or an agent asked a person in a chat is a `request` item of alert kind `question`. The title is the question. `subject` is `question/<question id>`. The item closes when the job records the answer, or when the question is closed or expired. A reply in the chat does not close it: the job records the answer.

```bash
trebi question show <question id>
trebi question answer <question id> --text "<answer>"
trebi question close <question id> --reason "<why>"
```

The person can also answer in the app. See `trebi guide agents`, "Ask and close a question".

## Held mail (email replies)

An agent that sends mail can get a reply. The reply reaches the agent when the sender is already on the thread and the safety check passes. A reply from a new sender, a reply that the check holds, and a reply whose check did not finish wait in the inbox as an `email_held` item. The agent does not read a held reply.

```bash
trebi email held --json
trebi decisions show <decision_id>
trebi email release <id> --scope once      # this mail only
trebi email release <id> --scope thread    # also trust the sender in this thread
trebi email release <id> --scope sender    # also add the address to contacts of the agent
trebi email release <id> --scope domain    # also add @domain to contacts of the agent
trebi email ignore <id>
```

Only the user releases or ignores held mail. When the check found a risk, the release needs `--yes`: tell the user the reasons first. A release records `disagree` on the decision, and an ignore records `agree`. `trebi decisions stats` shows how often the check agrees with the user.

## Held sends (messages to a new person)

An agent that sends mail to a person outside its `contacts` does not get a refusal when `contacts_other` is `ask` (the default). The send waits in the outbox, and the inbox shows a "Message to a new person" item (`send_held`). The agent gets an answer at once and continues its task. It must not send the message again.

```bash
trebi outbox ls --held --json
trebi outbox release <id>                 # send this message once
trebi outbox release <id> --allow contact     # send it and add the room, person, or address to contacts of the agent
trebi outbox release <id> --allow parent      # also allow the whole group (<slug>:@<id>) or the whole domain
trebi outbox release <id> --allow connection  # also allow every room of the connection (<slug>:*, bot connections only)
trebi outbox cancel <id>                  # do not send
```

The inbox item offers one button for each level that fits the held send. The default button is the group or the domain when the row has one, else the contact. A release with a level also sends the other held messages of the same agent that the new entry allows. Only the user decides. If nobody decides in 7 days, Trebi does not send the message. An agent with `contacts_other: block` gets a refusal and nothing waits.

## Alerts

```bash
trebi alerts --since 2026-08-01T00:00:00Z --json
```

Alerts are a log, not a queue — reading them does not drain the inbox.

## Alert routes

An alert goes along a route: an ordered list of steps `{via, to}`. `via` is `email` or a connector with a `channel` block. The first step that sends stops the route. A failed step moves the alert to the next step. When no step is left, the item stays in the inbox with `delivery: failed` and a `view_outbox` action. `inbox show` lists the `deliveries` of the item.

The route comes from the first layer that sets `notify`: the job, the owner agent, the workspace, then the global config. With no layer set, the route mails the recipients. `notify: []` sends nothing. The recipients are the `alerts.to` list. They follow the same order. With no `alerts.to` in any layer, the recipients are the people with the admin role of the workspace (the persons with `role: admin` under `trebi.yaml` `people`). The word `admins` in `alerts.to` stands for those people. An alert with no workspace, such as a harness or machine alert, goes to the admins of each workspace that it affects. A connection alert goes to the workspaces that see the connection. Each address gets one mail, and that mail shows all addresses to each reader. Doctor reports `workspace_no_admin` for a workspace with no admin; its message names the command that gives the workspace one.

```bash
trebi notify route --workspace <ws> --job <job> --json
trebi notify route --workspace <ws> --kind usage_warning   # the level of this kind
trebi notify groups
trebi notify test --workspace <ws>
trebi notify test --workspace <ws> --step 1
trebi config set notify.route '[{"via":"whatsapp","to":"+15551234567"},{"via":"email"}]'
trebi workspace set <ws> --notify '[{"via":"email","to":"admins"}]' --alerts '{"to":["ops@acme.com"]}'
trebi job patch <job> 'notify=[]' --workspace <ws>
```

For email, `to` is `recipients` (the default), `admins` (the admins of the workspace), or one address. For a connector, `to` is the channel ref. A step with a `problem` (`email_off`, `no_contact`, `unknown_connector`, `no_channel`) is skipped, and doctor reports `notify_route_invalid`. `notify test` sends one message per usable step, with one attempt each, and does not stop at a failure.

## Alert levels

An alert kind belongs to one of eight groups: `failures`, `needs_you`, `jobs`, `health`, `usage`, `updates`, `email`, `apps`. `trebi notify groups` lists each group with its kinds, the alerts of today, and the presets. Each kind has one level:

- `message` (the default): the item shows in the inbox and Trebi sends it along the route.
- `inbox`: the item shows in the inbox only. The item shows `delivery: level_inbox`, and the bus event `alert.delivered` has `status: level_inbox` and `level_source`.
- `off`: Trebi shows nothing. It keeps one closed item for the kind, subject, and day (`done_by: off`, `delivery: off`) and sends no mail, message, or push. Repeats fold into that item. An open item of the kind closes.

The `alerts` key sets the levels: `{to: [...], on: [...], inbox: [...], off: [...]}`. The lists hold group names and kind names. The key works in `trebi.yaml`, `AGENT.md`, and `JOB.md`. In one layer, a kind entry beats a group entry. The nearest layer decides: the job, then the owner agent, then the workspace, then the global config key `notify.alerts`. The global key holds only the three lists, no `to`. With no layer, the level is `message`. The phone push follows the item: `message` and `inbox` push, `off` does not.

A kind that needs a person is locked: `waiting`, `request`, `route_wait`, `artifact_access`, `app_approval`, `send_held`, `tool_needed`, `email_held`, `agent_proposal`. A kind entry for it in `off` is an error. A group in `off` sets its locked kinds to `inbox`. The kind `doctor` (Trebi finds a problem in its setup) never sends a message; `off` closes its open items and stops new ones.

```bash
trebi config set notify.alerts '{"inbox":["usage"],"off":["pause_ended"]}'   # all workspaces
trebi config set notify.alerts -                          # remove the key
trebi workspace set <ws> --alerts '{"off":["updates"],"inbox":["harness_backup"]}'
trebi workspace set <ws> --alerts null                  # remove the key
trebi job patch <job> 'alerts={"on":["usage"]}' --workspace <ws>
trebi agent patch <agent> 'alerts={"off":["health"]}' --workspace <ws>
```

`alerts` is a protected key: an agent run that patches itself gets a proposal for a person to decide. The old `contact` key is an error: use `alerts.to`.

## Outbox

Every outgoing message is an outbox row: a channel reply, an email, or an alert mail. A failed attempt keeps the row `pending` with its `error` and `next_attempt_at`. After the last attempt the row is `failed`, and a `send_failed` failure item opens in the inbox.

```bash
trebi outbox ls --status failed --json
trebi outbox ls --kind email --workspace <ws> --json
trebi outbox ls --batch <batch-id> --json
trebi outbox show <id> --json
trebi outbox retry <id>
trebi outbox cancel <id>
```

`retry` takes a `failed` or `canceled` row. `cancel` takes a `pending` or `failed` row. A sent row resolves its `send_failed` item.

A batch is a group of rows that go out with one pace, and each row has `batch_id`. Only the first open row of a batch can go out: after a random gap from the send before it, and only in the window of the batch. `next_attempt_at` is the earliest time of that row. `cancel` stops one row, and the next row of the batch then goes first.

## Daily triage

```bash
trebi doctor --json
trebi inbox ls --unread --json
trebi runs approvals --json
trebi runs list --status failed --limit 20 --json
```

Health and logs: `trebi guide observability`.
