# secret

Secret operations: manage named secrets used by jobs and connectors.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message"}}` unchanged, with `isError: true`.

A secret name binds to a source. The source is the Trebi store on this machine, or an item in a connected source such as a password manager. A job keeps `secret:NAME` in its env. Trebi reads the value once, when a run starts. A locked source makes the run wait and raises an alert.

Caution: never send a secret value in a tool call. A call with `value` returns `validation`. Give `value_file` through `trebi mcp serve` on the machine of the user, or call `request` to ask the user for the value.

An action can be off, ask, or on for each source. The user always can act. An agent follows the state. When an action is off, the call returns `secret_action_off`. When it is ask, a write returns `202` with `state: "pending"` and a `request_id`. The run parks until the user answers. Wait and do not retry. Use `actions` to read the states.

When the value comes from a program, pipe it: `… | jq -r .token | trebi secret set NAME --from-file -`. When it comes from the environment, use `printenv VAR | trebi secret set NAME --from-file -`. Never run `env`, `printenv` alone, or `set -x`. Remove keys from headers and URLs before you show an error. After a leak, tell the user, ask the user to rotate the key, and then update the secret.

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

### request
Ask the user for a secret value. The value never passes through the agent. The user sees a request in Trebi and gives the value there. The run parks until the user answers. The reply has `state: "pending"` and `request_id` when the user must decide. A plan without requests returns `402` `plan_required` with a link to Settings.
- `name` (string, required): secret name.
- `reason` (string, required): why the run needs it. The user reads this text.
- `source` (string, optional): source id for the new secret.

### exec
Not for a tool call: it always returns `validation` with the text "use trebi secret exec in a command; a tool call never gets a value". Run `trebi secret exec [VAR=]NAME... [--reason TEXT] [--wait 10m] -- CMD ARGS...` in a shell command instead. Trebi puts the secrets in the env of that one command and keeps them out of the transcript. Trebi never prints a value. A name that the job declares passes. For another name, the `use` action of its source decides: `on` passes, `off` returns `secret_action_off`, and `ask` makes a request in the Inbox. The user can allow the next command only, or the run. When the wait ends first, the command exits with code 75: do not try again, wait for the user. Never run `printenv`, `env`, `echo $VAR`, or `set -x` in the command.
- `names` (object, required): maps each env variable to a secret name.
- `reason` (string, optional): why the command needs them. The user reads this text.

### actions
Show what agents may do with the secrets of one source. Each row has `action`, `label`, `state` (`off`, `ask`, or `on`), and `fixed` for a state that the user cannot change.
- `source` (string, required): source id.

### set_action
Change the state of one action. Agents cannot call it. The route refuses an agent with `secret_action_off`. Use it for the user only.
- `source` (string, required): source id.
- `action` (string, required): `list`, `set`, `update`, `delete`, or `use`.
- `state` (string, required): `off`, `ask`, or `on`.

### set_folders
Choose the folders of a source that agents can reach. Agents cannot call it. Each folder must hold at least one item.
- `source` (string, required): source id.
- `folders` (array, required): folder names, as strings.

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
Show who read or changed secrets, newest first. A row has `name`, `source`, `kind` (`read`, `use`, `set`, `update`, `delete`, or `bind`), `run_id`, `actor`, and `at`. It never has a value.
- `source` (string, optional): only this source.
- `name` (string, optional): only this secret name.
- `limit` (number, optional): maximum rows to return. Use 25.
- `cursor` (string, optional): `next_cursor` of the last page.

### refresh
Drop the values that Trebi keeps in memory for one source, and read its state again. Use it after the user changes an item in the source.
- `source` (string, required): source id.

## Related guides

`skills-secrets-config`
