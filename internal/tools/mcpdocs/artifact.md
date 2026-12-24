# artifact

Artifact operations: save, edit, read, version, send, and ask about the documents and pages that agents, jobs, and the assistant make.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message","details"}}` unchanged, with `isError: true`.

An artifact is one named document in a workspace, for example a weekly report or an email draft. A version holds one file or many files. Saves of one edit session go into one numbered version: all saves of one run, or saves of one writer less than 30 minutes apart. A new version starts when the session ends, or when the version is pinned or sent. `rev` counts the saves into one version. Trebi keeps the 10 newest versions that are not pinned or sent. An artifact has a stable `id` (`art_` plus a ULID) and a `name` (lowercase letters, digits, and dashes). Each owner (the assistant, a job, or an agent) has its own names in a workspace. When two owners use the same name, use the id. Each action that takes `artifact` accepts the id, the name, or `name@n` for version `n`. A name needs `workspace`.

The `kind` sets how Trebi shows and sends the artifact: `markdown`, `email`, `html`, `table` (CSV), `json`, `code`, `svg`, `image`, `pdf`, or `file`. Trebi finds the kind from the file name when you do not give it.

An `email` artifact is a draft. Its content starts with a header block (`kind: email`, `from`, `to`, `cc`, `subject`, `in_reply_to`) between two `---` lines, then the body in Markdown. `from` is `trebi` (the email channel of the workspace) or the slug of a mailbox connection.

An app can have datasets. A dataset is a table that Trebi keeps as Parquet files. `trebi.json` declares each dataset under `datasets`. A dataset can have a `source`, which is a read-only operation of a connection with fixed input. A refresh runs the sources with no AI model and writes a new data version. A data version is not an artifact version. A source can read the `params` of the manifest as a whole input value, for example `"{param.period}"`. A dataset can have `refresh`, a schedule such as `@every 1h` or a cron line, and `write: true`, which lets the page add rows. The user must allow each operation that an artifact uses. Access belongs to the artifact, not to a version. A save of the user allows the operations of the save. A save of an agent, job, or the assistant adds each new operation as `pending` and raises an inbox item. Until the user allows an operation, a refresh fails with `pending_access`.

Inside a run, the artifact belongs to the job or agent of the run. Only the run that made an artifact, or a later run of the same owner, can save a new version. A save that does not start from the latest version fails with `stale` (409); `details.latest` gives the latest number. A save with a `base_rev` that is not the `rev` of the latest version fails the same way, and `details.rev` gives the newest `rev`. Read that version, merge, and save again with `base` set to it.

A React page is one `.jsx` or `.tsx` file with a default export component. Trebi makes it an app and builds it when you save. A compile error fails the save with the field `files.<path>:<line>:<col>`. A bare import must name a package that Trebi serves (react, lucide-react, recharts, lodash, d3, mathjs, papaparse, xlsx, chart.js, shadcn/ui at `@/components/ui/<name>`, and a few more); the error lists them. The build is not a file of the bundle, and the folder `__build/` is reserved.

A doc has `"type": "doc"` in `trebi.json`. Its entry is a Markdown file; the default is `doc.md`. Trebi shows a doc in the doc viewer. An element block is a top-level fence such as ```` ```t-chart #revenue ```` with a JSON body; each block needs a unique `id`. A doc can have comments. A comment points at a block (`block`), at a quote of the text (`quote`, with `prefix` and `suffix` to tell equal quotes apart), or at both. Use `comments` to read them, `comment` to add one or to reply, and `export` to get the doc as a file.

A report is a doc whose `trebi.json` has a `report` block: `{"type": "doc", "report": {"template": "report.md.tmpl", "schema": "schema.json", "data": "data.json", "example": "example.json", "subject": "...", "to": ["..."], "locale": "pt-BR"}}`. The paths shown are the defaults; `example`, `subject`, `to`, and `theme` are optional. On each save, Trebi checks the data file against the JSON Schema and fills the Go template with it into `doc.md`. A save that brings its own `doc.md` fails with `invalid`. A data error names the item, such as `data.cars[2].price`; a template error names the line, such as `report.md.tmpl:14`. The template calls house partials on their own line: `{{template "card" (dict "heading" .name "image" .photo "facts" (list (dict "label" "Year" "value" .year)))}}`, `{{template "kpis" (list (dict "label" "Cars" "value" (len .cars)))}}`, `{{template "table" (dict "columns" (list (dict "key" "name" "label" "Car")) "rows" .cars)}}`, and `{{template "callout" (dict "kind" "warning" "text" "...")}}`. A template `{{define "card"}}` replaces the house card. Functions: `dict`, `list`, `json`, `md`, `num`, `money`, `brl`, `int`, `pct`, `date`, `default`, `join`, `add`, `sub`, `mul`, `div`, `tone`. Trebi copies the `https` `image` of each card into `assets/` and keeps the address in `image-source`. A job run changes only the data: use `fill`. The user, the assistant, or the agent that owns the report changes the template and the schema.

A canvas has `"type": "canvas"` in `trebi.json`. Its entry is `canvas.json`: `{"v", "title", "boards": {<path>: {"x", "y", "w", "h", "title"}}, "order": [<path>], "notes": {<id>: {"x", "y", "text", "kind", "maxW"}}}`. Each board is one HTML file of the bundle, 1440 px wide by default; Trebi shows each one in its own frame on a surface with pan and zoom. A note of `kind` `title1` is the title of a row of boards. A board that is not an HTML file of the bundle, a `w` or `h` of 0 or more than 20,000, or an `order` entry that is not a board fails with `invalid`. To change one board, save that file with `put_files` in `patch` mode, or `edit` it.

A bundle is a version with many files, for example a page with `index.html`, `app.js`, and `style.css`. A file has a path with `/` as separator, with no `..`, no leading `/`, and at most 256 bytes. A bundle holds at most 512 files, 25 MiB for each file, and 256 MiB in all; a save over a limit fails with `too_large` (413). The optional file `trebi.json` is the manifest: `{"type": "app", "entry": "index.html"}`. The entry is the file that Trebi shows first. With no manifest, the entry is the only file, else `index.html`. A save with `put` keeps the one-file form. On an artifact with many files, `put` fails with `invalid`; use `put_files`.

## Actions

### list
List the artifacts of a workspace, newest first. The reply is `{"items": [...], "next_cursor"}`. Each item has `id`, `name`, `title`, `kind`, `owner_kind`, `owner_id`, `dataset_count`, `latest_version`, `conversation_id` (the chat of the artifact, when it has one), `revision`, and `latest`.
- `workspace` (string, optional): workspace id or name.
- `conversation` (string, optional): only the artifacts whose chat is this conversation, or that have a version that this conversation saved.
- `owner` (string, optional): `assistant`, `job:<name>`, or `agent:<name>`.
- `kind` (string, optional): one kind.
- `data` (boolean, optional): only artifacts that have datasets, or with false, only the others.
- `q` (string, optional): text to find in the name or the title.
- `cursor` (string, optional): the `next_cursor` of a prior page.
- `limit` (number, optional): page size.

### get
Read one artifact with its latest version, `version_count`, and `delivery_count`.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.

### versions
List the versions of one artifact, newest first. Each version has `n`, `rev`, `entry`, `file_count`, `sha256`, `size_bytes` (the total of all files), `mime`, `file_name` (these three describe the entry file), `note`, `origin_kind`, `run_id`, `author`, `base_n`, `pinned`, and `delivered`.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.

### version
Read the record of one version.
- `artifact` (string, required): artifact id, name, or `name@n`.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `version` (number, optional): version number. The default is the version in `name@n`, else the latest.

### content
Read the content of one version. Text comes back as is. Use it before you save a new version.
- `artifact` (string, required): artifact id, name, or `name@n`.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `version` (number, optional): version number. The default is the version in `name@n`, else the latest.
- `max_bytes` (number, optional): cap the body at this size; default 64 KB. A cut body returns `{"content": "…", "truncated": true}`.

### files
List the files of one version. The reply is `{"items": [{"path", "sha256", "size_bytes", "mime"}], "entry", "manifest"}`.
- `artifact` (string, required): artifact id, name, or `name@n`.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `version` (number, optional): version number. The default is the version in `name@n`, else the latest.

### read_file
Read one file of one version. Use it before you change a file. Text comes back as is.
- `artifact` (string, required): artifact id, name, or `name@n`.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `version` (number, optional): version number. The default is the version in `name@n`, else the latest.
- `path` (string, required): the path of the file in the bundle, for example `app.js`.
- `max_bytes` (number, optional): cap the body at this size; default 64 KB. A cut body returns `{"content": "…", "truncated": true}`.

### put
Save a new version. Give `name` for a new or existing artifact, or `artifact_id` for an existing one. A run saves to the artifact of that name of its job or agent. A person saves to the artifact of that name, or makes a new one for `owner`. Give the content in one of `content`, `content_base64`, or `from_path`. The reply is `{"artifact", "version"}`.
- `workspace` (string, optional): workspace id or name. A run uses its own workspace.
- `name` (string, optional): artifact name, for example `weekly-report`.
- `artifact_id` (string, optional): the id of an existing artifact.
- `title` (string, optional): the title that the user sees.
- `kind` (string, optional): the kind. The default comes from `file_name`, else from the content.
- `file_name` (string, optional): the file name of the content, for example `report.md`.
- `content` (string, optional): the content as text.
- `content_base64` (string, optional): base64 that a program made. Never type it by hand.
- `from_path` (string, optional): a file path in the working folder of the run. Only a run can use it. Outside a run, use the command `trebi artifact put --from <file>` or `--dir <folder>`, which reads the files on this machine.
- `note` (string, optional): what changed in this version.
- `base` (number, optional): the version that this save starts from. A stale base fails with `stale`.
- `owner` (string, optional): `assistant`, `job:<name>`, or `agent:<name>`, for a new artifact outside a run.

### put_files
Save the files of a bundle. Give `name` for a new or existing artifact, or `artifact_id` for an existing one. Give `files`, `remove`, or `from_dir`. The new file set is the files of the current version, plus `files` and the files of `from_dir`, minus `remove`. With `mode` `replace`, the current files do not count. The reply is `{"artifact", "version"}`.
- `workspace` (string, optional): workspace id or name. A run uses its own workspace.
- `name` (string, optional): artifact name, for example `site`.
- `artifact_id` (string, optional): the id of an existing artifact.
- `title` (string, optional): the title that the user sees.
- `kind` (string, optional): the kind. The default comes from the entry file. A bundle with `trebi.json` takes its `type`: `app`, `doc`, or `canvas`.
- `files` (array, optional): the files to save. Each file is `{"path", "content", "content_base64", "from_path"}`. Give `path` and one of `content` (text) or `content_base64` (binary). `content_base64` is base64 that a program made. Never type it by hand. A run can give `from_path` (a file in its working folder) instead; the default `path` is the file name.
- `remove` (array, optional): paths to remove from the version. A path that is not in the version fails with `invalid`.
- `mode` (string, optional): `patch` (the default) keeps the files that the save does not name. `replace` drops them.
- `from_dir` (string, optional): a folder in the working folder of the run. Trebi saves each file in it, except `.git`, `node_modules`, and `.trebi`. Only a run can use it. Outside a run, use the command `trebi artifact put --from <file>` or `--dir <folder>`, which reads the files on this machine.
- `note` (string, optional): what changed in this version.
- `base` (number, optional): the version that this save starts from. A stale base fails with `stale`.
- `base_rev` (number, optional): the `rev` of that version that this save starts from. A stale `rev` fails with `stale`.
- `owner` (string, optional): `assistant`, `job:<name>`, or `agent:<name>`, for a new artifact outside a run.

### edit
Change the text of one file with exact replacements, and save the result as a patch of that file. Each `old` text must occur exactly once in the file. The edits apply in order. When one edit fails, nothing saves. A `not found` or `occurs N times` failure returns `invalid` (422) with the field `edits[i].old`. A file that is not text returns `invalid` with the field `path`. A file that is not in the version returns `not_found`. The reply is `{"artifact", "version"}`.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `base` (number, required): the version that the edit starts from. A version that is not the latest fails with `stale`.
- `base_rev` (number, optional): the `rev` of that version that the edit starts from.
- `path` (string, optional): the path of the file. The default is the entry file, for example `canvas.json` of a canvas or `doc.md` of a doc.
- `edits` (array, required): the edits, each `{"old", "new"}`.
- `note` (string, optional): what changed in this version.

### fill
Save new data for a report. Trebi checks it against the schema, fills the template into a new version, and copies the card photos. A job run can only fill; a change of the template or the schema from a job run fails with `forbidden` (403). A job run that names a report that does not exist gets `not_found` with the agent that can make it. The reply is `{"artifact", "version"}`.
- `artifact` (string, required): artifact id or name of a report.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `data` (object, required): the new data file.
- `note` (string, optional): what changed in this version.

### update
Change the title or the version limit of one artifact. The reply is the artifact.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `title` (string, optional): new title.
- `keep_versions` (number, optional): how many versions to keep. Trebi deletes older versions that are not pinned or sent.
- `revision` (number, optional): the `revision` that you read. A different revision fails with `precondition_failed`.

### delete
Delete one artifact and every version of it. An agent run cannot delete an artifact.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `confirm` (boolean, required): ask the user first. Without it the call returns `validation` with `details.confirm_required` and a message that names what it deletes.

### link
Make a content link that opens one version in a browser. The reply is `{"url": "/a/<cap>/…", "entry", "expires_at"}`. The `url` is a path on the daemon. The link works for 12 hours and needs no login. A page loads its other files with relative paths, and it can use only the CDN hosts and the files of its bundle.
- `artifact` (string, required): artifact id, name, or `name@n`.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `version` (number, optional): version number. The default is the version in `name@n`, else the latest.

### pin
Pin one version, so that the version limit never deletes it. With `off`, remove the pin. A run cannot pin.
- `artifact` (string, required): artifact id, name, or `name@n`.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `version` (number, optional): version number. The default is the version in `name@n`, else the latest.
- `off` (boolean, optional): remove the pin.

### send
Send an email draft. A draft with `from: trebi` goes through the email channel of the workspace. A draft with a mailbox connection goes through the `send` or `draft` operation of that connection. The operation can need the approval of the user; then the call fails with `approval_required` and `details.request_id`. Call again with exactly the same input after the user approves. One approval allows one send: a changed input, or a second send, needs a new approval. To send a report that is not a draft, use `email` `send` with `artifact`.
- `artifact` (string, required): artifact id, name, or `name@n` of an `email` artifact.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `version` (number, optional): version number. The default is the version in `name@n`, else the latest.
- `mode` (string, optional): `send` (the default) or `draft`, which saves the mail to the drafts of the mailbox.

### refresh
Run the sources of the datasets of an app. Give `dataset` to refresh one, or leave it out to refresh every dataset that has a source. The reply is `{"items": [...]}` with one data version for each dataset: `name`, `version`, `rows`, `bytes`, `warnings`, `error`, and `took_ms`. A source that fails keeps the old data. Its item has `error` and the old `version`. When an operation of a source is not allowed, the call fails with `pending_access` (409) or `not_allowed` (403). An agent can refresh one dataset once a minute; a sooner call fails with `rate_limited` (429) and `details.retry_after_ms`.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `dataset` (string, optional): one dataset of `trebi.json`.
- `inputs` (object, optional): `params` name to value, for example `{"period": "30d"}`. A param that you do not give uses its default. An unknown param fails with `invalid`.

### datasets
List the datasets of an app: the ones that `trebi.json` declares and the ones that hold data. The reply is `{"items": [...]}`. Each item has `name`, `version` (0 when it has no data), `rows`, `bytes`, `files`, `as_of`, `error`, `source`, `refresh`, and `writable`.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.

### dataset
Read the index of one data version: `schema` (name and type of each column), `files` (path, sha256, rows, bytes, min, max), `partition`, `sort`, `rows`, `as_of`, and `head` (the first rows). A data file never changes.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `dataset` (string, required): the dataset name.
- `version` (number, optional): a data version. The default is the newest.

### dataset_rows
Read a page of rows of one data version. The reply is `{"schema", "rows", "total", "version"}`. A date and a timestamp are text; a decimal is text with its full scale; a null is `null`.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `dataset` (string, required): the dataset name.
- `columns` (array of strings, optional): the columns to return. The default is all.
- `offset` (number, optional): rows to skip.
- `limit` (number, optional): rows to read. The default is 100 and the most is 1000.
- `version` (number, optional): a data version. The default is the newest.

### dataset_versions
List the kept data versions of one dataset, newest first. Each item has `version`, `reason` (`refresh`, `schedule`, `send`, or `write`), `actor`, `inputs`, `rows`, `bytes`, `warnings`, `took_ms`, and `created_at`.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `dataset` (string, required): the dataset name.
- `limit` (number, optional): page size, 200 at most.

### dataset_append
Add rows to a dataset. `trebi.json` must mark the dataset with `"write": true`, else the call fails with `not_declared` (403). The reply is the new data version. The columns must be the columns of the dataset, in any order. A column fails with `invalid` (422) when more than 10% of its values do not fit its type. A first write to a dataset with no data sets its types.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `dataset` (string, required): the dataset name.
- `columns` (array, required): the column names.
- `rows` (array, required): one array of text values for each row.

### access
List the connection operations that an artifact uses and the access of the user to each. The reply is `{"items": [...]}`. Each item has `connection`, `connection_label`, `operation`, `operation_label`, `write` (true when the operation can change data), `state` (`pending`, `allowed`, or `denied`), `mode` (`ask` or `allow`; only a write operation uses it), `gate` (the state of the operation of the connection: `on`, `ask`, or `off`), `requested_version`, `decided_by`, and `decided_at`. A manifest names the operations in `capabilities.connectors.read`, `capabilities.connectors.write`, and in the `source` of a dataset. Each entry is `{"connection", "operation"}` or the text `connection.operation`. An operation under `read` must be read-only.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.

### access_decide
Allow or deny operations of an artifact. With no `operations`, the call decides every pending operation. The reply is `{"items": [...]}` as in `access`. Only the user can decide; an agent gets `forbidden`.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `decision` (string, required): `allow` or `deny`.
- `operations` (array, optional): operations as `connection.operation` text, for example `["hubspot.deals"]`.

### access_set
Change the state or the mode of one operation of an artifact. Mode `allow` lets a page run a write with no dialog for this artifact only. It never changes the gate of the operation of the connection. A read operation has no mode. The reply is the changed item. Only the user can change it; an agent gets `forbidden`.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `operation` (string, required): the operation as `connection.operation`.
- `state` (string, optional): `allowed` or `denied`.
- `mode` (string, optional): `ask` or `allow`.

### records
List the documents that the page of an artifact keeps with its `db` capability. The reply is `{"items": [...], "next_after": "..."}`. Each item has `collection`, `viewer` (empty in a shared collection), `key`, `doc`, `revision`, and `updated_at`. The call reads only; a page writes its documents through the bridge. Pass `next_after` as `after` to get the next page.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `collection` (string, optional): one collection. The default is all.
- `viewer` (string, optional): the documents of one viewer, for example `owner`. The default is all.
- `after` (string, optional): the key or cursor to start after.
- `limit` (number, optional): page size, 500 at most.

### schedule
Send an artifact by email on a schedule. Each send refreshes the datasets that have a source first. With `off`, remove the schedule. The `refresh` of a dataset in `trebi.json` sets the schedule of that dataset. Only the user can set a schedule; an agent gets `forbidden`.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `schedule` (string, optional): `@every 24h`, or a cron line such as `0 9 * * 1`. Required unless `off`.
- `timezone` (string, optional): the time zone of a cron line, for example `Europe/Berlin`. The default is UTC.
- `email_to` (array, optional): send the artifact to these addresses.
- `subject` (string, optional): the subject of the mail. The default is the title.
- `off` (boolean, optional): remove the schedule.

### share_get
Read the share of an artifact. The reply has `id`, `url`, `access` (`public`, `password`, or `saved`), `password_id` and `password_name` (the saved password of access `saved`), `follow` (`newest` or `version`), `version`, `data` (`copy` or `live`), `actions`, `expires_at`, `state` (`active`, `syncing`, `failed`, or `stopping`), `error`, `uploaded_version`, `held_version` (the newest version of an app when it waits for its security review), `data_at`, and `revision`. It never has the password. An artifact with no share gives `not_found`.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.

### share
Share an artifact on a link. The page and its data go to the cloud. The reply is the share. It fails with `plan_required` (402) without the Pro Cloud plan, `not_linked` (409) when this machine has no cloud link, and `exists` (409) when the artifact has a share; use `share_update`. An app needs a full security review of its version that passed, or the call fails with `review_required` (409) and `details` `{version, state, reason, high}`: start it with `app.review` and `level` `full`, and share after it passed. This call makes a page public: ask the user first, then pass `confirm: true`.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `access` (string, required): `public` (anyone with the link can read the page), `password` (the link has its own password), or `saved` (the link uses a saved password). A `public` link takes no `actions`.
- `password` (string, optional): with `access` `password`, at least 8 characters. Ask the user for it. Trebi keeps no copy.
- `saved_password` (string, optional): with `access` `saved`, the id or the name of a saved password. See `share_passwords`.
- `follow` (string, optional): `newest` (default) or `version`.
- `version` (number, optional): with `follow` `version`, the version to show. The default is the latest.
- `data` (string, optional): `copy` (default) shows the data copy. `live` reads this machine while it is online.
- `actions` (array, optional): the changes that a viewer can make: `data:<dataset>`, `db:<collection>`, or `<connection>.<operation>`. The default is none.
- `expires_at` (string, optional): a time such as `2027-01-05T12:00:00Z`. The default is no end.
- `confirm` (boolean, required for an agent): the user agreed.

### share_update
Change the share of an artifact. A field that you leave out keeps its value. A new `password`, or a new `access` or `saved_password`, ends the open sessions of the viewers. `expires_at` `""` removes the end. A change to `public` fails while the share has `actions`; send `actions` `[]` with it. The reply is the share. A `revision` that is not the current one fails with `precondition_failed` (412). A version of an app with no full review that passed fails with `review_required` (409). Ask the user first, then pass `confirm: true`.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `access` (string, optional): `public`, `password`, or `saved`. A change to `password` needs `password`; a change to `saved` needs `saved_password`.
- `password` (string, optional): a new password, at least 8 characters. Only with access `password`.
- `saved_password` (string, optional): the id or the name of a saved password. Only with access `saved`.
- `follow` (string, optional): `newest` or `version`.
- `version` (number, optional): with `follow` `version`, the version to show.
- `data` (string, optional): `copy` or `live`.
- `actions` (array, optional): the changes that a viewer can make. An empty array removes them all.
- `expires_at` (string, optional): a time such as `2027-01-05T12:00:00Z`, or `""` for no end.
- `revision` (number, optional): the revision that you read. The call fails when it changed.
- `confirm` (boolean, required for an agent): the user agreed.

### unshare
Stop the share of an artifact. The link stops at once. The reply is empty (204), or the share with state `stopping` (202) when the cloud does not answer. Trebi tries again until the cloud answers.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `confirm` (boolean, required): the user agreed.

### share_sync
Send the newest files and data of the shared version to the cloud now. Trebi does this after each new version and each data change; use this call after a failed sync. The reply is the share.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.

### share_passwords
List the saved passwords of this machine. A saved password is one password that many shares can use; a viewer who types it once opens each of these shares. The reply is `{"items": [...]}`. Each item has `id`, `name`, `used_by` (the number of shares that use it), `password_version`, `revision`, `changed_at`, `created_at`, and `updated_at`. It never has the value. You cannot read the value: share with a saved password by its name, and tell the user to copy it in Trebi.

### share_password_add
Save a password that shares can use. With no `password`, Trebi generates one, such as `plum-orbit-carpet-41`, and you never see it. The reply is the saved password. A name that another saved password has, with any case, fails with `conflict` (409). It needs no cloud link.
- `name` (string, required): a name for the user, such as `Clients`. 1 to 60 characters.
- `password` (string, optional): 8 to 256 characters. Leave it out so that Trebi generates one.

### share_password_change
Rename a saved password, or set a new value. A rename changes nothing for the viewers. A new value ends the open sessions of the viewers of each share that uses it; they must type the new password. A new value of a password that shares use needs the cloud link. Ask the user first, then pass `confirm: true`. A `revision` that is not the current one fails with `precondition_failed` (412).
- `saved_password` (string, required): the id or the name of the saved password.
- `name` (string, optional): the new name.
- `password` (string, optional): the new value, 8 to 256 characters.
- `revision` (number, optional): the revision that you read. The call fails when it changed.
- `confirm` (boolean, required for an agent): the user agreed to a new value.

### share_password_delete
Delete a saved password. It fails with `in_use` (409) while a share uses it; `details.used_by` gives the number of shares. Change or stop these shares first.
- `saved_password` (string, required): the id or the name of the saved password.
- `confirm` (boolean, required): the user agreed.

### share_password_generate
Generate a password such as `plum-orbit-carpet-41`: four words and two digits. The reply is `{"password"}`. Trebi does not save it. To save a password that you do not see, use `share_password_add` with no `password`.

### deliveries
List the mails that sent a version of this artifact.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.

### comments
List the comments of a doc. A reply has a `parent_id`. `orphaned` is true when the anchor is not in the version that you read.
- `artifact` (string, required): artifact id, name, or `name@n` of a doc.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `version` (number, optional): the version that decides `orphaned`. The default is the latest.
- `state` (string, optional): `open`, `sent`, or `resolved`. Replies follow their thread.

### comment
Add a comment to a doc, or reply to one. Give `block` or `quote` for a new thread. Give `parent_id` for a reply; the reply takes the anchor of its parent. A comment of an agent or a run never goes to the owner. The reply is the comment.
- `artifact` (string, required): artifact id, name, or `name@n` of a doc.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `text` (string, required): the comment.
- `version` (number, optional): the version that the anchor is in. The default is the latest.
- `block` (string, optional): an element block id.
- `quote` (string, optional): text of the doc, without Markdown marks. With `block`, the quote must be in that block.
- `prefix` (string, optional): the text before the quote.
- `suffix` (string, optional): the text after the quote.
- `parent_id` (string, optional): the id of the comment to reply to.
- `send` (boolean, optional): send the comment of the user to the owner agent in the chat of the artifact.

### comment_update
Resolve or reopen a thread, or change the text of a comment. With `revision`, a change that does not start from that revision fails with `precondition_failed` (412).
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `comment` (string, required): comment id.
- `state` (string, optional): `open`, `sent`, or `resolved`.
- `text` (string, optional): the new text.
- `revision` (number, optional): the revision that you read.

### comment_delete
Delete a comment and its replies. An agent run cannot delete a comment.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `comment` (string, required): comment id.

### export
Write a version of a doc as a file. `md` gives the Markdown, or a zip with the files of `assets/` that the doc links. `html` gives one page. `docx` gives a Word file. In `html` and `docx`, an element block is a table of its dataset, because the assistant makes no pictures. A text result comes back as is. A zip or a Word file comes back as `{"content": "<base64>", "encoding": "base64"}`. A large file is cut at `max_bytes`; use the CLI (`trebi artifact export`) for large files.
- `artifact` (string, required): artifact id, name, or `name@n` of a doc.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `version` (number, optional): version number. The default is the version in `name@n`, else the latest.
- `format` (string, required): `md`, `html`, or `docx`.
- `max_bytes` (number, optional): cap on the reply size.

### render
Fill a saved version of a report with other data, and save nothing. With no `data`, Trebi uses the data file of the version, else its example. The reply is `{"format", "version", "subject", "to", "no_data", "content"}`; `content` is the Markdown, one HTML page, or the whole HTML mail that a send would make (`email`). An `email` render queues no mail.
- `artifact` (string, required): artifact id, name, or `name@n` of a report.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `version` (number, optional): version number. The default is the version in `name@n`, else the latest.
- `data` (object, optional): data to fill in place of the data file.
- `format` (string, optional): `md` (the default), `html`, or `email`.
- `max_bytes` (number, optional): cap on the reply size.

### ask
Ask the owner of an artifact for a change. The text goes to the chat of the artifact as a message of the user, the same chat that `chat` opens. The reply stays in that chat. The reply is `{"via": "conversation", "conversation_id"}`. A run cannot ask.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `text` (string, required): the request.
- `selection` (string, optional): the part of the content that the request is about.
- `version` (number, optional): the version that the request is about. The default is the latest.

### chat
Open the one chat of an artifact. The chat goes to the owner: the conversation that saved the newest version, else a new conversation with the agent that owns the artifact, else a new conversation with the workspace assistant. The first call stores the chat on the artifact; later calls give the same chat. A new chat starts with one line that names the artifact and its version. The reply is `{"conversation_id", "created"}`. A run cannot open a chat.
- `artifact` (string, required): artifact id or name.
- `workspace` (string, optional): workspace id or name. Required with a name.
- `version` (number, optional): the version that the chat is about. The default is the latest.

### run_artifacts
List the versions that one run saved.
- `run_id` (string, required): run id.

## Related guides

`artifacts`
