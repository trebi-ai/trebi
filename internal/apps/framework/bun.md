# Apps with code

Read this file for an app with a tool or a service. Its code is TypeScript on Bun. The rules of `SKILL.md` apply too.

## Layout

Keep this layout: `trebi.json`, `package.json`, `tsconfig.json`, `bun.lock`, `trebi-app/`, `migrations/` (only for tables of your own), `src/`, `web/`, `tests/*_test.ts`, `skill/SKILL.md`. A page with TypeScript code has its source in `web/src/main.ts`. `tsconfig.json` is for an editor only. Put no data in the bundle. The script of a tool and of the service is a `.ts` file under `src/`, such as `src/cli.ts` and `src/server.ts`.

## Packages

Add a package from the npm registry only, with a version or a range. Trebi puts its Bun on no `PATH`. Thus write the package in `dependencies` or `devDependencies` of `package.json`, then run `trebi app upgrade <dir>`: it updates `bun.lock`. Keep `bun.lock` in the bundle. Keep `"workspaces": ["trebi-app"]` and `"@trebi/app": "workspace:*"`. A package with an install script does not work. A package with native code (a `.node`, `.so`, `.dylib`, or `.dll` file) does not work; use a package in plain code or WebAssembly.

A version must be at least 3 days old. `trebi app upgrade <dir>` picks an older version of a range by itself, but it keeps a version that `bun.lock` already names. To close a security fault, and only then, name the exact new version in `trebi.json`: `"runtime": {"bun": {"recent": ["hono@5.0.1"]}}` (10 at most). Remove the entry when `bun.lock` no longer holds the version: a save refuses it.

## What a save refuses

A save refuses `trustedDependencies`; a `check`, `fmt`, or `lint` script; a dependency from a link, a path, or a tag; a package of `bun.lock` with no checksum or with the address of another registry; `bunfig.toml`, `.npmrc`, and `.env` files; a second `package.json` or `bun.lock` in a folder; and the dependency files of Python or of another package manager. It also refuses a version that is less than 3 days old, native code, and a file that holds a key.

## Libraries

Use only `node:` modules, web APIs, `@trebi/app`, and declared packages, and never the `Bun` global. Thus the app can move to another runtime. The check refuses the global, and a reference line to the Bun types.

Use `node:sqlite` and the `Database` class of `@trebi/app` for data. Never use `@duckdb/node-api` or another package with native code. Use `AppServer` of `@trebi/app` for a service. Use `hono` only for many routes. Use `parseArgs` of `node:util` for a tool.

## The Trebi package

Import from `@trebi/app`: `Settings.fromEnv()`, `new Database(path).open()`, `new Migrator(db, folder).apply()`, `JsonLog` for the log (`debug`, `info`, `warn`, `error`) and for `activity(text)`, `openRecords()`, `Router`, and `AppServer`. `Router` takes each route with `method`, `path`, `id`, `title`, `description`, `params` (the text of each parameter of the path, by name), `input`, `output`, `effect`, and `hidden` (section 18 of `SKILL.md`). `openRecords()` gives `list`, `get`, `add`, `change`, and `remove` for the record types of the manifest, with the checks of Trebi. A fault is a `RecordsError` with a `code`. Set `owner` in the values to give a record to a person, for example the person of the viewer of a request. With no `owner`, the main admin owns a new record. An owner and a `person` field take only a person of the workspace. `AppServer` binds to `127.0.0.1`, serves under `TREBI_APP_BASE`, answers the health path, and stops on SIGTERM. Read a secret with `process.env.<NAME>` of `node:process`.

## Code

Trebi has its own fixed format, lint, and type rules. No file of the app changes them. The types are strict. Each function needs a return type. `any`, `console`, and `@ts-` comments fail. Share types between `src/` and `web/src/` with `import type` only. Never edit `web/app.js` by hand: it is the build of `web/src/main.ts`, and `trebi app check --fix <dir>` builds it. A save refuses an `app.js` that is not the build of the source.

## Tests

Use `node:test` and `node:assert`. A test writes no file, reads no variable, and uses no network. Use a database in memory (`new DatabaseSync(":memory:")`) with the migrations applied. For records, use `newRecords()` of the `tests/fixture.ts` that `trebi app new` writes. Test a route through the handler with a `Request`, and start no server.
