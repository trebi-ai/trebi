---
topic: artifacts
title: Artifacts
description: Save reports and email drafts as versioned artifacts, send them, and ask for changes.
---

# Artifacts

An artifact is one named document in a workspace: a weekly report, a table, a chart, or an email draft. Each edit session makes one numbered version. A pinned or sent version never changes, so a link in an old mail always shows what that mail said. The user reads artifacts in the Artifacts screen of the UI.

## Save from a run

A run saves a file of its working folder:

```bash
trebi artifact put weekly-report --from report.md --title "Weekly report" --note "Week 41"
```

- The name is lowercase letters, digits, and dashes. Each job, agent, and the assistant has its own names in a workspace.
- The kind comes from the file name: `.md` is `markdown`, `.html` is `html`, `.csv` is `table`, `.json` is `json`, `.svg` is `svg`, an image is `image`, `.pdf` is `pdf`. Set `--kind` to change it. `--kind email` makes a draft.
- The artifact belongs to the job or agent of the run. A later run of the same job or agent can save a new version. Another job cannot.
- Without `--from`, the command reads stdin.

A job can also name its files in `JOB.md`. At the end of a complete run, Trebi saves each file that the run did not save itself:

```yaml
artifacts:
  - path: report.html          # relative to the working folder, required
    name: weekly-sales         # default: the file name without the extension, as a slug
    title: Weekly sales report # default: the name
```

A file that is missing at the end of the run sets the outcome note of the run and opens an inbox item. The run status does not change.

## Pages with many files

A version can hold many files, for example a page with `index.html`, `app.js`, and `style.css`. Save a folder, or name each file:

```bash
trebi artifact put site --dir ./site --title "Site"
trebi artifact put site --from app.js --path app.js --base 3
trebi artifact put site --remove old.js --base 3
trebi artifact put site --dir ./site --mode replace --base 3
```

- A save has a mode. `patch` (the default) keeps the files that the save does not name. `replace` drops them. `--remove <path>` drops one file, and you can repeat it.
- A path uses `/`, has no `..`, no leading `/`, and at most 256 bytes. Two paths cannot differ only by case. The prefixes `_t/` and `__build/` are reserved.
- A bundle holds at most 512 files, 25 MiB for each file, and 256 MiB in all. A save over a limit fails with `too_large`.
- The optional file `trebi.json` is the manifest: `{"type": "app", "entry": "index.html"}`. The entry is the file that Trebi shows first. With no manifest, the entry is the only file, else `index.html`. Without a manifest, a bundle is a page with no extra rights.
- `--dir` skips `.git`, `node_modules`, and `.trebi`. Inside a run, `--dir` reads the folder from the working folder of the run. Outside a run, the command sends the files in requests of at most 32 MiB. All requests go into one version.
- An app bundle has a `trebi.json` with `"schema": "trebi-app/1"`. A save of an app runs the app check on the whole bundle first, and a failed step fails the save with the output of that step. Thus the command sends an app bundle in one request of at most 46 MiB. The save runs the check, so a separate `trebi app check` is not needed. Outside a run, `--dir` and `--from` read the files on this machine and send the bytes, also for pictures.
- `--from` with no `--path` is the one-file form. It replaces the one file of the artifact. On an artifact with many files it fails: add `--path`.

List and read the files of a version:

```bash
trebi artifact files site@3              # path, size, type
trebi artifact cat site@3 app.js         # print one file; -o <file> writes it
```

Check a folder and build a portable copy. Both are stateless commands of `trebi-artifacts`, so they work with the daemon down:

```bash
trebi artifact check ./site              # the tier, the kind, the entry, and the files
trebi artifact check ./site --json
trebi artifact build ./site --portable --out ./out   # a copy that opens with no host
```

## Libraries and links

A person opens a page through a content link, `/a/<cap>/`. The link holds a signed token for one version and works for 12 hours. Print one with `trebi artifact link site@3`; it prints the host link `/h/<cap>/` too. The link needs no login, so share it with care.

The host page at `/h/<cap>/` frames the page and speaks to the bridge for it. It may call only the two bridge routes of that artifact: `/v1/artifacts/<id>/bridge` and `/v1/artifacts/<id>/bridge/confirm`. Its policy allows no other `/v1` route. The page in the frame keeps the sandbox of its content link and its opaque origin; the host page never gives it the origin of Trebi.

The page runs in a sandbox with no origin. Use relative paths to load the other files of the bundle: `<script src="app.js">`, `<link href="styles.css">`, `<img src="assets/logo.svg">`.

- Scripts, styles, and fonts can load from these hosts: `cdnjs.cloudflare.com`, `cdn.jsdelivr.net`, `unpkg.com`, `cdn.tailwindcss.com`, `fonts.googleapis.com`, `fonts.gstatic.com`, `code.jquery.com`, and `cdn.plot.ly`. Images and media load only from `data:`, `blob:`, and the files of the bundle.
- `fetch` and `XMLHttpRequest` reach only the files of the bundle. The page cannot call another host, submit a form, or open a frame.
- The folder `/_t/` of the daemon is allowed for the libraries that Trebi serves. See "Elements".

## React pages

A React page is one `.jsx` or `.tsx` file with a default export component that needs no props. Save it as one file. Trebi makes it an app.

```bash
trebi artifact put dashboard --from Dashboard.jsx --title "Dashboard"
```

- Trebi builds the page when you save. A compile error fails the save. The error names the file, the line, and the column, for example `files.Dashboard.jsx:12:5`. Fix the line and save again.
- A bundle can hold more files. Add `trebi.json` with `"entry": "src/App.jsx"`. A relative import (`./chart.jsx`, `./data.json`, `./app.css`) joins the build.
- A bare import must be one of these packages: `react`, `react-dom`, `lucide-react`, `recharts`, `lodash`, `d3`, `mathjs`, `papaparse`, `xlsx`, `chart.js`, the shadcn/ui components at `@/components/ui/<name>` (`button`, `card`, `dialog`, `table`, `tabs`, and more) with `@/lib/utils`, `@trebi/runtime`, and `@trebi/elements`. The packages `three`, `plotly`, `@tensorflow/tfjs`, `tone`, and `mammoth` load from `cdn.jsdelivr.net`, so they need a network. Any other package fails the save, and the error lists the packages that you can use.
- Style with Tailwind classes. Trebi embeds Tailwind, so the page works with no network.
- The `t-*` elements work in JSX. See "Elements". Import `@trebi/elements` once, for example `import "@trebi/elements"`.
- A render error shows its message and stack in the page and goes to the host as the `page.error` event.
- The files that you list with `trebi artifact files` are your source files. The build is not one of them. The path prefix `__build/` is reserved.

## Change an artifact

Read the latest version before you change it. Then save with `--base`:

```bash
trebi artifact get weekly-report > report.md
# edit report.md
trebi artifact put weekly-report --from report.md --base 3 --note "Fix the totals"
```

When a newer version exists, the save fails: "Version N is newer. Read it with `trebi artifact get <name>`, then save with `--base N`." Merge your change into version N and save again.

## Change one file

To change a few lines of one text file, use `edit`. It needs no download and no full save:

```bash
trebi artifact edit site --path app.js --base 3 --old "const rate = 1" --new "const rate = 2"
trebi artifact edit site --base 3 --edits changes.json     # a list of {"old": "...", "new": "..."}
```

- Each `--old` text must occur exactly once in the file. When it occurs 0 or 2 or more times, the edit fails and tells which edit. Add more text around it.
- The edits apply in order. When one edit fails, nothing saves.
- `--path` defaults to the entry file. A file that is not text fails.
- The edit starts from `--base`. When a newer version or revision exists, it fails as `put` does. Add `--base-rev` to check the revision of the version too.

## Read

```bash
trebi artifact ls                      # newest first; --owner, --kind, --q
trebi artifact show weekly-report      # the artifact and its versions
trebi artifact get weekly-report@2     # the content of version 2
trebi artifact ls --run <run-id>       # the versions that one run saved
```

## Email drafts

An `email` artifact is a mail that waits for the user. Its content starts with a header block with `kind: email`:

```markdown
---
kind: email
from: gmail-work
to: [ops@example.com]
cc: [lead@example.com]
subject: Weekly sales
in_reply_to: <msg-id@example.com>
---
Hello team,

The numbers for week 41 are below.
```

- `from` is `trebi` (the email channel of the workspace) or the slug of a mailbox connection, for example `gmail-work`.
- `trebi artifact send <name>` sends the latest version. `--draft` saves it to the drafts of the mailbox instead.
- A mailbox connection sends through its `send` operation. The user sets each operation to `on`, `ask`, or `off`. In state `ask`, the send of an agent opens a request and fails with `approval_required`. End the turn. The run continues when the user approves; then send again with exactly the same input. One approval allows one send. A changed input, or a second send, opens a new request.
- The email channel sends to the people with the admin role of the workspace and to the `contacts` of the sender. A person also reaches the workspace contacts. A job also reaches the `allowlist` of its own routes on the email connection and the `contacts` of its owner agent.

## Send a report

```bash
trebi email send --workspace ws1 --to ops@example.com --artifact weekly-report
```

Trebi makes the mail from the version: a Markdown report becomes the body with a link "Open the full report", a short HTML report becomes the body, a long one gets a summary and the full file as an attachment, and another kind becomes an attachment. The default subject is the title. `trebi artifact deliveries <name>` lists the mails that sent the artifact. Trebi never deletes a version that a mail sent.

## Talk about an artifact

Each artifact has one chat with its owner. The user opens it from the artifact page with "Chat with <owner>", or with:

```bash
trebi artifact chat weekly-report        # prints the conversation id, "new" or "existing"
trebi artifact ask weekly-report "Add the totals per region"
```

The chat goes to the conversation that saved the newest version. When there is none, Trebi makes a conversation with the agent that owns the artifact, or with the workspace assistant for a job or assistant artifact. The first chat or ask stores the chat on the artifact (`conversation_id`), and later calls reuse it. `ask` sends the text to the same chat as a message of the user, so the reply stays in the chat and does not go out by email. `trebi artifact ls --conversation <id>` lists the artifacts of a chat. A run cannot chat or ask.

The owner reads the version and saves a change from the chat:

```bash
trebi artifact get weekly-report@3
trebi artifact edit weekly-report --base 3 --old "Q2" --new "Q3"
trebi artifact put weekly-report --from report.md --base 3
```

## Versions and pins

Trebi keeps the newest 10 versions of each artifact. It never deletes a pinned version or a version that a mail sent. Those versions do not count toward the 10. All saves of one run make one version. Saves of one writer less than 30 minutes apart make one version too. `trebi artifact pin <name>@<n>` keeps a version; `--off` removes the pin. Only the user can pin. Each save returns a `rev` that counts the saves into one version. A save with `--base-rev` fails when the `rev` of the latest version is different.

## Refresh and send on a schedule

A dataset with a `source` gets its rows from a read-only connection operation. A refresh runs the source with no AI model and writes a new data version. See "Datasets" for the manifest.

```bash
trebi artifact refresh sales-dashboard                     # all datasets with a source
trebi artifact refresh sales-dashboard --dataset deals --input period=30d
```

- A `params` list in `trebi.json` names the values that a person can change. A source input uses a parameter as a whole value: `"days": "{param.period}"`. Each param has `name`, `label`, `type` (`enum`, `date`, or `number`), and for an enum `options`, `values`, and `default`.
- A dataset with `"refresh": "@every 1h"` (or a 5-field cron line) refreshes on that schedule. Trebi sets the schedule when it saves the version.
- Until the user allows a source, a refresh fails with `pending_access`. See "Apps: what a page can use".
- An agent can refresh one dataset once a minute. A sooner refresh fails with `rate_limited`.

The user can send an artifact by email on a schedule. Each send refreshes the datasets with a source first. A mail of an artifact with datasets has one line for each dataset and a link to the page.

```bash
trebi artifact schedule sales-dashboard --cron "0 9 * * 1" --timezone Europe/Berlin --email ops@example.com
trebi artifact schedule sales-dashboard --every 24h
trebi artifact schedule sales-dashboard --off
```

Only the user can schedule.

## Share on a link

The user can share an artifact on a link that needs no Trebi account. The cloud holds a copy of the files. Sharing needs the Pro Cloud plan and a linked machine. Without them, the call fails with `plan_required` (402) or `not_linked` (409).

```bash
trebi artifact share sales-dashboard --public                        # anyone with the link
printf '%s' "$PASSWORD" | trebi artifact share sales-dashboard --password-stdin --expires 30d
trebi artifact share sales-dashboard --generate                      # print a new password once
trebi artifact share sales-dashboard --saved-password Clients        # use a saved password
trebi artifact share show sales-dashboard
trebi artifact share message sales-dashboard                         # the text to send to a viewer
trebi artifact share sales-dashboard --version 3 --data live         # change the settings
trebi artifact share sync sales-dashboard
trebi artifact share stop sales-dashboard
```

- Each artifact has one share. `share` makes it, or changes it when it exists.
- The access is `public`, `password`, or `saved`. A new share needs one access flag: `--public`, `--password-stdin`, `--generate`, or `--saved-password <name>`. A change with no access flag keeps the access.
- `public`: anyone with the link can read the page. A public share takes no actions; set `--actions` to none first.
- `password`: a one-time password. It has at least 8 characters. Read it from stdin, never from an argument. Trebi keeps no copy. `--generate` makes one and prints it once, with a link that holds the password after `#pw=`. The page fills the password field from that link, and the part after `#` never goes to a server.
- `saved`: a saved password that many shares can use. Trebi keeps it on this machine.
- A new password ends the open sessions of the viewers.
- `share message` prints the title, the link, and the password. For a one-time password, give it with `--password-stdin`.
- A share of an app sends only the files in the folder of its entry and a short `trebi.json`. The source, tests, migrations, lock file, and skill outside that folder stay on this machine. The service, the records, and the tools of an app do not work on a cloud link.
- An app needs a full security review of its exact version before it goes to a link. The order is: review, fix, share. Run `trebi app review <app> --full --wait`, change the app when the review finds a serious problem, and then share it. Without a review that passed, the call fails with `review_required` (409). `details` has `version`, `state` (`none`, `queued`, `running`, `failed`, or `blocked`), `reason`, and `high`. Other artifacts need no review.
- When a share of an app is refused, the assistant tells the user the state and what it can do: start the review for `none` or `failed`, wait for `queued` or `running`, or fix the problem for `blocked`. Trebi has no way around a serious problem.
- A share of an app that follows the newest version stays on the last version that passed. Trebi starts the full review of each new version after 10 minutes with no change, and sends the version when it passes. `held_version` on the share is the version that waits.
- When the user turned the security reviews off (`apps.security_review` is `false`), an app needs no review for a link. Only a person changes that. See the guide `apps`.
- A share follows the newest version. `--version N` shows only version N, and that version is never pruned.
- `--data copy` (default) shows the data copy that Trebi sends after each data change. `--data live` reads this machine while it is online and falls back to the copy.
- `--actions` lists the changes that a viewer can make: `data:<dataset>`, `db:<collection>`, `<connection>.<operation>`, `comments` (add comments), or `assets` (add pictures and files). The page must declare each one; a doc has `comments` with no declaration. A connection operation must be allowed by the user first. The default is none. The `ask` capability is always off on a share.
- `--expires` is `7d`, `30d`, or `never` (default).
- A share makes a page public. The assistant must ask the user first, and then repeat the call with `--confirm` (`confirm: true` in MCP). Stopping a share also needs it.
- A job run or an agent run cannot share, stop, or change a share (403 `forbidden`). Save the artifact, and then tell the user that it is ready to share, or send it with `trebi email send --artifact <name>`.
- The state is `active`, `syncing`, `failed`, or `stopping`. Trebi syncs after each new version and each data change. A failed sync tries again every 5 minutes. An upload can take up to 15 minutes; it continues when the caller goes away.
- `share stop` ends the link at once. When the cloud does not answer, the state is `stopping` and Trebi tries again. Deleting the artifact waits for the stop.

### Saved passwords

A saved password has a name, for example `Clients`. Many shares can use it. Change it once, and all its shares need the new password.

```bash
trebi artifact share password list
trebi artifact share password add Clients                 # Trebi generates the password
printf '%s' "$PASSWORD" | trebi artifact share password add Partners --password-stdin
trebi artifact share password change Clients --generate --yes
trebi artifact share password rename Clients "Key clients"
trebi artifact share password reveal Clients
trebi artifact share password delete Clients --yes
trebi artifact share password generate                    # print a new password; save nothing
```

- The name has 1 to 60 characters and is unique, with no difference between upper and lower case. A command takes the name or the id (`spw_...`).
- `add` with no flag generates the password and does not show it. Use `reveal` to read it.
- `change` ends the sessions of the viewers of all its shares. An assistant or an agent must ask the user first.
- `delete` fails with `in_use` (409) while a share uses the password. Change those shares first. An assistant or an agent must ask the user first.
- Only the user can reveal a saved password, in the UI, the CLI, or the phone app. An assistant or an agent gets 403. The MCP surface has no reveal action.
- The value is a secret of this machine (`share_password_<id>`). The user cannot edit it on the Secrets page.
- MCP actions: `share_passwords`, `share_password_add`, `share_password_change`, `share_password_delete`, and `share_password_generate`. `share` and `share_update` take `access` and `saved_password`.
- Events: `share_password.created`, `share_password.updated`, and `share_password.deleted`. A change of the password also emits `artifact_share.updated` for each share that uses it.

## Apps: what a page can use

An app is a bundle with a `trebi.json` manifest. The manifest names the connection operations that the page uses. The user must allow each operation for the artifact. The access belongs to the artifact, not to one version.

```json
{
  "entry": "index.html",
  "capabilities": {
    "connectors": {
      "read": [{"connection": "hubspot", "operation": "deals"}],
      "write": ["hubspot.update_deal"]
    }
  },
  "datasets": {"deals": {"source": {"connection": "hubspot", "operation": "deals"}}}
}
```

- Each entry is `{"connection", "operation"}` or the text `connection.operation`. An operation under `read`, and the `source` of a dataset, must be read-only. An operation under `write` can change data.
- A save of the user allows all operations of the save. A save of a run, a job, or the assistant adds each new operation as `pending`. The user gets one inbox item for the artifact, with the buttons Allow and Deny. An operation that is already allowed or denied keeps its state.
- `trebi artifact access <name>` lists the operations with their state, the mode, and the gate of the connection.
- `trebi artifact access allow <name>` and `trebi artifact access deny <name>` decide every pending operation. Add `--op <connection.operation>` (repeat it) to decide only some.
- An app is not decided here. `trebi artifact access allow <app>` and `--state` answer 409 for an app: its approval decides its operations. Allow the app with `trebi app allow <app>`, or on its page.
- `trebi artifact access set <name> <connection.operation> --mode allow` lets the page run that write with no dialog, for this artifact only. The gate of the operation of the connection does not change. `--state denied` takes the access back. A read operation has no mode.
- Only the user can allow, deny, or change the access. An agent gets `forbidden`.

### Records (the db capability)

A page keeps its own documents with the `db` capability. The manifest declares each collection and its scope. A `shared` collection has one set of documents. A `viewer` collection has one set for each viewer.

```json
{"capabilities": {"db": {"collections": {"notes": {"scope": "viewer"}, "settings": {"scope": "shared"}}}}}
```

- A collection name starts with a letter and uses `a` to `z`, `0` to `9`, `_` and `-`. A page cannot use an undeclared collection.
- A document is JSON of at most 64 KiB. An artifact holds at most 10,000 documents and 16 MiB. The page gets `too_large` over these limits.
- A put with `if_revision` fails with `conflict` when the stored revision differs. The value `0` means that the document must not exist.
- `trebi artifact records <name> [--collection <name>] [--viewer <id>]` lists the documents. Only the page changes them.

### Datasets (the data capability)

A dataset holds rows as Parquet files. The daemon writes them. A page reads them with HTTP range reads through its content link, so a table of millions of rows needs no download of the whole file. Declare the capability with `"data": {}`.

```json
{
  "capabilities": {"data": {}},
  "datasets": {
    "deals": {"source": {"connection": "hubspot", "operation": "deals"}, "columns": {"amount": "decimal(18,2)"}, "sort": "created_at", "partition": "month(created_at)"},
    "notes": {"write": true}
  }
}
```

- `source` is a read-only connection operation, as under `connectors`. `write: true` lets the page and the CLI add rows. A dataset with neither has no writer.
- `columns` gives the type of a column: `string`, `int64`, `float64`, `bool`, `date`, `timestamp`, or `decimal(p,s)`. A column with no type is read from the first 10,000 rows. A column fails the write when more than 10% of its values do not fit the type. Fewer values become null and give a warning.
- Each write makes a new data version. A data version is not an artifact version. A refresh that fails keeps the old version and shows the error. One dataset has one writer at a time. Trebi also merges the small files of a dataset in the background. That makes a data version with the same rows.
- The page reads `data/<name>/_dataset.json` and then the data files that it lists. See `trebi-artifact/1` for the layout.
- `trebi artifact refresh <name> [--dataset <dataset>]` runs the sources.
- `connectors.call` with `save_as: "<dataset>"` adds the rows of the result to a dataset with `write: true`. The result must be CSV or a JSON array of flat objects.
- The host sends the event `dataset.changed` with `{dataset, version}` to the page after each data version.
- `trebi artifact data <name>` lists the datasets. `trebi artifact data show <name> <dataset>` shows the index. `trebi artifact data rows <name> <dataset> [--columns a,b] [--offset N] [--limit N] [--version N]` reads rows. `trebi artifact data history <name> <dataset>` lists the data versions.
- `trebi artifact data append <name> <dataset> --file rows.csv` adds the rows of a CSV file that has a header line. A dataset without `write: true` gives `not_declared`.

### Ask (the ask capability)

A page asks a model with `trebi.use("ask")`. Declare it with `"ask": {}` in `capabilities`. The daemon runs the harness of the owner agent with no tools, so the page has no key and no secret. The assistant uses the default harness.

- `format` is `text` (the default) or `json`. With `json`, the page gets the parsed value.
- A page can ask 10 times each minute. Each artifact has a daily cap of tokens. A page over a limit gets `rate_limited`.
- The prompt and the data are at most 256 KiB together.
- A harness that reports no token count, such as codex, is not counted for the daily cap.

## Elements

Trebi serves the page library of `trebi-artifacts` at `/_t/elements@1/`. A page loads it with one script tag. The script loads the runtime file `trebi.js` as well. The manifest names the major version with `"elements": "1"`. A save fails when Trebi has no such version.

```html
<script type="module" src="/_t/elements@1/index.js"></script>
<t-dataset name="deals"></t-dataset>
<t-chart data="deals" height="240">
  <script type="application/json">
  {"mark": "bar", "x": {"field": "amount", "aggregate": "sum", "format": "money"}, "y": {"field": "owner", "sort": "-x"}}
  </script>
</t-chart>
```

- `t-dataset`: `name`, `src`. It reads one dataset of the manifest.
- `t-query`: `name`, `from`, `where`, `group`, `aggregate`, `sort`, `limit`, `sql`. It makes a named result that other elements use as `data`. With `sql`, the page loads DuckDB-WASM. Without `sql`, DuckDB does not load.
- `t-param`: `name`, `dataset`, `column`, `type` (`select`, `multi`, `date-range`, `number`), `default`, `label`. A person changes it, and each element on that dataset reads the filter.
- `t-chart`: `data`, `spec` (or a child `<script type="application/json">`), `option`, `height`, `values` (a JSON list of row objects in place of `data`). In a doc block, the body is the spec, plus the block keys `values` and `height`.
- `t-table`: `data`, `columns`, `page-size`, `search`, `sort`.
- `t-kpi`: `data`, `value`, `format`, `label`, `trend`.
- `t-kpi` with no `data`: `text` (the value as text), `label`, `unit`, `delta`, `tone` (`good`, `warn`, `bad`, `info`), `spark` (a JSON list of numbers for a trend line), `color` (the color of the trend line: a palette index from 1 to 8 or a color such as `#2668b8`). The delta shows as a pill in the color of the tone. A mail shows this literal form as a tile, with no trend line.
- `t-bars`: `title`, `rows` (a list of `label`, `value` or `values`, `text`, `tone`, `note`), `min`, `max`, `unit`, `format`, `band`, `ref`, `color`, `tones`, `invert`, `series`, `legend`. It draws rows of colored bars with no dataset. A row with `values` is stacked. A mail shows the same bars. A report makes them with the `bars` partial (`trebi guide reports`). The JSON Schema is at `/_t/elements@1/t-bars.schema.json`.
- `t-card`: `heading`, `href`, `subtitle`, `badge`, `tone` (`good`, `warn`, `bad`, `info`), `tag`, `facts` (a list of text or of `{"label", "value"}`), `image`, `image-source`, `text` (Markdown). `href` makes the heading and the picture a link for `http:` and `https:` addresses. A report makes cards with the `card` partial (`trebi guide reports`).
- `t-form`: `connection`, `operation`, `row-from`, `fields`, `submit-label`, `refresh`. It calls a connection operation that the manifest declares.
- `t-button`: `action` (`refresh`, `download`, `call`), `data`, `format` (`csv`, `parquet`), `connection`, `operation`, `input`.

A chart spec uses the names of Vega-Lite: `mark` (`line`, `area`, `bar`, `point`, `rect`, `arc`, `funnel`), the channels `x`, `y`, `color`, `size`, and `theta`, `filter`, `stack`, `annotate`, and `title`. `option` is a raw Apache ECharts option. It wins over the spec. The JSON Schema is at `/_t/elements@1/trebi-chart-1.schema.json`.

- Each build has one folder, `<library>@<major>`. A change that breaks a page is a new major, and Trebi keeps the older major.
- The files are part of the `trebi` program, so a page works with no network. The health answer of the daemon lists the version of each build under `elements`.
- A page cannot save a file under `_t/`.

## Docs

A doc is a Markdown document with live element blocks, for example a plan with a chart. A doc has the type `doc` in `trebi.json`. Its entry is `doc.md`. The user reads it in the doc viewer, and a person or the assistant can change it.

The manifest is `{"type": "doc"}`. Save a folder with the manifest and `doc.md`:

```bash
trebi artifact put plan --dir ./plan
```

An element block is a top-level code fence. The info string has the element name and an id. The body is the JSON of the element:

````markdown
# Plan

```t-chart #revenue
{"data": "deals", "spec": {"mark": "bar", "x": {"field": "owner"}, "y": {"field": "amount", "aggregate": "sum"}}}
```
````

- Each block needs a unique id of a to z, A to Z, 0 to 9, `_` and `-`. A save fails with `invalid` and a line number when an id is missing, used twice, or when a body is not JSON.
- A fence inside a list or a quote stays plain code.
- A doc can keep pictures and files in `assets/`. The page saves them with the `assets` capability. A file is `assets/<hash>-<name>`. The types are PNG, JPEG, GIF, WebP, SVG, and PDF.

### Reports

`trebi guide reports` has the full workflow. A report is a doc that Trebi fills from data. Add a `report` block to `trebi.json`. The agent that owns the report writes the template and the schema. The job that runs each day saves only the data.

```json
{"type": "doc", "report": {"subject": "Cars in {{.city}}", "to": ["ana@example.com"], "locale": "pt-BR"}}
```

- `report.md.tmpl` is a Go template. `schema.json` is a JSON Schema for the data. `data.json` is the data. `example.json` is optional. The `template`, `schema`, `data`, and `example` keys change these paths.
- Trebi fills `doc.md` on each save. Do not save `doc.md` yourself. With no data, `doc.md` is a placeholder.
- A data error names its path, for example `data.cars[2].price: must be a number`. A template error names its line, for example `report.md.tmpl:12`.
- Functions: `num`, `money`, `brl`, `int`, `pct`, `date`, `default`, `join`, `dict`, `list`, `json`, `md`, `add`, `sub`, `mul`, `div`, `tone`. `brl 1234.5` gives `R$ 1.234,50`.
- Partials: `card`, `kpi`, `kpis`, `table`, `callout`. Call each one on its own line. A `{{define}}` of the same name in the template replaces it. Trebi gives each block an id (`card-1`, `kpi-2`).
- Trebi copies the https `image` of each card into `assets/`: at most 30 pictures of 2 MiB each, PNG, JPEG, WebP, or GIF. A picture that fails keeps `image-source` and an empty `image`. The page shows the `image-source` address when `image` is empty.

```text
{{template "kpis" (list (dict "label" "Cars" "value" (len .cars)) (dict "label" "Average" "value" (brl .avg) "tone" "good"))}}
{{range .cars}}
{{template "card" (dict "heading" .model "subtitle" (brl .price) "image" .photo "facts" (list (dict "label" "Year" "value" .year)))}}
{{end}}
```

```bash
trebi artifact put cars --data cars.json            # saves only data.json, then fills doc.md
trebi artifact render cars --data other.json        # fills the template and saves nothing
trebi artifact render cars@3 --format html --out cars.html
trebi artifact render cars --format email --out mail.html   # the whole mail; sends nothing
trebi artifact render --dir ./cars --data other.json       # the report of a folder, with no daemon
trebi email send --artifact cars                            # to and subject come from the report
```

A mail cannot run the elements. A `t-card`, a `t-bars`, and a `t-kpi` with a literal value show in the mail. A `t-chart` with `values` or a dataset of at most 5,000 rows shows as an image, up to 8 images in one mail. Another `t-chart`, and a `t-table` with a dataset, become a table of the first 20 rows. Another element becomes a link to the report. The mail shows the https address of each card picture (`image-source`), not the copy in `assets/`. A report with no data cannot be sent. A job run always uses the subject of the report.

A job run can change only the data. A change to the template or the schema from a job fails with `forbidden`. Ask the user, the assistant, or the owner agent. A JOB.md `artifacts:` entry with the name of a report fills it with the file of the entry.

### Comments

A comment points at a block (`--block`), at a quote of the text (`--quote`), or at both. `--prefix` and `--suffix` tell equal quotes apart. A reply keeps the anchor of its thread. A comment is orphaned when its anchor is not in the version that you read.

```bash
trebi artifact comment ls plan --state open
trebi artifact comment add plan "Is this figure right?" --quote "grew by ten percent" --send
trebi artifact comment reply plan cmt_01 "Yes. The source is the July close."
trebi artifact comment resolve plan cmt_01
```

`--send` hands a comment of the user to the owner agent in the chat of the doc. The prompt has the quote and the command to answer. The owner answers with `comment reply`. An agent comment never goes to the owner. A comment change with a stale revision fails with `precondition_failed` (412).

### Export

```bash
trebi artifact export plan --format md              # prints doc.md; a zip when the doc links assets
trebi artifact export plan@3 --format html --out plan.html
trebi artifact export plan --format docx --out plan.docx
trebi artifact export --dir ./plan --format docx --out plan.docx   # the doc of a folder, with no daemon
trebi artifact export --dir ./plan --format pdf --out plan.pdf     # prints with Chrome or Chromium
```

`html` and `docx` show each element block as a picture. The CLI has no picture, so it shows the first rows of the dataset as a table. The doc viewer sends the pictures of its blocks when a person exports, so the file looks like the screen. A PDF is the print of the app window.

## Canvas

A canvas shows many artboards on one surface with pan and zoom. Use it for designs, screen mockups, and plans: work that a person compares side by side. A canvas has the type `canvas` in `trebi.json`. Its entry is `canvas.json`. Each artboard is one HTML file of the bundle, in its own sandboxed frame. A double-click opens one artboard in the full window.

```json
{
  "v": 1,
  "title": "Checkout redesign",
  "boards": {
    "boards/cart.html": {"x": 0, "y": 0, "w": 1440, "h": 1000, "title": "Cart"},
    "boards/pay.html": {"x": 1520, "y": 0, "w": 1440, "h": 1000, "title": "Payment"}
  },
  "order": ["boards/cart.html", "boards/pay.html"],
  "notes": {
    "row1": {"x": 0, "y": -300, "text": "Checkout", "kind": "title1", "maxW": 2960}
  }
}
```

Save a folder with `trebi.json` (`{"type": "canvas"}`), `canvas.json`, and the boards:

```bash
trebi artifact put checkout --dir ./checkout
```

- Make one HTML file for each artboard. Make each artboard 1440 px wide. Put 80 px between two artboards.
- Put a row title as a note with `kind` `title1`, about 300 px above its row. A plain note has `kind` `note`.
- `order` sets the order of the artboards for the keyboard. A board that `order` does not list goes at the end.
- A board must be an HTML file of the bundle. `w` and `h` are more than 0 and at most 20,000. A canvas has at most 200 boards and 500 notes. A save that breaks a rule fails with `invalid` and names the field, for example `canvas.boards.cart.html.w`.
- To change one artboard, save only that file with a patch: `trebi artifact put checkout --from cart.html --path boards/cart.html --base 3`. To move or resize one, `edit` `canvas.json`.
- An artboard file can load the other files of the bundle with relative paths, as a page does.
- The content link of a canvas opens the canvas viewer of the elements build. A shared canvas opens the same viewer on the link, and a double-click opens one artboard there too.

## Connection operations

An operation is a named command of a connection, for example `query` on a warehouse. Trebi runs it with the secrets of the connection, so a run never sees them:

```bash
trebi connector operations warehouse
trebi connector call warehouse query --input sql="select region, sum(total) from sales group by 1"
trebi connector operation warehouse query ask   # user only: on | ask | off
```

A run can call only the connections of its job or agent. CSV output prints as a table, JSON prints as JSON.
