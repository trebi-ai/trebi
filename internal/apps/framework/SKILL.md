---
name: trebi-apps
description: >
  Build, change, check and save a Trebi app (an artifact of kind app with a page, a tool, or a service).
  Use when you make a new app, change an app, add a tool or a service to an app, or fix a failed app check.
  Triggers: "make an app", "build an app", "change the app", "app check failed", "trebi app new".
---

# Trebi apps

These are the rules to build an app. Follow each rule.

## 1. What an app is

An app is an artifact of kind `app`. It has three levels:

- A page.
- A page and a tool. An agent runs a tool.
- A page and a service. Trebi runs a service.

Use the lowest level that does the work. A tool needs no service. Trebi starts and stops a service. Never start, stop, or schedule an app process yourself. Never install a launchd job, a cron line, or a `tailscale serve` rule for an app.

## 2. Start

Run `trebi app new <name>` for a new app. Add `--service` for a service. Run `trebi app pull <name>` to change an app that exists. It writes the files of the newest version into `./<name>`. Add `@<version>` for an old version. After a rename, pull the app again. Work in that folder.

## 3. Bundle layout

Keep this layout: `trebi.json`, `pyproject.toml`, `uv.lock`, `.python-version`, `src/<package>/`, `migrations/`, `web/`, `tests/`, `skill/SKILL.md`. Put no data in the bundle.

## 4. Manifest

Set `schema` to `trebi-app/1` and `kind` to `app` in `trebi.json`. Name each tool and the service script as an entry of `[project.scripts]` in `pyproject.toml`. Declare each connection operation, the `ask` capability, and each secret that the app uses. Declare nothing that the app does not use. Use the narrowest `access`. Each new capability, secret, or wider access waits for a person. Set `icon` in `trebi.json` to a square picture in `web/`, such as `web/icon.svg`. Use an SVG, or a PNG of 180 px. Keep it at most 64 KiB. Link the same file from the page: `<link rel="icon" href="icon.svg">`. The Apps list and the tab of the page show this picture. A favicon that only the page links does not show in the Apps list. `trebi app new` writes a first icon; change it to a picture that fits the app.

## 5. uv only

Use uv for each Python step. Keep `pyproject.toml` and `uv.lock` in the bundle. Add a package with `uv add <package>`. Add a dev tool with `uv add --dev <tool>`. Run code with `uv run --frozen`. Do not use pip, `requirements.txt`, `setup.py`, or a virtual environment that you make by hand.

## 6. Python

Use Python 3.12. Use the src layout: all code is in `src/<package>/`.

## 7. Libraries

Use FastAPI and uvicorn for a service. Use typer for a tool. Use the standard `sqlite3` module for data. Use pytest for tests. For each other library, give the reason in the version note.

## 8. Data

Keep all records in SQLite at the path in `TREBI_APP_DB`. Turn on WAL mode when you open the database. Do not keep records in JSON files. Put large files (images, models, exports) in the data folder at `TREBI_APP_DATA`. Keep their paths in SQLite. The data folder stays when a version changes. It stays when a person goes back to an old version.

## 9. One store

Put all SQL in one store class. No other module writes SQL.

## 10. Migrations

Change the schema only with a new numbered file in `migrations/`: `001_init.sql`, `002_<what>.sql`, and so on. Never change or delete a migration that a saved version has. Apply the new migrations at start, in number order. Record each one in the database.

## 11. Classes

Give behavior to classes. Give each class its dependencies in `__init__`. Use a module-level function only for a pure conversion. Use it also for the `main()` entry point of `cli.py` and `server.py`, which builds the objects. Do not make `utils.py` or `helpers.py`.

## 12. Records

Use frozen dataclasses for records.

## 13. Types

Give a type to each parameter, return value, and attribute. Trebi runs `ty check`. A warning fails the check too. The ruff rules `ANN` refuse a missing type, because ty does not report it.

## 14. Modules

Put one concept in one module. Keep `server.py` and `cli.py` thin: they read input, call one object, and write output.

## 15. Settings

Read settings only in one `Settings` class. Read them only from the `TREBI_APP_*` variables and `PORT`. Read them one time, at start. `TREBI_APP_URL` is the address of the app on the private network. It is empty when the app is not on the network.

## 16. Service

Bind to `127.0.0.1` and the port in `PORT`. Serve each route under `TREBI_APP_BASE`. Trebi sends the full path `/apps/<name>/…` to the service and adds `X-Forwarded-Prefix`. Answer `GET` on `TREBI_APP_BASE` plus `healthz` with 200. This is the manifest `health`; its default is `/healthz`. Use relative links in each page and each answer. A service route wins over a page file with the same path. Thus do not give a service route the path of a file in `web/`. Change data only in a `POST`, `PUT`, `PATCH`, or `DELETE` route, never in a `GET` route. Trebi refuses a change and a WebSocket from a page of another address. A page that opens a WebSocket or an EventSource closes it when the page is hidden (`visibilitychange`) and opens it again when the page shows, with a backoff. An open connection keeps the service awake. A stop, a new version, or a crash closes each connection (WebSocket code 1012), so the page must open it again. End each open stream when the service stops: keep `timeout_graceful_shutdown` in `uvicorn.run`. A WebSocket route needs the `websockets` package. Stop cleanly on SIGTERM. Write logs as JSON lines to standard output.

## 17. Check mode

The check starts the service with `TREBI_APP_CHECK=1`. Each secret is empty, and there is no Trebi token. The service must start and answer its health path in that mode. Read a secret only when a request needs it.

## 18. Tools

Make each tool command thin: parse the arguments, call the store or a service class, and print the result. Print JSON when the caller gives `--json`. Agents run a tool with `trebi app tool <app> <tool> [args...]`. Each argument after `<tool>` goes to the tool unchanged. Thus give the flags of Trebi before `app`, for example `trebi --workspace <ws> app tool designs list --json`. The output of the tool is the output of the command. The exit code of the tool is the exit code of the command. Only an agent that uses an app can run its tools in a run: the owner agent, or an agent that a person added. When Trebi answers `not_allowed`, ask a person to add your agent to the app.

## 19. Tests

Write a test for each store method and for each tool command. For a service, also write a test for its health path and for each route. Tests use a temporary database, never the data folder. Tests do not read the files of `web/`.

## 20. Skill of the app

Keep `skill/SKILL.md` correct. Its front matter `name` is the app name. It tells agents what the app does, each tool command with an example, and how to change the app. When you change a tool or a behavior, change `skill/SKILL.md` in the same version. To change the name of an app, run `trebi app rename <app> <new-name>`. Trebi changes the `name` line of `skill/SKILL.md`. Do not make a new app to change a name. Do not copy a data folder.

## 21. The save checks

Each save of an app runs the check: the lock, the format, the lint, the types (`ty check`), the tests, and the health of a service. A failed step refuses the save and shows the output of that step. Do not run `trebi app check <dir>` before a save: then the check runs two times. Run it only to check a folder with no save. A save that changes only page files in `web/` (no Python file) uses the last passed check of the same code on this machine. It checks only the bundle rules.

## 22. Save

Save the whole folder as one version: `trebi artifact put <name> --dir <dir> --mode replace --note "<what changed>"`. `--mode replace` makes the new version equal to the folder, so a file that you deleted goes. One request makes one version. Write the note in plain words for a person. Put all changes in one save. Do not save one file at a time: each save runs the check. Save a picture or another binary file with the folder, never as base64 text in a tool call. Do not send files to the address of Trebi with curl.

## 23. Default `pyproject.toml`

Keep these settings:

- ruff: `line-length = 100`.
- ruff lint: `select = ["E", "F", "I", "B", "UP", "SIM", "N", "RUF", "PL", "PT", "ANN"]`.
- ty: `[tool.ty.terminal] error-on-warning = true`.
- The dev group: `ruff`, `ty`, `pytest`.

Do not turn a rule off for the whole project. If you must ignore a rule on one line, give the reason on that line.

## 24. When a check fails

Read the output of the failed step. Fix the cause, not the check. Fix the cause and save again.

## 25. Activity

When a tool or a service does a thing that a person cares about, print one JSON line to standard output: `{"activity": "<text>"}`. Write the text in plain words for a person. Use at most 200 characters. Trebi shows these lines in the activity of the app. Do not print an activity line for each request.
