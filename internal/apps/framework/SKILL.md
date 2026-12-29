---
name: trebi-apps
description: >
  Build, change, check and save a Trebi app (an artifact of kind app with a page, a tool, or a service).
  Use when you make a new app, change an app, add a tool or a service to an app, or fix a failed app check.
  Triggers: "make an app", "build an app", "change the app", "app check failed", "trebi app new", "app page", "app view", "render check failed".
---

# Trebi apps

These are the rules to build an app. Follow each rule.

## 1. Describe records first

Keep the data of an app in records. Describe them in the `records` block of `trebi.json`. Trebi makes the tables, checks each write, and serves the records to the page, the agents, and the CLI. Use the lowest level that does the work:

- Records alone: data that a person and agents add, read, and change. The app has no code. `trebi app new` writes this level by default.
- Records with code, `--level code`: a tool does work that a write cannot do, such as an import.
- Records with a service, `--level service`: a program must answer requests, or must run while the app is open.

```json
"records": {"car": {"label": "Car", "title": "name", "fields": {
  "name": {"type": "text", "required": true},
  "cost": {"type": "money", "currency": "BRL"}}}}
```

The keys of a type are `label`, `title`, `sort`, `emit`, `snapshot`, `scope`, and `fields`. The field types are `text`, `long_text`, `number`, `money`, `date`, `datetime`, `duration`, `choice`, `yes_no`, `link`, `image`, `file`, `tags`, `repeat`, and `person` (the name of a person of the workspace). `scope` is `shared` (the default: each person sees all records) or `each_person` (a person sees only the records that the person owns, and an admin sees all). A `choice` needs `options`, a `link` needs `to`, and `money` needs `currency`. Do not name a field `id`, `type`, `revision`, `created_at`, `updated_at`, `title`, `owner`, or `viewer`. Use an `image` or `file` field for a photo or a document. The kit form sends it. Never write an upload route in the service. An `image` field takes `max_mb` (at most 100; the default is 15). A `file` field takes `max_mb` (the default is 25) and `accept`, a list of `image`, `pdf`, `text`, `csv`, `json`, `zip`, `audio`, and `video` (the default is `image` and `pdf`). An app keeps at most 2 GiB of files; `data.files_max` in `trebi.json` sets another number of bytes.

A save applies a new type or a new field at once. A change that can lose data waits for a person in the Inbox. To rename a type or a field, set `was` to the old name. To delete a field, name it in `drop` of its type. To delete a type, set `remove` to true. A save refuses a type or a field that is gone with none of these. It also refuses a change of the kind of a value, such as text to number: add a field with a new name.

To let a job react to a record, add `emit` to the record type: a list of `created`, `changed`, and `removed`. The job route is in `routes/app.yaml` with `types: [<app>.<type>.created]`. For example, `"service": {"emit": ["created"], "fields": {…}}` in the app `car-care`, and `types: [car-care.service.created]` in the route, start a job for each new service.

A page loads `<script type="module" src="/_t/elements@1/trebi.js"></script>`. Then `trebi.records("car")` gives `list`, `get`, `add`, `change`, `remove`, and `aggregate`, and `trebi.recordTypes()` gives the types. `trebi.live({records: ["car"], onChange, onResync})` opens the live socket of the app. It closes the socket while the page is hidden. Read the records again in `onChange` and in `onResync`.

Agents and people use the records with no tool: `trebi app records list <app> car`, `trebi app records add <app> car --set name=Civic`, and `trebi app records change <app> car <id> --set cost=320`.

Above 25,000 records of a type, Trebi writes a sorted Parquet copy for the page: `_trebi/snapshots/<type>.json` names the file.
Up to 100,000 records, the next read after a change makes a new copy. Above, a timer does (`"snapshot": {"every": "15m"}`, from `1m` to `24h`).
`snapshot` also takes `"sort"` (a date, date and time, or number field) and `"off": true`. A copy is at most 128 MiB: for more, make a summary in the service.
A service writes the copy of its own table to `snapshots/<name>.json` and `snapshots/<name>/<version>.parquet` of its data folder: sorted by time, snappy, 131,072 rows per row group, a temp file and then a rename. Keep the newest two versions.
That copy needs a library of the service: `hyparquet-writer`. Do not use `@duckdb/node-api`: it is native code.

No own table with the name of a record type. Code never makes or changes a record table: it uses `openRecords()` of `@trebi/app`. A save refuses a migration that makes such a table.

## 2. What an app is

An app is an artifact of kind `app`. It has four levels:

- A page.
- A page with records. Trebi keeps them, and the app has no code.
- A page and a tool. An agent runs a tool.
- A page and a service. Trebi runs a service.

Use the lowest level that does the work. A tool needs no service. Trebi starts and stops a service. Never start, stop, or schedule an app process yourself. Never install a launchd job, a cron line, or a `tailscale serve` rule for an app.

## 3. Code

The code of an app is TypeScript on Bun. It uses only `node:` modules, web APIs, `@trebi/app`, and declared packages, and never the `Bun` global. An app has no Python code. For work on large data (about 1 million rows or more) or with a Python library, make the data with a job, and let the app show it.

The kit elements and the view types are in `catalog.md`. Use only these.

## 4. Start

Run `trebi app new <name>` for a new app. It writes a records app. Add `--level code` for a tool, or `--service` (the same as `--level service`) for a service. Run `trebi app pull <name>` to change an app that exists. It writes the files of the newest version into `./<name>`. Add `@<version>` for an old version. After a rename, pull the app again. Work in that folder.

## 5. The reference of the code

Read `bun.md` in the folder of this skill before you write code. It has the layout, the tools, and the libraries. For each library that it does not name, give the reason in the version note.

## 6. Manifest

Set `schema` to `trebi-app/1` and `kind` to `app` in `trebi.json`. For an app with a tool or a service, set `runtime` to `{"bun": {}}`. The script of each tool and of the service is a `.ts` file under `src/`. Declare each connection operation, the `ask` capability, and each secret that the app uses. Declare nothing that the app does not use. Use the narrowest `access`. Each new capability, secret, or wider access waits for a person. Set `icon` in `trebi.json` to a square picture in `web/`, such as `web/icon.svg`. Use an SVG, or a PNG of 180 px. Keep it at most 64 KiB. The Apps list shows this picture. `trebi app new` writes a first icon; change it to a picture that fits the app. Do not link it from the page with `rel="icon"`: the browser tab shows the icon of the look (section 6a).

## 6a. Look

Each app has a look: a color, an icon, a short name, and a theme. Write it in the `design` block of `trebi.json` when you make the app.

```json
"design": {"color": "blue", "icon": "car", "short_name": "Car care", "theme": "auto"}
```

- Pick the look from the description of the app. Use the icon that shows the main thing of the app. Use a color that fits the subject. Do not use red for an app that is not about alerts or health, because red looks like an error.
- Use a color name from `trebi app design-options`. Use a custom `#rrggbb` color only when the person asks for it. Trebi refuses a custom color that is too light or too dark for buttons.
- Use a short name of 1 to 12 characters. It shows under the icon on the Home Screen of a phone.
- Use `theme: auto` unless the person asks for a light or a dark app.
- Trebi makes the browser tab icon, the Home Screen icons, and the web app description from the look. Do not add a favicon, an `apple-touch-icon`, or a `manifest.webmanifest` to the bundle. Do not set `--t-primary` in your CSS.
- After the save, tell the person the look in one sentence, and offer a change. Example: "I gave Car care a blue car icon. Do you want another color or icon?"
- When the person asks for another look, use `app.design_set` (or `trebi app design <app> --color … --icon …`). Do not save a new version for a change of the look only. A look that the person set wins over the `design` block.

| App | Icon | Color |
| --- | --- | --- |
| Car care, vehicle service | `car` | `blue` |
| Garden, plants | `leaf` or `sprout` | `green` |
| Finance, budget | `wallet` | `teal` |
| To-do list | `list-todo` | `indigo` |
| Reminders | `bell` | `amber` |
| Appointments | `calendar-check` | `purple` |
| Recipes, meals | `chef-hat` | `orange` |
| Health, medicine | `heart-pulse` | `rose` |
| Reading, books | `book-open` | `sky` |
| Travel | `plane` | `sky` |
| Home, house | `house` | `slate` |
| Pets | `paw-print` | `amber` |
| Fitness | `dumbbell` | `lime` |

A service that serves its own HTML adds these tags to its `<head>`. Make each path relative to the app base. `trebi app design <app> --json` gives the color in `design.light.primary`.

```html
<link rel="icon" href="_trebi/icon.svg" type="image/svg+xml">
<link rel="icon" href="_trebi/icon-32.png" sizes="32x32">
<link rel="apple-touch-icon" href="_trebi/apple-touch-icon.png">
<link rel="manifest" href="_trebi/manifest.webmanifest">
<meta name="theme-color" content="<color>">
<meta name="apple-mobile-web-app-title" content="<short name>">
<link rel="stylesheet" href="_trebi/design.css">
```

## 7. The Trebi package

The folder `trebi-app/` holds the common code of an app: the settings, the database, the migrations, the logs, the activity line, and the viewer. Import it, and do not write that code again. Read the person of a request from `viewer(request)`. It gives `person`, `role` (`admin`, `member`, or `guest`), `via`, and `guest`. A guest has the password of the app and no person name. Trebi refuses each change of a guest. Never read a network login header. Do not edit `trebi-app/`: a save refuses a changed copy. Run `trebi app upgrade <dir>` to move to a newer package. It also updates the lock file.

## 8. What an app can do

An app has no sandbox: no wall holds a service or a tool. It has the access of the user of this machine. Thus keep these rules yourself. A service reads only its bundle, its data folder, and its temporary folder (`TMPDIR`). It writes only the data folder and the temporary folder. It answers only on its port: it listens only on `127.0.0.1` and the port in `PORT`, and it opens no second port. Trebi looks at the ports once after each start and stops a service that opens another one. This check finds mistakes and does not isolate an app. It reads only the Trebi variables and its declared secrets. It does not run a program, load native code, or call the internet. It calls Trebi only for a connection operation or `ask` that the manifest declares. A tool gets only its declared secrets and no variable of the caller. A tool keeps the same rules, it has no port, and it can also read and write the folder of the command. Put each file that stays in the data folder. Declare each secret.

Put no key or token in a file of the app: a save refuses a text with the form of a known key. Name the secret in `secrets` of `trebi.json`, set its value with `trebi secret set`, and read it by its name from the environment.

## 9. Data

Keep all records in SQLite at the path in `TREBI_APP_DB`. Open it with the database class of the Trebi package, which turns on WAL mode. Do not keep records in JSON files. Put large files (images, models, exports) in the data folder at `TREBI_APP_DATA`. Keep their paths in SQLite. The data folder stays when a version changes. It stays when a person goes back to an old version.

When `trebi.json` has a `records` block, Trebi makes the record tables. Use the records module for records. Never make or change a record table in the service.

## 10. One store

Put all SQL in one store class. No other module writes SQL.

## 11. Migrations

Change the schema only with a new numbered file in `migrations/`: `001_init.sql`, `002_<what>.sql`, and so on. Never change or delete a migration that a saved version has. Apply them at start with the migrator of the Trebi package.

## 12. Classes

Give behavior to classes. Give each class its dependencies in its constructor. Use a module-level function only for a pure conversion and for the `main()` of an entry point, which builds the objects. Put one concept in one module. Keep the entry points of the service and of a tool thin: they read input, call one object, and write output. Do not make a `utils` or a `helpers` module.

## 13. Types

Give a type to each parameter, return value, and attribute. The check refuses a type fault and a missing type. Do not turn a rule off for the whole project. If you must ignore a rule on one line, give the reason on that line.

## 14. Settings

Read settings only through the `Settings` class of the Trebi package, one time, at start. It reads the `TREBI_APP_*` variables and `PORT`. `TREBI_APP_URL` is the address of the app on the private network. It is empty when the app is not on the network. Read each secret by its name.

## 15. Service

Bind to `127.0.0.1` and the port in `PORT`. Serve each route under `TREBI_APP_BASE`. Trebi sends the full path `/apps/<name>/…` to the service and adds `X-Forwarded-Prefix`. Answer `GET` on `TREBI_APP_BASE` plus `healthz` with 200. This is the manifest `health`; its default is `/healthz`. A service route wins over a page file with the same path. Thus do not give a service route the path of a file in `web/`. Change data only in a `POST`, `PUT`, `PATCH`, or `DELETE` route, never in a `GET` route. Trebi refuses a change and a WebSocket from a page of another address. A page that opens a WebSocket or an EventSource closes it when the page is hidden (`visibilitychange`) and opens it again when the page shows, with a backoff. An open connection keeps the service awake. A stop, a new version, or a crash closes each connection (WebSocket code 1012), so the page must open it again. End each open stream when the service stops. Stop cleanly on SIGTERM.

Use `reminders` for a date of a record. The service does not need to run. It needs `records`, and there are at most 20. Each entry has `record`, `date` (a date or date-time field), `to`, `text`, and an optional `name`, `before` or `after` (such as `7d` or `1d12h`), `at` (the time of a date with no time, default `09:00`), and `when` (`<field>:<op>:<value>`). `to` is `owner`, `admins`, `members`, `everyone`, a person name, `record_owner` (the owner of the record), or `field:<name>` (the person in a `person` field). A reminder of an `each_person` type goes only to the owner of the record and the admins. `text` takes `{field}`, `{link.field}`, and `{field|date}`. A new reminder does not send notices for a time that is past. For a car care app: `{"record": "service", "date": "next_due", "before": "7d", "to": "owner", "text": "{kind} for {car.name} is due on {next_due}", "when": "done_on:empty:true"}`. List the next ones with `trebi app reminders <app>`.

Do not keep a clock in the service. Put each repeated task in `schedules` of the manifest, so that the service can sleep. Each entry has `name`, `when`, one of `tool` (a tool of the app) and `call` (a path under `routes`; Trebi sends `POST`), and an optional `timezone`. The forms of `when` are `each day at HH:MM`, `each monday, thursday at HH:MM`, `each weekday at HH:MM`, `each month on day N at HH:MM`, `each N minutes` (5 or more), `each N hours`, and a 5-field cron. A run has a limit of 10 minutes for a tool and 5 minutes for a call. Test one with `trebi app schedule run <app> <name>`.

To tell a person, declare `capabilities.notify` and call `notify()` from the service. Never add web push or e-mail code to an app. `notify` has `to` (`owner`, `admins`, `members`, `everyone`, or person names) and an optional `per_hour` (default 20, at most 120). `owner` is the admins of the workspace. A person allows the targets once, and a new target asks again. The call is `notify({to, title, body?, key?, link?, urgent?})`. It gives the ids of the Inbox items. The same `key` updates the open item. `link` is a path of the app, such as `#/service/1`. Too many notices raise an error with the retry time.

## 16. Check mode

The check starts the service with `TREBI_APP_CHECK=1`. Each secret is empty, and there is no Trebi token. The service must start and answer its health path in that mode. Read a secret only when a request needs it.

## 17. Tools

Make each tool command thin: parse the arguments, call the store or a service class, and print the result with `process.stdout.write`. Print JSON when the caller gives `--json`. With no argument, read one JSON object from the input: `trebi app call <app> tool.<name>` gives the `input` of the tool there. Agents run a tool with `trebi app tool <app> <tool> [args...]`. Each argument after `<tool>` goes to the tool unchanged. Thus give the flags of Trebi before `app`, for example `trebi --workspace <ws> app tool designs list --json`. The output of the tool is the output of the command. The exit code of the tool is the exit code of the command. Only an agent that uses an app can run its tools in a run: the owner agent, or an agent that a person added. When Trebi answers `not_allowed`, ask a person to add your agent to the app.

## 18. Operations

Declare each route of a service with the route helper of the Trebi package (`Router`). Give each route an id, a title, a description, and an input schema in plain words, because the AI chooses by them. Set `effect` when the method does not say it. Run `trebi app spec <dir>` after each route change. Give each tool an `input`, an `output`, and an `effect` in `trebi.json`.

A save refuses an endpoint that agents can use while a detail is missing. Give each route and each tool:

- a `description`: what it does.
- an `input`: an object with a `description` for each property. Trebi gives a route with no input an empty one. A tool that takes nothing has `{"type": "object", "properties": {}}`.
- a text in `params` for each parameter of the path of a route.
- an `output`: an object with its properties, or a list with its `items` described the same way. Another value, a map, and `null` need a `description`. The text of each property is not required.

Mark a route that only the page uses with `hidden` and the reason, such as `hidden: "a WebSocket of the page"`. Agents cannot see or call it, and it needs no other detail. The app page shows it with the reason.

## 19. Pages

- Kit first. Use this order: declared `views` with no page; then the elements of `catalog.md` in your own page (`/_t/app@1/index.js`); then a custom view. Write a custom view only for a screen that no view type and no element can show.
- A records app has no build step. Write plain HTML and plain ES modules (`<script type="module">`). Do not use a bundler, `npm`, or a CDN for a page of a records app. A service app may bundle its own TypeScript, but its page loads the kit from `/_t/`.
- Use no CSS framework and no component library (no Tailwind, Bootstrap, Bulma, Web Awesome, Ionic, shadcn). The kit gives the layout, the forms, and the lists.
- Use only the theme tokens of Trebi (`var(--t-…)`) for colors, borders, and fonts, such as `var(--t-foreground)`, `var(--t-background)`, `var(--t-border)`, and `var(--t-font-sans)`. Do not write a fixed color (`#hex`, `rgb()`, `hsl()`, `oklch()`, or a color name). The check refuses a fixed color. A page with no kit element loads `/_t/elements@1/trebi.js` to get the tokens.
- Use `react@1` only in a custom view that needs it, such as a large interactive editor. A view type or a kit element is always the better choice.
- A custom view is a web component named `<app>-<view>`. It gets the properties `records` (the records of the app; `records.client(type)` reads and writes one type) and `view` (its view). It reads and writes only through `records`.
- Make each control at least 44 × 44 px on a phone. Do not set a fixed width above 360 px. Do not make a page that scrolls sideways; a wide `t-table` uses `layout="auto"`.
- Use relative links in each page and each answer.
- Run `trebi app check` with `--fix` (section 22). Its `render` step opens the page at 390, 820, and 1280 px. Fix each line of that step. Look at the screenshots in the `--shots` folder before the save.

## 20. Tests

Write a test for each store method and for each tool command. For a service, also write a test for each route. Tests use a temporary database, never the data folder. Tests do not read the files of `web/`.

## 21. Skill of the app

Keep `skill/SKILL.md` correct. Its front matter `name` is the app name. It tells agents what the app does, each tool command with an example, and how to change the app. When you change a tool or a behavior, change `skill/SKILL.md` in the same version. To change the name of an app, run `trebi app rename <app> <new-name>`. Trebi changes the `name` line of `skill/SKILL.md`. Do not make a new app to change a name. Do not copy a data folder.

## 22. Check before the save

Run `trebi app check --fix <dir>` before a save. It formats the code, fixes the lint faults that it can, builds the page, and runs the check. Each save of an app also runs the check: the bundle rules, the details of the endpoints (section 18), the lock, the format, the lint, the types, the tests, the health of a service, and the render step (section 19). A failed step refuses the save and shows the output of that step. Do not run `trebi app check <dir>` without `--fix` before a save: it only does the work of the save two times.

## 23. Save

Save the whole folder as one version: `trebi artifact put <name> --dir <dir> --mode replace --base <version that you pulled> --note "<what changed>"`. Leave out `--base` for a new app. In a run, the folder must be inside the working folder of the run, so pull the app into a temporary folder there, and delete it after the save. `--mode replace` makes the new version equal to the folder, so a file that you deleted goes. One request makes one version. Write the note in plain words for a person. Put all changes in one save. Do not save one file at a time: each save runs the check. Save a picture or another binary file with the folder, never as base64 text in a tool call. Do not send files to the address of Trebi with curl.

## 24. When a check fails

Read the output of the failed step. Fix the cause, not the check. Fix the cause and save again.

## 25. Activity

When a tool or a service does a thing that a person cares about, write one JSON line to standard output with the Trebi package: `{"activity": "<text>"}`. Write the text in plain words for a person. Use at most 200 characters. Trebi shows these lines in the activity of the app. Do not print an activity line for each request.

## 26. Logs

Make the log with `new JsonLog()` of `@trebi/app`. Call `log.debug`, `log.info`, `log.warn`, or `log.error` with an event name and the fields. Do not use `console.*`: the check refuses it. `AppServer` logs each request and each error that nothing catches, so do not log them again. Log one line at each decision of the app and at each failure of an outside call. Name events `noun.verb`, for example `order.send`. Put ids, counts, and times in the fields. Never log record content, personal fields, or secrets. Use `debug` for detail that helps only while you look for a fault. Read the log with `trebi app logs <app> --level warn`, then `trebi app logs <app> --trace <id>`.

Before you change an app, read its problems: `trebi app problems <app>`, then `trebi app problems show <app> <problem>`. After you save the fix, run `trebi app problems fix <app> <problem>`.

Trebi records the pages, the clicks, and the errors of each app by itself. Do not write your own analytics, and do not load the script of another service for it. `trebi app usage <app>` shows the counts. Rules:

- Call `trebi.track("movie.shared", {seats: 2})` only for a result that no click shows, for example the end of an import. Use a name `noun.verb`. The fields are numbers, booleans, and fixed words of the source.
- Never put the name of a record, a name of a person, or typed text in `trebi.track` or in `data-track`.
- Put `data-track="Show poster"` on a control with no fixed text, for example an icon button of your own. Trebi keeps a label only when the text is in the source of the app.
- Put `data-private` on each element of your own that shows private text outside the kit.
- Trebi adds the recorder to each HTML file of the app. A page that the service makes does not get it: put `<script type="module" src="/_t/elements@1/capture.js"></script>` in its head.

## 27. Chat

Add a chat when a person wants to ask about the records in plain words, not fill a form. `trebi app new <name> --chat` writes a records app with a chat. In `trebi.json`:

```json
"capabilities": {"chat": {
  "options": [{"harness": "claude", "models": ["haiku"], "efforts": ["low"]}],
  "instructions": "skill/CHAT.md",
  "tools": "read"
}}
```

Start with `tools: read`, a small model, and `low` effort. Use `change` only when the person wants the AI to change data: Trebi then asks the person for each change. Set `network: true` only on request.

The AI chooses an operation by its title, description, and input schema. Give each route of the service clear ones through the route helper (rule 18).

`t-chat` gives the AI the page actions of `t-app`. Add your own with `app.actions.define` only for a view that the kit does not have. A page action changes what the page shows. It never saves data. In the compact app, `t-chat` is hidden: the chat panel of the agent runs the page actions.

Write `skill/CHAT.md` in short and plain sentences: the subject of the app, the record types, what to answer, and what to refuse. Put `<t-chat>` in a `t-app` view, and set its property `data` to the record in view.

