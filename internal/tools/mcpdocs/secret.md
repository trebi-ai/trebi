# secret

Secret operations: manage named secrets used by jobs and connectors.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message"}}` unchanged, with `isError: true`.

A secret name binds to a source. The source is the Trebi store on this machine, or an item in a connected source such as a password manager. A job keeps `secret:NAME` in its env. Trebi reads the value once, when a run starts. A locked source makes the run wait and raises an alert.

Caution: never send a secret value in a tool call. A call with `value` returns `validation`. Give `value_file` through `trebi mcp serve` on the machine of the user, or ask the user to run `trebi secret set NAME --from-file -`.

## Actions

### list
List secret names. Values are never returned. Each item has `name`, `source`, `source_title`, `ref`, `where`, `used_by`, and `last_used`. The reply has `total` and `next_cursor`. Pass `next_cursor` as `cursor` for the next page. A name that Trebi writes (an AI app login, the Trebi account key, a phone key, a machine link, the assistant key) shows only with `managed`, has an `owner`, and `set` and `delete` refuse it with `conflict`.
- `query` (string, optional): match part of a name, ignoring case.
- `source` (string, optional): only names from this source id.
- `folder` (string, optional): only names that bind to an item in this folder.
- `limit` (number, optional): maximum rows to return. Use 25.
- `cursor` (string, optional): `next_cursor` of the last page. A bad value returns `validation`.
- `managed` (boolean, optional): list the names that Trebi writes, and nothing else.

### set
Set one secret value, or bind a name to an item of a source. With no `source`, the value goes to the Trebi store.
- `name` (string, required): secret name.
- `value_file` (string, optional): path to a file that holds the value. It works only through `trebi mcp serve` on the machine of the user. The remote endpoint refuses it.
- `source` (string, optional): source id. Use `sources` to list them. An unknown source returns `not_found`. A locked source returns `source_locked`.
- `ref` (string, optional): item in the source, for example `Development/Github#password`. With `value_file`, it updates that item. With no value, it binds the name to the item.
- `folder` (string, optional): folder for a new item in the source.
- `field` (string, optional): field of the item, for example `password`.

### delete
Remove one secret. Destructive. Jobs that read it will fail.
- `name` (string, required): secret name.
- `confirm` (boolean, required): ask the user first. Without it the call returns `validation` with `details.confirm_required`.
- `remove_value` (boolean, optional): also delete the item in the source. Without it, only the name is removed.

### sources
List the places that hold secrets: the Trebi store, and each connection that has a secrets block. Each source has `id`, `title`, `state` (`ready`, `locked`, `login`, or `stopped`), and `fields`.

### items
List the items of one source, so a name can bind to one. Items carry `ref`, `name`, `folder`, and `fields`. The reply has `total` and `next_cursor`.
- `source` (string, required): source id.
- `query` (string, optional): match part of an item name.
- `folder` (string, optional): only items in this folder.
- `limit` (number, optional): maximum rows to return. Use 25.
- `cursor` (string, optional): `next_cursor` of the last page.

### activity
Show who read or changed secrets, newest first. A row has `name`, `source`, `kind` (`read`, `set`, `update`, `delete`, or `bind`), `run_id`, `actor`, and `at`. It never has a value.
- `source` (string, optional): only this source.
- `name` (string, optional): only this secret name.
- `limit` (number, optional): maximum rows to return. Use 25.
- `cursor` (string, optional): `next_cursor` of the last page.

### refresh
Drop the values that Trebi keeps in memory for one source, and read its state again. Use it after the user changes an item in the source.
- `source` (string, required): source id.

## Related guides

`skills-secrets-config`
