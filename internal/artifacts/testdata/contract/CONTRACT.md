# trebi-artifact/1

This document is the published contract between the page of an artifact (`trebi.js`, in a sandboxed frame), the host shell that shows it (`ArtifactHost` in `trebi-ui`, the share page), and `trebid` (`internal/artifacts/bridge.go`). The fixtures in this directory define the exact JSON. `TestContractFixtures` in `bridge_test.go` decodes each fixture into its Go type and writes the same JSON back. A change is a coordinated release: change `trebi` first, then copy the fixtures byte-identical to `trebi-elements` and `trebi-cloud`.

The page never reaches `/v1`. The page posts frames to the host with `postMessage`. The host calls the daemon and posts the answer back. The daemon never talks to the page.

## Frames

Each frame is a JSON object with `v` (always `"trebi-artifact/1"`) and `type`. A reader decodes `v` first and refuses a frame with another `v`. A reader ignores a field that it does not know.

| Type | Direction | Fields |
|---|---|---|
| `hello` | page to host | `runtime` (the page runtime and its version, for example `trebi.js/1`) |
| `ready` | host to page | `artifact {id, version, title, type}`, `capabilities`, `viewer {kind, id}`, `params` |
| `request` | page to host | `id`, `capability`, `method`, `args` |
| `response` | host to page | `id`, `result` |
| `error` | host to page | `id`, `error {code, message, details}` |
| `event` | both | `name`, `data` |
| `cancel` | page to host | `id` |

- `id` is a string that the page chooses. It is unique for each open request. A `response` or an `error` carries the `id` of its request.
- `hello` is the first frame. The page sends it again until it gets `ready`. The host sends no other frame before `ready`.
- `capabilities` lists only the capabilities that `trebi.json` declares. A page of a doc (`type: doc`) also has `comments` and `user` with no declaration. `trebi.use(name)` returns null for any other name. A request for a capability that is not in the list gets `not_declared`.
- `viewer.kind` is `owner`. Later releases add `share`.
- `error.error` has the shape of the `/v1` error object. `details` is optional.
- A `cancel` frame withdraws the request. The host answers no more for it. A call that the daemon already runs can still finish.
- An `event` has no answer.

### Events

| Name | Direction | `data` |
|---|---|---|
| `dataset.changed` | host to page | `{dataset, version}` |
| `access.changed` | host to page | none |
| `theme` | host to page | `{mode}`, `light` or `dark` |
| `params` | host to page | `{<name>: <value>}`, the new values of the params |
| `page.ready` | page to host | none; the page drew its first view. The page sends it once for each load |
| `page.error` | page to host | `{message, stack?}` |
| `canvas.open` | page to host | `{board}`, the path of a board: the canvas viewer shows this board in Play; see "Canvases" |
| `canvas.close` | page to host | none; Play ended, and the viewer shows the canvas |
| `canvas.play` | host to page | `{board?}`: the viewer starts Play at this board, or moves Play to it. With no board, Play starts at the first board |
| `canvas.stop` | host to page | none; the viewer ends Play |
| `canvas.link` | board page to viewer | `{href}`, the absolute URL of a link to another file of the bundle that the person clicked |
| `canvas.step` | board page to viewer | `{by}`, 1 or -1: the person pressed the right or the left arrow key |
| `comment.focus` | page to host | `{comment}` or `{block}`: the person clicked a comment mark or a block |
| `comments.changed` | host to page | none; the page asks `comments.list` again |
| `snapshot` | host to page | `{request, blocks?}`: make an image of each element block, or of the listed blocks |
| `snapshot.result` | page to host | `{request, images: {<block id>: {png?, svg?}}}`; `png` is base64 text, `svg` is SVG text |

A host may show a loading indicator until `page.ready` arrives, or until the `load` event of the frame. A page with no `trebi.js` never sends `page.ready`. The doc viewer sends it after its blocks settle (at most 10 seconds), the canvas viewer after `canvas.json` and the first frames load (at most 3 seconds), `board.js` at `load`, and `trebi.js` at `load` for other pages. A page whose `<html>` has `data-trebi-ready="manual"` sends it itself. A host that does not know an event ignores it.

The host sends `dataset.changed` when the bus event `artifact.data_changed` arrives. The host sends `access.changed` when the bus event `artifact.updated` arrives for a change of the access. A page that reads `access.changed` asks `connectors.list` again. The host sends `comments.changed` when the bus event `artifact_comment.created`, `artifact_comment.updated`, or `artifact_comment.deleted` arrives.

## Methods

A `request` names a `capability` and a `method`. `args` is the object of the table below. A method with no args has no `args` field. `result` is the object of the answer.

| Capability | Method | Args | Result | Handled by |
|---|---|---|---|---|
| `connectors` | `call` | `{connection, operation, input?, save_as?, display?}` | the `CallResult` of the operation (`format`, `output`, `text`, `rows`, `took_ms`) | daemon |
| `connectors` | `list` | none | `{operations: [{connection, operation, label, write, access, gate}]}` | daemon |
| `db` | `get` | `{collection, key}` | `{record}`; `record` is null when the key does not exist | daemon |
| `db` | `put` | `{collection, key, doc, if_revision?}` | the record | daemon |
| `db` | `list` | `{collection, after?, limit?}` | `{items, next_after?}` | daemon |
| `db` | `delete` | `{collection, key}` | `{deleted}` | daemon |
| `ask` | `ask` | `{prompt, data?, format?}` | `{text?, json?, took_ms}` | daemon |
| `data` | `list` | none | `{datasets: [Dataset]}` | daemon |
| `data` | `refresh` | `{dataset, inputs?}` | the dataset version | daemon |
| `data` | `append` | `{dataset, columns, rows}` | the dataset version | daemon |
| `downloads` | `save` | `{name, mime, content_base64}` | `{name, bytes}` | host alone |
| `assets` | `put` | `{name, mime, content_base64}` | `{path}` | daemon |
| `assets` | `list` | none | `{assets: [{path, name, mime, bytes}]}` | daemon |
| `comments` | `list` | `{version?, state?}` | `{comments: [Comment]}` | daemon |
| `comments` | `add` | `{anchor, text, parent_id?, send?}` | the `Comment` | daemon |
| `user` | `get` | none | `{name, role}`; `role` is `owner`, and `viewer` on a share | daemon |

- `trebi.json` declares each collection: `capabilities.db.collections.<name>.scope` is `shared` (the default) or `viewer`. A call for another collection gets `not_declared`. A document is at most 64 KiB; an artifact holds at most 10,000 documents and 16 MiB, else `too_large`.
- A record is `{collection, key, doc, revision, updated_at}`. The viewer of a record comes from the content link, never from a frame.
- `if_revision` on `db.put` must match the stored revision, or the call fails with `conflict`. The value 0 means that the document must not exist.
- `format` of `ask` is `text` (the default) or `json`. With `json`, the result has `json` and no `text`.
- `ask` runs the harness of the owner agent with no tools (the default harness for the assistant). The prompt and the data are at most 256 KiB together, else `too_large`. The limit is 10 asks each minute and a daily token cap for each artifact, else `rate_limited`. A harness that reports no token count is not counted. A model failure, or an answer that is not JSON for the format `json`, gives `operation_failed`. A daemon with no usable harness gives `unavailable`.
- `access` of an operation is `pending`, `allowed` or `denied`. `gate` is the state of the operation of the connection: `on`, `ask` or `off`.
- `display` of `connectors.call` has the hints `subject` and `before` for the confirm dialog. They are text from the page. The host never trusts them for a decision.
- `save_as` names a dataset that keeps the rows of the result.
- Reads of the rows of a dataset use the content link directly and have no method.

## Docs

A doc is a bundle with `trebi.json` `{"type":"doc"}`. The entry is `doc.md` unless the manifest names another `.md` file. `doc.md` is Markdown. A top-level fence whose info string is `t-<element> #<id>` is an element block, for example ```` ```t-chart #revenue ````. The body is JSON: the chart spec for `t-chart`, the attributes for the other elements. An id uses `A-Z`, `a-z`, `0-9`, `_` and `-`, and is unique in the doc. A save that breaks one of these rules gets 422 `invalid`.

- The content link of a doc opens the viewer page of trebi-elements (`doc.html`, from the `/_t/elements@<major>/` build that the manifest names, else 1) at the root of the link. The viewer reads `doc.md` from the link. When the entry is in a folder, `doc.md` still returns it. The link answers with `Access-Control-Allow-Origin: *`, as for every file of a link.
- The CSP of the doc viewer page starts with `sandbox allow-scripts allow-popups allow-popups-to-escape-sandbox`, so a link in a doc opens a new tab. The host frame of a doc has the same flags. All other files keep `sandbox allow-scripts`.
- `assets.put` saves `assets/<sha8>-<name>` in the newest version and returns the path. The MIME type is png, jpeg, gif, webp, svg, or pdf, else `invalid`. The extension of the file follows the MIME type. A file with the same bytes and name gives the same path. The limit is 20 uploads each minute and `MaxDownloadBytes` for each file.
- An anchor is `{block?, quote?, prefix?, suffix?}`. `block` alone points at the whole block. `quote` is text. It matches the source with the Markdown marks (`*`, `_`, backticks, `~`, link syntax) left out and with spaces folded. `prefix` and `suffix` tell equal quotes apart. With `block` set, the quote must be in that block.
- A comment has `state` `open`, `sent` or `resolved`. A comment of the user with `send: true` goes to the owner agent in the artifact chat, and its state becomes `sent`. A reply has `parent_id`, copies the anchor of its parent, and has no replies of its own. `orphaned` is true when the anchor is not in the version that the page shows. The limit is 30 comments each minute and 10 sends each minute.
- A comment of a viewer of a share is not part of this version of the contract.
- A doc with a `report` block in `trebi.json` is a report. On each save, Trebi checks the data file (`data`, default `data.json`) against the JSON Schema (`schema`, default `schema.json`), fills the Go template (`template`, default `report.md.tmpl`) with it, and stores the result as the entry. A save that brings its own entry gets 422 `invalid`. A fence with no id gets one from its element and its place (`#card-1`). Trebi downloads the `https` `image` of each `t-card` into `assets/img-<sha12>.<ext>`, sets `image` to that path, and keeps the address in `image-source`; a photo that fails has an empty `image`.
- The host sends `snapshot` before an export. The page answers with `snapshot.result`: an image for each block id that it can draw. The host posts the images with the export request, `POST /v1/artifacts/{id}/versions/{n}/export` with `{format, images?}` where `images` is `{<block id>: {png?, svg?}}`. The host sends `theme` light before it asks.

## Canvases

A canvas is a bundle with `trebi.json` `{"type":"canvas"}`. The entry is `canvas.json` unless the manifest names another `.json` file. `canvas.json` has the shape of the Claude canvas file: `{v, title, boards: {<path>: {x, y, w, h, title}}, order: [<path>], notes: {<id>: {x, y, text, kind, maxW}}}`. A reader ignores the other keys.

- Each board is an HTML file of the bundle. `w` and `h` are more than 0 and at most 20,000. Each number is finite. A canvas has at most 200 boards and 500 notes. Each entry of `order` is a board. A board that `order` does not list goes at the end, in path order. A save that breaks one of these rules gets 422 `invalid`.
- `kind` of a note is `title1` (the title of a row of boards) or `note`.
- The content link of a canvas opens the viewer page of trebi-elements (`canvas.html`, from the `/_t/elements@<major>/` build that the manifest names, else 1) at the root of the link. The viewer reads `canvas.json` from the link. When the entry has another name, `canvas.json` still returns it. The CSP of the viewer page adds `frame-src <base>`, so the viewer shows each board in a sandboxed frame at `<base><board path>`.
- The viewer has Play. Play shows one board in a frame of the viewer, scaled to fit and never above 100%, with a bar: back to the canvas (Escape), the board title, "n of N", previous, next, and Restart. The order of the boards is `order`. The Play button of the toolbar starts at the first board. The Play button on a board, a double-click on a board, and Enter on a focused board start at that board.
- On each change of Play the viewer sends `canvas.open` `{board}` to the host, and `canvas.close` when Play ends. It sends them also for a change that the host asked for. The host keeps the board in its address (for example `?board=`) and checks that `board` is a relative path with no `..`. To show a board after a reload, or after the browser Back and Forward buttons, the host sends `canvas.play` `{board}` or `canvas.stop`. The host does nothing when the board is already in its address.
- Each HTML file of a canvas bundle, other than the viewer page, loads `/_t/elements@<major>/board.js`. The script posts to its parent: `canvas.close` on an Escape that the page does not handle; `canvas.step` on a left or right arrow key that the page does not handle, outside a text field; and `canvas.link` `{href}` on a plain click on a link to an `.html` file of the same origin, after it stops the navigation. In Play the parent is the viewer: a link to a board moves Play to that board, and a link to another file of the bundle shows that file in the Play frame. The script also sends `page.ready` at `load`. A board in Play has no bridge.

## Datasets

A dataset is a set of Parquet files that the daemon writes. The page reads them with HTTP range reads through the content link. No bridge method reads rows.

- Paths under the content link: `data/<name>/_dataset.json` is the index of the newest data version, and `data/<name>/<path>` is a data file. `<path>` comes from `files[].path` of an index.
- The index is `dataset-index.v1.json`: `v`, `version`, `as_of`, `rows`, `schema`, `partition`, `sort`, `files`, `head`. The index is served with `Cache-Control: no-cache` and an ETag. A reader loads it first.
- A file never changes. The path of a file has a unique id, so a reader that holds an older index still reads its files. A file is `Cache-Control: immutable`.
- A file has `path`, `sha256`, `rows`, `bytes`, and `min` and `max` for each column that has a value. The path of a file in a month partition looks like `month=2026-11/part-<id>.parquet`. `partition` names the rule, for example `month(created_at)`.
- `head` has at most 200 rows and 64 KiB of JSON, in the order of `schema`.
- Files hold Snappy pages, row groups of 65,536 to 131,072 rows, the column index and the offset index. They are sorted by the `sort` column. A file is 128 MiB at most.
- A column type is `string`, `int64`, `float64`, `bool`, `date`, `timestamp`, or `decimal(p,s)` with p up to 18. Every column can be null. In JSON, a date is `YYYY-MM-DD`, a timestamp is RFC 3339 in UTC, and a decimal is text with the full scale.
- A data file answers `Range` with 206 and `Content-Range`. The response has `Accept-Ranges: bytes` and `ETag`. The origin of the sandboxed page is `null`, so every response has `Access-Control-Allow-Origin: *` and `Access-Control-Expose-Headers: Content-Range, Accept-Ranges, Content-Length, ETag`. An `OPTIONS` request gets 204 and allows `Range`, `If-None-Match`, and `If-Range`.
- An unknown dataset, an unknown path, or a path with `..` gives 404. A changed or expired link gives 403.
- Connector rows are text. The manifest `columns` gives the types. Else the first 10,000 rows decide, and a blank value is null.

## Host to daemon

The host turns a frame into one HTTP call. The body always has `cap`, the content link token of the page (`Linker.Verify`). The daemon reads the artifact, the version, and the viewer from it. A token for another artifact, or an expired token, gets 401 `unauthorized`.

| Method | Path | Request | Answer |
|---|---|---|---|
| POST | `/v1/artifacts/{id}/bridge` | `{cap, hello}` (`bridge-call.hello`) | 200, a `ready` frame |
| POST | `/v1/artifacts/{id}/bridge` | `{cap, request}` (`bridge-call.request`) | 200, a `response` frame |
| POST | `/v1/artifacts/{id}/bridge/confirm` | `{cap, confirm_id, decision}` (`bridge-confirm`) | 200, a `response` frame for `once` and `always`; 200 `{"decision":"deny"}` for `deny` (`bridge-confirm-denied`); 404 when the confirm expired |

A call that the send gate holds gets 202, not an error envelope. The body has `outbox_id` and `inbox_id` at the top level, as the direct route of an operation has. The host turns it into the frame `error.held`.

The host turns the error envelope of a failed call into `{v, type:"error", id, error:<envelope.error>}`. The envelope has `{"error":{code, message, details}}`. A run token cannot call these routes.

### Confirm

A write that needs the approval of the person gets 409 `confirm_required`. `details` is a `Confirm` (`bridge-confirm-required`): `confirm_id`, `title`, `summary`, `connection`, `connection_label`, `operation`, `operation_label`, `input`, `display?`, `expires_at`. The daemon keeps the call and its input for 5 minutes. The page never sends the input again, so the page cannot change the call after the person decides.

The host shows the dialog. The person chooses one of three:

- `once` runs the call one time.
- `always` runs the call and sets the mode of this artifact to allow. It never changes the gate of the operation of the connection.
- `deny` runs nothing. The host sends the frame `error.denied` to the page.

The dialog shows the values of `Confirm` that the daemon made. It can show `display.subject` and `display.before` as hints, in a separate area. The page cannot draw the dialog or click it.

## Error codes

Each code has a fixture `error.<code>.json`.

| Code | HTTP | Meaning |
|---|---|---|
| `not_declared` | 403 | `trebi.json` does not declare the capability, the operation, the collection, or the dataset. `details`: `{capability, name}` |
| `pending_access` | 409 | The person has not decided the access of this operation yet |
| `not_allowed` | 403 | The person denied the access |
| `denied` | 403 | The person chose not to run this call in the confirm dialog |
| `confirm_required` | 409 | The call waits for the person. The host handles it and never shows it to the page. A host that cannot show a dialog sends the frame |
| `operation_off` | 409 | The gate of the operation is `off` |
| `rate_limited` | 429 | The limit of the artifact is full. `details.retry_after_ms`. The answer has `Retry-After` |
| `held` | 202 | The send gate holds the message. `details`: `{outbox_id, inbox_id}` |
| `refused` | 403 | The contact gate refuses the recipient |
| `invalid` | 422 | The args are not valid. `details.fields` lists `{field, message}` |
| `operation_failed` | 502 | The program of the operation failed. `details`: `{exit_code, stderr}` |
| `unavailable` | 503 | A needed service is not available, for example the model |
| `unauthorized` | 401 | The content link is not valid for this artifact, or it has expired |
| `too_large` | 413 | A size limit. `details`: `{what, limit}` |
| `conflict` | 412 | `if_revision` does not match. `details.revision` is the stored revision |

## Host duties

- Give the page the token of the content link in the URL of its frame, and send `ready` only after the daemon answers `hello`.
- Check `event.source` of each message against the frame that the host made. Ignore any other message.
- Handle `downloads.save` with no daemon call. Refuse a file over 64 MiB (67,108,864 bytes) with `too_large`. Ask the person where to save the file. After 3 saves in one minute, ask the person before each next save. A person who declines gives `denied`.
- Send `theme` after `ready` and after each change of the theme. Send `params` after each change of the params.
- Show the confirm dialog (see "Confirm") and send the decision to the daemon.
- Send `access.changed` and `dataset.changed` as in "Events".
- Keep the frame sandboxed with an opaque origin (`allow-scripts`, no `allow-same-origin`). The frame of a doc also has `allow-popups allow-popups-to-escape-sandbox` (see "Docs"). The CSP of the content link allows only that origin for `connect-src`.

## Versioning

The version is the string `trebi-artifact/1`. A change that only adds an optional field, a method, an event, or an error code keeps the version, but it is a coordinated release: change `trebi`, copy the fixtures, then release the host and the page runtime. A reader ignores an unknown event name and an unknown field. A change that removes or renames anything, or that changes the meaning of a field, is a new version `trebi-artifact/2`. A page or a host refuses a frame with a `v` that it does not know. The daemon answers 422 `invalid`.
