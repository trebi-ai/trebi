# Deno apps

Read this file for an app with the runtime `deno`. The rules of `SKILL.md` apply too.

## Layout

Keep this layout: `trebi.json`, `deno.json`, `deno.lock`, `trebi-app/`, `migrations/` (only for tables of your own), `src/`, `web/`, `tests/*_test.ts`, `skill/SKILL.md`. A page with TypeScript code has its source in `web/src/main.ts`. Name `./trebi-app` in `workspace` of `deno.json`. Put no data in the bundle. The script of a tool and of the service is a `.ts` file under `src/`, such as `src/cli.ts` and `src/server.ts`.

## Packages

Add a package from `jsr:` or `npm:` only. Trebi puts its Deno on no `PATH`. Thus write the package in `imports` of `deno.json`, then run `trebi app upgrade <dir>`: it updates `deno.lock`. When the machine has its own `deno`, `deno add jsr:…` or `deno add npm:…` also does this. Keep `deno.lock` in the bundle. Never set `"lock": false`, `nodeModulesDir`, `vendor`, or `importMap`. Do not make a `package.json`. A package with an install script does not work. Never use `deno task` or `deno compile`. Trebi ignores `permissions` in `deno.json`: it makes the permissions itself.

## Libraries

Use only `node:` modules, web APIs, `@trebi/app`, and declared packages, and never the `Deno` global. Thus the app can move to another runtime. The check refuses the global.

Use `node:sqlite` and the `Database` class of `@trebi/app` for data. Never use `jsr:@db/sqlite` or `@duckdb/node-api`: they load native code, and the sandbox refuses it. Use `AppServer` of `@trebi/app` for a service. Use Hono (`jsr:@hono/hono`) only for many routes. Use `parseArgs` of `node:util` for a tool.

## The Trebi package

Import from `@trebi/app`: `Settings.fromEnv()`, `new Database(path).open()`, `new Migrator(db, folder).apply()`, `JsonLog` for the log (`debug`, `info`, `warn`, `error`) and for `activity(text)`, `openRecords()`, and `AppServer`. `openRecords()` gives `list`, `get`, `add`, `change`, and `remove` for the record types of the manifest, with the checks of Trebi. A fault is a `RecordsError` with a `code`. Set `owner` in the values to give a record to a person, for example the person of the viewer of a request. With no `owner`, the main admin owns a new record. An owner and a `person` field take only a person of the workspace. `AppServer` binds to `127.0.0.1`, serves under `TREBI_APP_BASE`, answers the health path, and stops on SIGTERM. Read a secret with `process.env.<NAME>` of `node:process`. Do not read all variables at one time: the sandbox refuses it.

## Code

Keep the strict compiler and lint settings of the `deno.json` that `trebi app new` writes, and its `lib`. Add no reference line for the Deno types. Share types between `src/` and `web/src/` with `import type` only. Never edit `web/app.js` by hand: it is the build of `web/src/main.ts`, and `trebi app check --fix <dir>` builds it. A save refuses an `app.js` that is not the build of the source.

## Tests

Use `node:test` and `node:assert`. The test step can only read the bundle: a test writes no file, reads no variable, and uses no network. Use a database in memory (`new DatabaseSync(":memory:")`) with the migrations applied. For records, use `newRecords()` of the `tests/fixture.ts` that `trebi app new` writes. Test a route through the handler with a `Request`, and start no server.
