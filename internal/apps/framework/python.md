# Python apps

Read this file for an app with the runtime `uv`. The rules of `SKILL.md` apply too.

## Layout

Keep this layout: `trebi.json`, `pyproject.toml`, `uv.lock`, `.python-version`, `trebi-app/`, `migrations/` (only for tables of your own), `src/<package>/`, `web/`, `tests/test_*.py`, `skill/SKILL.md`. Put no data in the bundle. Name the script of each tool and of the service as an entry of `[project.scripts]` in `pyproject.toml`.

## uv only

Use uv for each Python step. Keep `pyproject.toml` and `uv.lock` in the bundle. Add a package with `uv add <package>`. Add a dev tool with `uv add --dev <tool>`. Run code with `uv run --frozen`. Do not use pip, `requirements.txt`, `setup.py`, or a virtual environment that you make by hand.

## Python

Use Python 3.12. Use the src layout: all code is in `src/<package>/`.

## Libraries

Use FastAPI and uvicorn for a service. Use typer for a tool. Use the standard `sqlite3` module for data. Use pytest for tests.

## The Trebi package

Keep `trebi-app` in the dependencies, with `trebi-app = { path = "trebi-app" }` in `[tool.uv.sources]`. Import from `trebi_app`: `Settings.from_env(os.environ)`, `Database(path).connect()`, `Migrator(conn, folder).apply()`, `Log.get()` for the log (`debug`, `info`, `warn`, `error`), `TraceMiddleware` for the request lines of a service, and `Activity(sys.stdout).note(text)`. `open_records()` gives `list`, `get`, `add`, `change`, and `remove` for the record types of the manifest, with the checks of Trebi. A fault is a `RecordsError` with a `code`. Set `owner` in the values to give a record to a person, for example the person of the viewer of a request. With no `owner`, the main admin owns a new record. An owner and a `person` field take only a person of the workspace.

## Records

Use frozen dataclasses for records.

## Service

Serve the health path and each route with the prefix of `TREBI_APP_BASE`. Bind uvicorn to `127.0.0.1` and `settings.port`, with `log_config=None`. Keep `timeout_graceful_shutdown` in `uvicorn.run`, so that an open stream ends at a stop. A WebSocket route needs the `websockets` package.

## Default `pyproject.toml`

Keep these settings:

- ruff: `line-length = 100`.
- ruff lint: `select = ["E", "F", "I", "B", "UP", "SIM", "N", "RUF", "PL", "PT", "ANN"]`.
- ty: `[tool.ty.terminal] error-on-warning = true`.
- ruff: `extend-exclude = ["trebi-app"]`.
- The dev group: `ruff`, `ty`, `pytest`.

Do not turn a rule off for the whole project. If you must ignore a rule on one line, give the reason on that line.
