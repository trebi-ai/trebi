---
topic: apps
title: Apps
description: What an app is, how to check it, approve it, start it, read it, and go back to a version, and who can do each.
---

# Apps

An app is a page with a program of its own. Trebi serves it at its own address on this machine, and it can serve it on the private network. An agent makes an app as an artifact: the `trebi.json` of the bundle has the schema `trebi-app/1`. A page with no such description stays a plain artifact, and it is not in the list of the apps.

An app has one of three levels. A `page` app is a page only. A `tool` app also has tools: scripts that the agents of the app run. A `service` app also has a service: a program that Trebi starts, watches, and stops. The owner of an app is the agent or the assistant that saved it. Its data is in a folder of its own, and a new version keeps the data.

## Check an app before its save

A save of an app with a tool or a service runs the check of the app: the rules of the bundle, then the steps of `uv` (lock, sync, format, lint, types, tests), then the health of the service. A failed step refuses the save. Run the same check on a folder before the save:

```bash
trebi app check ./designs
trebi app check ./designs --name designs --json
```

`trebi app check` is **local only** and needs no daemon: it runs the checks on the folder as it is. The exit code is 1 when a step fails, and the output shows the step that failed.

## List and read the apps

```bash
trebi app ls
trebi app ls --workspace reports --limit 20 --json
trebi app show designs --workspace reports --json
```

`ls` lists the apps by name: the name, the title, the level, the state, and the address. `show` gives one app: its level, its state, its tools, its service, the agents that use it, and an install error when the last install failed. `<app>` is the name of the app with `--workspace`, or the id of its artifact. An app named `network` is reachable only by its id, because `trebi app network` is the private network.

`state` is the state of the service: `ready`, `sleeping`, `starting`, `needs_approval`, `crashed`, or `stopped`. An app with no service is `ready`.

## Start, stop, and restart

```bash
trebi app start shop
trebi app stop shop
trebi app restart shop --json
```

A person and the assistant can start, stop, and restart a service. A run cannot: Trebi answers `forbidden`. In a run, tell the user which app to start or to stop. An app with no service answers `invalid`: nothing of it runs on its own. A service that waits for the approval of a person answers `needs_approval`.

A stop stays across a restart of Trebi. A new version of the app stops a service that runs. A service with the start `always` starts again at once, and a service that starts when opened starts at its next request. A service that a person stopped stays stopped.

## Approve an app

Trebi asks you once, in the Inbox, before the first start of a service of an app. It asks again before the first time an app opens on the private network, and when a new version asks for more: a service, a wider access, a new secret, the AI, or a new connection operation. The item shows what the app wants in plain words. **Allow and start** gives the app all of it and starts the service. For an app with no service, the button is **Allow**. **Deny** keeps the app stopped. A version that asks for nothing new saves with no question, and a version that you save yourself needs no question.

While the item waits, the app shows the state `needs_approval`, and `trebi app show` shows `approval.state` as `pending`.

```bash
trebi app allow shop
trebi app allow designs --workspace reports --json
trebi app deny shop
```

`allow` gives the app what its version asks for. `deny` keeps the app stopped. Each command prints the lines of what you allowed or denied. Only a person can decide: in a run, the commands fail. In a run, tell the user to decide in the Inbox. An app with nothing that waits answers `invalid`.

## Read the log and the data

```bash
trebi app logs shop --lines 50
trebi app logs shop --json
trebi app data designs
trebi app data designs designs/ --json
trebi app data designs designs/chair.png --out chair.png
```

`logs` gives the end of the log of the service. `--lines` is the number of lines; the default is 200 and the most is 5000. Each line is one row of the log: the time, the stream (`stdout` or `stderr`), and the text.

`data` reads the data folder of the app. With no path, or with a folder, it lists the entries of one level. With a file, it writes the file: to `--out`, or to the output. A path cannot leave the data folder.

## The private network

```bash
trebi app network
trebi app network --on
trebi app network --off
trebi app network --json
```

`network` shows the state of the private network for the apps: `on`, `off`, or `failed`. `--on` puts the apps on the network and `--off` takes them off; the change applies at once. Only an app with the access `private_network` opens on the network, and it shows that address in `network_url`. The network needs the program of Tailscale on this machine: without it, the state is `failed` and `error` says why.

A person and the assistant can change the network. A run cannot: Trebi answers `forbidden`.

## Go back to a version

```bash
trebi artifact versions designs --workspace reports --json
trebi app restore designs 2 --workspace reports --json
```

`restore` saves the files of an old version as a new version, with the note "Back to version n". The data of the app does not change. The newest version is refused: there is nothing to go back to. The save runs the check of the app, as any save does: a refused check answers `invalid` with the report of the check in `details.checks`.

A person, the assistant, and the owner agent of the app can go back to a version. Any other run gets `not_allowed`.

## Read the activity

```bash
trebi app activity designs --limit 20 --json
trebi app activity designs --before 2026-12-19T10:00:00Z --json
```

`activity` lists what happened to the app, newest first. A kind tells each row: `app.opened` (a viewer opened the app), `app.tool_run` (an agent ran a tool of the app), or `app.activity` (a note that the app wrote). `--before` is the `at` of the last row of the page before, and the next page holds the rows that are older.
