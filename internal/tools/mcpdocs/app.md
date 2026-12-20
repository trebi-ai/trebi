# app

App operations: list the apps of this machine, start and stop their services, allow or deny an app, read their logs, their data, and their activity, go back to a version, change the name of an app, and set the private network.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message","details"}}` unchanged, with `isError: true`.

An app is an artifact whose `trebi.json` has the schema `trebi-app/1`. It has one of three levels: `page` is a page, `tool` is a page with tools for agents, and `service` is a page with a service that runs on this machine. The guide `apps` tells how to make an app and how to use it. To make or change an app, read the skill `trebi-apps` first: it has the rules of an app, and the command `trebi app new <name>` writes an app that follows them. Read the text of the skill with the action `show` of the tool `skill`. `app` in the input is the id of the artifact or its name. A name needs `workspace`.

The view of an app has `id`, `workspace`, `name`, `title`, `description`, `icon`, `owner_kind`, `owner_id`, `owner_name`, `version`, `level`, `state`, `reason`, `access`, `url`, `network_url`, `runtime`, `tools`, `service`, `skill`, `agents`, `install_error`, `approval`, `revision`, and `updated_at`. `icon` is the path of the icon file in the bundle of `version`, or `""`. `state` is the state of the service: `ready`, `sleeping`, `starting`, `needs_approval`, `crashed`, or `stopped`. `url` is the address of the app on this machine. `network_url` is its address on the private network, when the network is on and a person allows the app to open there. `service` is `null` for an app with no service. `approval` is `null` only when the machine has no approvals. Else it has `artifact_id`, `state` (`""` when nobody was asked, `pending`, `allowed`, or `denied`), `granted` and `requested` (what a person allowed, and what the version that asked for more wants: `service` of `""`, `on_demand`, or `always`; `network`; `ask`; `secrets`), `missing` and `lines` (the part of the newest version that nobody allowed, and its lines), `operations` (the connection operations that wait), `requested_version`, `decided_by`, `decided_at`, and `revision`.

A person and the assistant can start, stop, and restart a service, can set the private network, can change the name of an app, and can set the agents that use an app. A run of a job or of an agent cannot: the call returns `forbidden`. Tell the user to do it. A run can read each app.

`agents` in the view lists the agents that use the app: its owner agent first, with `owner` true, then the agents that a person added. Each has `id`, `name`, and `owner`. The runs of these agents, and of their jobs, get the skill of the app and its tool command `trebi app tool`. The assistant does not: it uses the `app` actions.

Trebi asks the person once, in the Inbox, before the first start of a service of an app, before an app opens on the private network, and again when a new version asks for more. While the item waits, the state of the service is `needs_approval`. Only the user can decide. When the state is `needs_approval` or `approval.state` is `pending`, tell the user to allow or deny the app in the Inbox.

## Actions

### list
List the apps, by name. The reply is `{"items": [...], "next_cursor"}`. Each item is the view of an app.
- `workspace` (string, optional): workspace id. With no workspace, the list holds the apps of each workspace.
- `cursor` (string, optional): the `next_cursor` of the page before.
- `limit` (number, optional): page size. The default is 50, the most is 200.

### get
Read one app. The reply is the view of the app. An artifact that is not an app returns `not_found`.
- `app` (string, required): id or name of the app. The name `network` is the view of the private network, thus use the id of an app with that name.
- `workspace` (string, optional): workspace id. It finds an app by its name.

### start
Start the service of an app. The reply is the view of the app. An app with no service returns `invalid` (422). A service that waits for the approval of a person returns `needs_approval` (409). A run cannot start an app: the reply is `forbidden`.
- `app` (string, required): id or name of the app.
- `workspace` (string, optional): workspace id. It finds an app by its name.

### stop
Stop the service of an app. The stop stays across a restart of Trebi. The reply is the view of the app. The errors are the errors of `start`, and a run cannot stop an app.
- `app` (string, required): id or name of the app.
- `workspace` (string, optional): workspace id. It finds an app by its name.

### restart
Stop the service of an app and start it again. The reply is the view of the app. The errors are the errors of `start`, and a run cannot restart an app.
- `app` (string, required): id or name of the app.
- `workspace` (string, optional): workspace id. It finds an app by its name.

### approval_decide
Allow or deny what an app asks for: its service, the private network, its secrets, the AI, and its connection operations. An allow starts a service with the start `always`. The reply is the `approval` of the app. Only the user can decide: the assistant and a run get `forbidden`. Tell the user to decide in the Inbox. An approval that is not `pending` returns `invalid` (422).
- `app` (string, required): id or name of the app.
- `workspace` (string, optional): workspace id. It finds an app by its name.
- `decision` (string, required): `allow` or `deny`.

### logs
Read the end of the log of the service of an app. The reply is `{"lines": [...]}`. Each line is one row of the log as JSON text, with `t`, `stream`, and `line`. An app with no service returns `invalid` (422).
- `app` (string, required): id or name of the app.
- `workspace` (string, optional): workspace id. It finds an app by its name.
- `lines` (number, optional): the number of lines at the end of the log. The default is 200, the most is 5000.

### data
Read the data folder of an app. With no `path`, or with a folder, the reply is `{"items": [...]}`. Each item has `path`, `dir`, `size_bytes`, and `modified_at`. With a file, the reply is the file: text as it is, or `{"content", "encoding": "base64"}` for bytes that are not text. A path that leaves the folder returns `invalid` (422). A path that is not there returns `not_found`.
- `app` (string, required): id or name of the app.
- `workspace` (string, optional): workspace id. It finds an app by its name.
- `path` (string, optional): a folder or a file of the data folder, with `/` between the names.

### network
Read the private network for the apps. The reply is `{"mode", "listen", "address", "state", "error"}`. `mode` is `off` or `tailnet`. `listen` is the address of the apps on this machine. `state` is `on`, `off`, or `failed`. `address` is the address of the apps on the private network, when the state is `on`. `error` says why the state is `failed`.

### network_set
Put the apps on the private network, or take them off. The change applies at once. The reply is the same view as `network`. A failed apply keeps the mode: the reply has the state `failed`, and `error` says why. Tell the user when the state is `failed`. A run cannot change the network: the reply is `forbidden`.
- `mode` (string, required): `off` or `tailnet`.

### restore
Go back to a version of an app. The files of that version become a new version, with the note "Back to version n". The data of the app does not change. The save runs the check of the app: a refused check returns `invalid` (422) with `details.checks`. The reply is the view of the app. An agent run can go back only in the app of its owner agent: another run gets `not_allowed`.
- `app` (string, required): id or name of the app.
- `workspace` (string, optional): workspace id. It finds an app by its name.
- `version` (number, required): the version to go back to. The newest version returns `invalid` (422). A version that is not there returns `not_found`.

### rename
Change the name of an app: its address `/apps/<name>/`, its skill, and its tool command change together. The data, the shares, the approval, and the private network permission stay. The save makes a new version and runs the check of the app: a refused check returns `invalid` (422) with `details.checks`. A name that another app on this machine uses returns `conflict` (409). The old address stops working at once: there is no redirect. A run cannot rename an app: the reply is `forbidden`. The reply is the view of the app.
- `app` (string, required): id or name of the app.
- `workspace` (string, optional): workspace id. It finds an app by its name.
- `name` (string, required): the new name of the app.

### agents_set
Set the agents that use an app beside its owner agent. The list replaces the last one. The owner agent always stays. The runs of a listed agent, and of its jobs, read the skill of the app and run its tools. A name that is not an agent of the workspace of the app returns `invalid` (422). A run cannot set the list: the reply is `forbidden`. Tell the user to do it. The reply is the view of the app.
- `app` (string, required): id or name of the app.
- `workspace` (string, optional): workspace id. It finds an app by its name.
- `agents` (array, required): the names of the agents. An empty list leaves the owner agent alone.

### activity
Read what happened to an app, newest first. The reply is `{"items": [...]}`. Each item has `kind` (`app.opened`, `app.tool_run`, or `app.activity`), `at`, `actor`, and `text`.
- `app` (string, required): id or name of the app.
- `workspace` (string, optional): workspace id. It finds an app by its name.
- `limit` (number, optional): page size. The default is 50, the most is 200.
- `before` (string, optional): the `at` of the last item of the page before, in RFC 3339. The reply holds the items that are older.

## Related guides

`apps`
`artifacts`
