# harness

Harness operations: manage agent harness tools, their login state, and the model services that they speak to.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message"}}` unchanged, with `isError: true`.

Per-harness defaults live in `config.yaml` and are set with the `config` tool:

- `tools.<name>.model`: session model, passed as a launch flag.
- `tools.<name>.effort`: session reasoning effort; levels are per harness.
- `tools.<name>.env.<KEY>`: environment for every trebi launch of that harness.

A job may override model and effort under its own `harness:` node. Neither ever
writes the vendor's own config file, so a shared-mode interactive CLI is not
affected.

## Actions

### list
List harnesses. No input fields. Each row has `name`, `label`, `vendor`, `home`, `bin_path`, `enabled` (the user turned it on), `installed` (a binary in the bin store or on PATH), `terminal_login` (a vendor login in the user home), `installable`, `hidden` (Advanced mode only), `auth_mode`, `login_modes`, `keychain_bound`, `auth_ok`, `auth_status`, `auth_detail`, `auth_account` (the email or the provider list, for display), `auth_probed_at`, `auth_expires_at`, `model`, `power_model` (the set value: `""` is the default, `off` is none) and `power_model_default` (both absent when the harness takes no model), `effort`, `effort_levels` (a list; `null` for a free variant name; empty when the harness has no effort), `approval` (`ask` or `auto`), `pause_at` (the auto pause percent; 0 is off), `backup` (the name of the backup harness, or `null`), `backup_active` (`{harness, until, pause_id}` while the jobs of this harness run on the backup, else `null`), `service` (`{id, label, address, model, speaks, key}` when a run of this harness speaks to a model service and not to the vendor of its program: a variant with a service (see `create`), or the base codex with a shared login when its machine setup names a service, for example `ZAI`; else `null`. `key` is `true` when the key of the service is saved or is on this machine. The row never holds the key), `reports_usage` (Trebi reads the usage windows of this harness; `false` when `service` is set, because such a run uses no plan of the vendor), `limits_read` (the result of the last limits read: `ok`, `unavailable` when the login gets no numbers on request, for example a saved key, `unsupported` when the program cannot read limits, `failed`, or `null` before the first read), and `asks_approval` (false when the harness cannot ask before it uses a tool; such a harness runs only with `approval: auto`). The version fields: `version` (the version that runs use), `latest_version`, `update_available`, `updates` (`auto` or `keep`), `can_install` (Trebi can install the program), `can_update` (Trebi can update this harness), `can_choose_version` (`version` can install a named version), `updating` (an update runs now or waits for the end of a run), `installs` (the versions that Trebi installed, oldest first), `source` (`visor` when runs use the copy that Trebi installed, `system` when they use the program on this machine, or `null` when the program is not installed), and `last_update` (`{at, from, to, ok, error}` or `null`). `own_files` is the number of config files in "Trebi's own" mode (see `files`). The variant fields: `base` (the harness whose program a variant runs; empty for a built-in harness), `env` (a list of `{key, value, secret, set}`; a secret has no `value`, and `set` tells if it has one), `sign_in` (how a run signs in: `existing` (the login of the user on this machine), `own`, `key` (an API key in `env`: codex and pi), `token` (a login token in `CLAUDE_CODE_OAUTH_TOKEN`: Claude Code), or `service` (a variant with a service, or Claude Code with `ANTHROPIC_BASE_URL`); `null` for a harness that is not a base of a variant), and `jobs` (the number of jobs and agents that use the harness). `preferences` gives the parts of the own setup of the user that the runs use, as `on`, `off`, `same`, `always`, or `null` (see `patch`).

### patch
Change the settings of one harness. Set at least one field. The reply is the full harness row, as in `list`. A variant does not take `updates` or `version`: it updates with its base.
- `name` (string, required): harness name.
- `enabled` (boolean, optional): turn the harness on or off. A job on a harness that is off does not run. The default harness for new jobs cannot be turned off.
- `auth_mode` (string, optional): `shared` (the same login as the terminal) or `separate` (a login for Trebi only).
- `model` (string, optional): the default model of new runs. `""` clears it.
- `power_model` (string, optional): the model of a chat with Power on. `""` sets the default, and `off` sets none. The default is `opus` for claude and for a variant of claude that uses the Anthropic API. Each other harness has no default.
- `effort` (string, optional): the default effort level, from `effort_levels`. `""` clears it.
- `approval` (string, optional): `ask` (Trebi asks the user before a job uses a tool) or `auto` (jobs use tools with no approval). Grok cannot ask, so a Grok job runs only with `auto`.
- `pause_at` (number, optional): Trebi pauses the jobs of this harness when a usage window reaches this percent, until the window resets. 1 to 100; `0` turns it off. The default is 99. A variant without its own value uses the value of its base. See the `pause` tool.
- `backup` (string, optional): the harness that runs the jobs of this harness when it is near a usage limit. `""` clears it. A harness cannot be its own backup, and backups cannot make a loop; a refused value answers 400 `invalid`. A job opts out with `backup: false` in its `harness` mapping. Without a `pause_at` value, a harness with a backup moves its jobs only at the hard limit.
- `updates` (string, optional): `auto` (Trebi updates the program) or `keep` (Trebi runs a kept copy).
- `version` (string, optional): the version to keep or to install.
- `compat` (object, optional): which Claude files a harness also reads: `{"claude": {"agents", "hooks"}}`, each a boolean. Grok takes both, and OpenCode takes `agents`.
- `preferences` (object, optional): which parts of the own setup of the user the runs of this harness use: `{"prefs", "local", "plugins", "hooks", "commands", "status_line"}`. Each value is `on`, `off`, or, for a variant only, `same` (follow the base). `prefs` is the main settings file, `local` the settings of this machine, `commands` the own commands, sub-agents, and rules. A preference that `list` gives as `null` (the harness does not have it) or `always` (the harness reads its own setup) takes no change: 400 `validation` with `details.field`. Skills, MCP servers, and instructions are not preferences: see the `items` actions of the `tool` tool.
- `label` (string, optional): the name that the user sees. A variant only.
- `env` (object, optional): env changes, `{KEY: {value, secret} | null}`. `null` removes the key. `{"secret": true}` with no value makes a plain value a secret. Never send the value of a secret: the action refuses it. Give the user the link in the error, so that they type the value on the harness page. Trebi sets `CLAUDE_CONFIG_DIR` and the `TREBI_*` keys, so they are refused.
- `service` (object, optional): set or change the model service of a variant of `codex`, `opencode`, `pi`, or `omp`: `{address, model, label, id, speaks}`. `address` is an `http` or `https` URL and `model` is the model of the service; both are required. `label` is the name that the user sees. `id` is the name of the service in the config of the program: the default is the id of the machine setup when `address` is the one of `machine_service`, else the variant name. `speaks` is the API of the service: `responses` or `chat` for codex, `openai-compatible` for opencode, `openai-completions`, `openai-responses`, or `anthropic-messages` for pi and omp; the default is the first of the base. `null` removes the service with its key. A variant of `claude` takes no service (422). A bad address or an empty model answers 400 `invalid`. On codex and omp, a service gives the variant a login of its own.
  The key of the service is a secret of `env`: `CODEX_SERVICE_KEY` for codex, `OPENCODE_SERVICE_KEY` for opencode, `PI_SERVICE_KEY` for pi, `OMP_SERVICE_KEY` for omp. The service sets that key; when it has no value, ask the user to type it on the harness page. Never send `key` inside `service`: the action refuses it and gives the page link.

### create
Make a variant: a new harness that runs the program of `base` with its own folder, login, and env. Use a variant to run a harness with another account, or to speak to a model service. The variant starts on. The reply is 201 with the full harness row. A name that a harness has returns 409 `exists`.
- `name` (string, required): the harness name: lowercase letters, digits, and `-`, 2 to 32 characters, starting with a letter.
- `base` (string, required): the harness to copy: `claude`, `codex`, `opencode`, `pi`, or `omp`.
- `label` (string, optional): the name that the user sees.
- `auth_mode` (string, optional): `shared` (the login of the user on this machine) or `separate` (a login of its own; then use `login_start`).
- `model` (string, optional): the default model.
- `effort` (string, optional): the default effort level.
- `env` (object, optional): as in `patch`. For another service, set `ANTHROPIC_BASE_URL` and the model keys, then ask the user to type `ANTHROPIC_AUTH_TOKEN` on the harness page. For a login token, ask the user to type `CLAUDE_CODE_OAUTH_TOKEN` there. Never send a secret value: the action refuses it and gives the page link.
- `service` (object, optional): the model service that the variant speaks to, as in `patch`. Only a variant of `codex`, `opencode`, `pi`, or `omp` takes one; another base answers 422. With no key, a codex variant whose `address` is the one of `machine_service` takes the id, the key, and the model catalog of that machine setup. The key of the service goes through `env` as a secret (see `patch`); never send `key`.

### delete
Remove a variant with its secrets, its folder, and its login. A built-in harness cannot be removed (422). When jobs, agents, the default, or the assistant use the variant and `move_to` is empty, the reply is 409 `in_use` with `details.jobs`. Ask the user which harness gets them.
- `name` (string, required): the variant name.
- `move_to` (string, optional): the harness that gets the jobs, the agents, the default, and the assistant of the removed variant.

### ensure
Make one harness ready for use.
- `name` (string, required): harness name.

### install
Install the harness program on this machine. Trebi installs its own copy when the harness has a package; else it runs the vendor install. The user's own copy of the program does not change. The reply is the full harness row. A harness that Trebi cannot install returns 422.
- `name` (string, required): harness name.
- `version` (string, optional): the version to install. Empty installs the newest version.

### update
Update the harness program now. Trebi keeps the old program, installs the new one, and checks it. A failed check goes back to the old program; read `last_update` in the reply. The reply is the full harness row. When a run uses the harness, the update starts when the run ends and the reply is 202.
- `name` (string, required): harness name.

### check_versions
Look for a new release of each harness now. The reply is the full harness row.
- `name` (string, required): harness name.

### auth
Read the authentication state of one harness.
- `name` (string, required): harness name.
- `live` (boolean, optional): probe the live credential.

### models
List the models of a harness. `source` is `cli` when the harness CLI has a list command (cursor, grok, opencode, pi). `source` is `static` for claude, codex, and copilot: trebi ships their list, and a configured default that is not in it comes first. `source` is `none` with an empty list when the harness has no list, is not installed, or answered nothing; keep the configured model free-text then. `default` is the model a run uses with no pin. A variant with a service has the model of its service first in the list, and that model is the default. Each model has `id`, `label`, `default`, and for OpenCode also `group` (the provider), `free` (no cost), and `variants` (the variant names, in order). `efforts` lists the effort levels (`null` for a free variant name, empty for none), and `effort_default` is the effort a run uses with no pin, when known.
- `name` (string, required): harness name.

### usage
Read the plan limits of each harness account. No input fields. The reply is `{"harnesses":[{"harness","plan","windows":[…]}]}`. Each window has `key` (`five_hour`, `daily`, `weekly`, `monthly`, or `custom`), `scope`, `minutes`, `used_percent` (0 to 100), `below_percent`, `resets_at`, `source` (`run`, `probe`, or `session_file`), and `observed_at`. When `below_percent` is above 0, the harness gave no exact number: the use is below that percent and `used_percent` is 0. A window past its reset time shows 0 and no `resets_at`. A harness has windows when Trebi can read its limits (see `limits_read` in `list`) or when a run reported them.

### usage_refresh
Read the plan limits now, then reply as `usage`. Trebi asks the harness program for the limits, with the login of that harness.
- `harness` (string, optional): the harness to read, a built-in harness or a variant. Empty reads each logged-in harness. An unknown name returns 404.

The gap is one minute for each harness. A named harness inside its gap returns 429. With no name, Trebi reads each harness outside its gap and returns 429 only when all are inside it. A harness that gives no numbers (`unavailable` or `unsupported` in `limits_read`) is not an error. The reply adds `refresh_errors` (harness name to text, for the reads that failed), `refresh_error` (the first text, for old clients), and `resumed` (the harnesses whose jobs the read released from a pause). A failed read still returns the stored values.

### login_start
Start one login flow. Read the progress with `login_status`; the bus topic `harness.login.updated` carries the same phase, URL, and code.
- `name` (string, required): harness name.
- `mode` (string, optional): auth mode, `shared` or `separate`. It sets where the credential lives, not the login channel.
- `provider` (string, optional): OpenCode only. The provider to log in to, from `providers`. Only providers with the `browser` method can start a login flow.

### login_token
Submit one API key for login. On a variant, the key goes to the folder of the variant, and not to the folder of its base.
- `name` (string, required): harness name.
- `token` (string, required): the key.
- `provider` (string, optional): OpenCode only, and required there. The provider of the key, from `providers`.

### providers
List the OpenCode model providers. OpenCode only, and a variant of OpenCode reads its own login. The reply is `{"providers":[{"id","label","group","note","logged_in","methods","key_url"}]}`. `group` is `opencode` (OpenCode Go and Zen) or `other`. `methods` holds `browser` and `key`.
- `name` (string, required): `opencode`, `opencode2`, or a variant of OpenCode.

### machine_service
Read the model service that the machine setup of a harness names, and whether this machine holds its key. Only codex names a service in its machine setup; another base answers 422 `precondition_failed`. The reply is `{"harness", "service"}`. `service` is `null` when the machine setup asks the vendor itself. Else it is `{id, label, address, model, speaks, key}`, and `key` is `true` when this machine holds the key. The reply never holds the key. To make a variant of codex from the machine setup, pass the same `address` and `model` to `create` with no `key`.
- `name` (string, required): a built-in harness or a variant. A variant gives the machine setup of its base.

### files
List the vendor config files of a harness. The reply is `{"files":[…]}`. Each row has `key`, `label`, `format` (`json`, `toml`, or `markdown`), `mode` (`yours`: runs use the user file; `own`: runs use Trebi's copy), `inherit` (how `yours` works: `linked`, `copied` without the hooks, or `read` by the CLI itself), `user_path`, `trebi_path`, `user_exists`, `user_modified_at`, `own_created_at`, `user_changed_since_own`, and `backup_until` (a reset copy can be restored until then). Trebi never writes the user file.
- `name` (string, required): harness name.

### file_read
Read one config file. The reply is `{"content","etag"}`.
- `name` (string, required): harness name.
- `key` (string, required): the file key from `files`.
- `side` (string, optional): `user` or `trebi`. Empty reads the file that runs use.

### file_own
Make Trebi's own copy of a file, so that runs use it and not the user file.
- `name` (string, required): harness name.
- `key` (string, required): the file key from `files`.
- `start` (string, optional): `user` (copy the user file; the default), `empty`, or `backup` (restore the last reset copy).

### file_write
Replace Trebi's copy of a file. The file must be in `own` mode (409 otherwise). A stale `etag` returns 412 with the current `content` and `etag` in the details. A JSON or TOML error returns 422 with `line` and `column`. The limit is 1 MiB.
- `name` (string, required): harness name.
- `key` (string, required): the file key from `files`.
- `content` (string, optional): the full new text. Empty clears the file.
- `etag` (string, optional): the etag from `file_read`.

### file_reset
Go back to the user file. Trebi moves its copy to a backup for 30 days. Destructive.
- `name` (string, required): harness name.
- `key` (string, required): the file key from `files`.
- `confirm` (boolean, optional): confirm the reset.

### login_code
Submit one OAuth code for login.
- `name` (string, required): harness name.
- `code` (string, required): code text.

### login_status
Read the state of the current login flow.
- `name` (string, required): harness name.

### login_cancel
Cancel the current login flow. Destructive.
- `name` (string, required): harness name.

### logout
Drop the stored credential of one harness. Destructive.
- `name` (string, required): harness name.
- `mode` (string, optional): logout mode.
- `confirm` (boolean, optional): confirm the logout.

### hooks
Read if Trebi sees the sessions of one harness that the user starts outside Trebi. The reply is `{"harness", "state"}`. `state` is `on`, `off`, `outdated` (turn it on again to update), `untrusted` (the harness asks the user to trust the hooks), or `unsupported` (the harness cannot report its sessions).
- `name` (string, required): harness name.

### set_hooks
Turn on or off the hooks that show the sessions of one harness that start outside Trebi. Trebi writes the hooks into the user login of the harness. The reply is as in `hooks`.
- `name` (string, required): harness name.
- `on` (boolean, required): `true` to show the sessions, `false` to stop.

## Related guides

`skills-secrets-config`
