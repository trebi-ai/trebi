---
topic: skills-secrets-config
title: Skills, secrets, harnesses, and config
description: Stored skills, secrets, config keys, and harness auth.
---

# Skills, secrets, harnesses, and config

## Skills

```bash
trebi skill list --json
trebi skill show <name> --json
trebi skill create <name> --file ./SKILL.md
trebi skill create <name> --source-git https://example.com/deploy.git
trebi skill create <name> --source-folder ./bundles/deploy
trebi skill refresh <name>
trebi skill delete <name> --force
```

A skill has one of four scopes. The folder gives the scope:

| Scope | Folder | Runs that get it |
|---|---|---|
| `global` | `~/.trebi/skills/<name>` | all runs |
| `workspace` | `<workspace>/skills/<name>` | the runs in the workspace |
| `agent` | `<workspace>/agents/<agent>/skills/<name>` | the runs of the agent and of its jobs |
| `job` | `<job folder>/skills/<name>` | the runs of the job |

A run gets the skills of its job, its agent, its workspace, and the global skills. When two skills have the same name, the narrower one wins: job, then agent, then workspace, then global. `--scope` and `--owner` pick the scope and the owner (a workspace, agent, or job name or ID). `--workspace` finds an agent or job name.

```bash
trebi skill create deploy --scope workspace --owner acme --file ./SKILL.md
trebi skill create deploy --scope agent --owner cmo --workspace acme --file ./SKILL.md
trebi skill list --scope agent --owner cmo --workspace acme --json
trebi skill list --effective-for cmo --workspace acme --json
trebi skill show deploy --scope agent --owner cmo --workspace acme
trebi skill move deploy --scope agent --owner cmo --workspace acme --to-scope workspace --to-owner acme
trebi skill approve deploy --scope job --owner cmo/report --workspace acme
```

`--effective-for` lists the skills that the runs of a job or agent get. Each row has `used`, and `overwritten_by` when a narrower skill wins. When a name is in more than one scope and you do not give `--scope`, a read gets the global skill and a write fails with `ambiguous` and the refs. `move` gives `conflict` when the target has a skill of the same name; add `--replace` or `--rename <name>`.

Who can write: a person and the assistant write all scopes (the assistant only in its own workspace). An agent run writes its own agent skills and the skills of its jobs. A job run writes only its own job skills. Any other write by a run fails with `forbidden`. To change a wider skill in a run, create a copy with the same name in your own scope; it overwrites the wider skill for your runs. In a run, `trebi skill create <name>` with no `--scope` creates the skill in the scope of the run. Add `--note` to tell the person why, for example to ask them to share it wider. The skill shows in the inbox. The agent kit key `skill_policy` controls this: `create: false` refuses all skill writes of the agent and its jobs, and `review: true` keeps a new skill pending until a person runs `trebi skill approve`.

A source bundle must hold a `SKILL.md`. The skill keeps the source, so `trebi skill refresh <name>` pulls it again; the reply reports `updated`. A skill with no source refreshes to no change.

`trebi skill list` also shows **inherited** skills discovered from the harness skill folders of this machine (`~/.claude/skills`, `~/.codex/skills`, `~/.grok/skills`, `~/.config/opencode/skills`, `~/.cursor/skills-cursor`, `~/.pi/agent/skills`) and the shared Agent Skills dir (`~/.agents/skills`). A `SKILL.md` that is a single `@path` line (Claude's pointer form) is followed to that file; the row's path is the directory that holds the real document. Those rows are read-only: edit, refresh, delete, and file writes are refused. Edit the origin folder instead. Inherited rows count as global. Managed rows are the ones in `~/.trebi/skills` and in the `skills` folders of workspaces, agents, and jobs. Trebi writes no skill into a harness folder. `trebi tool items` turns a skill on or off for runs. Skills that toolbed keeps show provenance `toolbed` and are changed with toolbed, not here. A folder named `skills` in those places holds skills only: Trebi does not read a job in it.

`--file` is **local only**; remote: pass `content`. Create the skill first, then put scripts with `trebi skill file`. `SKILL.md` writes 409 on the file command — use `trebi skill create` / the update path. File writes are denied for non-local provenance (git/registry/connector). `skill delete` is destructive — ask first.

```bash
trebi skill file list <skill> --json --limit 50
trebi skill file get <skill> helper.py
trebi skill file put <skill> helper.py --from ./helper.py
trebi skill file remove <skill> helper.py
trebi skill file put deploy run.sh --from ./run.sh --scope agent --owner cmo --workspace acme
```

`--from` is **local only**; remote: pass `content`. The file commands take the same `--scope` and `--owner`. Same If-Match rules as `trebi guide files`.

## Archive a skill

An archived skill keeps its folder, but it is in no run and not in the assistant. Archive a skill that you do not need now and do not want to delete.

```bash
trebi skill archive deploy --scope agent --owner cmo --workspace acme
trebi skill unarchive deploy --scope agent --owner cmo --workspace acme
trebi skill list --archived
trebi skill list --include-archived
```

Archive writes `archived_at` in `SKILL.md`. A wider skill of the same name takes the name in the runs of the owner. The name stays in use, so `skill create` with the same name fails with `conflict`. A connector skill cannot be archived. A refresh or an edit of `SKILL.md` keeps the archive. `job show` lists the archived skills that the job asks for in `archived_skills`.

## Secrets

```bash
trebi secret list [--query <text>] [--source <id>] [--folder <name>] [--managed] --json
trebi secret set --from-file ./api-key.txt eval_api_key
trebi secret set --source <source> --ref <item> [--folder <name>] [--field <field>] eval_api_key
trebi secret sources
trebi secret items <source> [--query <text>] [--folder <name>]
trebi secret activity
trebi secret refresh <source>
trebi secret delete [--remove-value] eval_api_key
```

A secret name binds to one source. The source is the Trebi store (`trebi`) or a connector source such as a password manager. `secret set` with a value stores it in the Trebi store. `secret set --source --ref` binds the name to an item in a connector source and stores no value. `secret sources` lists the sources and shows if each one is locked. `secret items` lists the items of a source, names only.

`secret set` takes no value on the command line. Pass `--from-file` (local only) or type the value at the hidden prompt. Values are never printed. `secret list` gives names with their source, ref, and state. It never gives a value. A secret that Trebi writes (AI app logins, the account key, phone keys, machine links, the assistant key) has `managed` set. `secret set` and `secret delete` refuse those names; change them where the owner says. `secret delete` removes the binding and keeps the stored value, unless you pass `--remove-value`. It is destructive, so ask first.

On the MCP surface `secret set` takes `value_file` for the same reason: pass the path and `trebi mcp serve` sends it to the daemon, so the value never enters your transcript. Do not read the file yourself first. Over plain HTTP, where no local bridge runs, the daemon refuses `value` and `value_file`. Ask the user to bind the name to a source, or to run `trebi secret set --from-file` on the machine.

## Agent actions on secrets

Each source has seven actions. The state of an action is `off`, `ask`, or `on`. The user always can do an action. An agent follows the state. `Give secrets to runs` is always on, and `Let agents read a value` is always off.

```bash
trebi secret actions <source> [--json]
trebi secret action <source> <list|set|update|delete|use> <on|ask|off>
trebi secret folders <source> [folder...]
trebi secret request NAME --reason "<why>" [--source <source>]
```

| Action | Default | What it lets an agent do |
|---|---|---|
| `list` | on | see the secret names |
| `set` | ask | save a new secret |
| `update` | ask | change a value |
| `delete` | off | delete a secret |
| `use` | ask | bind a name to an item of the source |

When the state is `off`, the call fails with `secret_action_off`. Do not retry. Tell the user which action is off. When the state is `ask`, `secret set` and `secret delete` print that the request is pending and exit. The run parks until the user answers in the Inbox. Do not retry and do not poll. The value waits in a private file and does not enter the requests table. Only the user can run `secret action` and `secret folders`.

A source with folders, such as a password manager, shows no item to an agent until the user picks folders with `secret folders`. An agent sees only the items in those folders.

To run one command with secrets, use `trebi secret exec [VAR=]NAME... [--reason "<why>"] [--wait 10m] -- CMD ARGS...`. The daemon gives the values to the command as env variables. The command can be any program: `trebi secret exec GH_TOKEN -- gh pr list`. `VAR=NAME` sets another variable name. The command prints no value of its own, and `secret exec` prints none. A name that the job of the run declares always passes. Any other name follows the `use` action of its source: `on` passes, `off` fails with `secret_action_off`, and `ask` opens a request in the Inbox. For an `ask`, `secret exec` prints that it waits for the user. The user can allow it once or for the whole run. When the user does not answer in the `--wait` time, `secret exec` exits with code 75. Then do not try again at once. Run the same command later. When the user declines, do not try again: tell the user what you need. Only the CLI gets values, and only on this machine. A tool call or a remote client never gets a value.

To get a value from a person, run `secret request NAME --reason "<why>"`. The person types the value in the Inbox. The agent never sees it. A plan without requests gets a message that links to Settings.

Rules for an agent:

- Never put a secret value in a tool argument, in chat, or in a command line.
- To use a secret in one command, run `trebi secret exec NAME -- CMD`. Never run `printenv`, `env`, or `echo $VAR` to see a value, and never use `set -x`.
- For a value from an API or a program, pipe it: `... | jq -r .token | trebi secret set NAME --from-file -`.
- For a value from the environment, run `printenv VAR | trebi secret set NAME --from-file -`. Never run `env`, `printenv` alone, or `set -x`, and never use debug flags.
- Remove keys from headers and URLs before you show an error.
- After a leak, tell the user, ask the user to rotate the key, and then update the secret.

Reference a stored secret from a job with `secret:<name>` as the env value. The daemon reads the value once when the run starts, from the source of the name. A locked source makes the run wait until the user unlocks it. A name with no `secret:` prefix is a plain value. Never put the secret value in the prompt, JOB.md, or a command line.

```markdown
---
harness: codex
env:
  EVAL_API_KEY: secret:eval_api_key
---

Print the names of environment variables that start with EVAL_, never their values.
```

## Harnesses

A harness is the agent tool that runs the session (claude, codex, …).

```bash
trebi harness list --json
trebi harness enable <name> [--mode shared|separate]
trebi harness disable <name>
trebi harness set <name> --model <model> --effort <level>
trebi harness set <name> --power-model <model>  # the model of a chat with Power on; off = none, "" = the default
trebi harness set <name> --pause-at 95     # auto pause near the usage limit; off turns it off
trebi harness set <name> --backup <other>  # run the jobs on <other> near the limit; "" clears
trebi harness providers opencode
trebi harness ensure <name>
trebi harness auth status <name> --json
trebi harness auth status <name> --live --json
```

Each harness is off until you turn it on. A job on a harness that is off does not run, and `job validate` says so. You cannot turn off the default harness for new jobs.

```bash
trebi harness auth login <name>
trebi harness auth login <name> --token-stdin
trebi harness auth login opencode --token-stdin --provider anthropic
trebi harness auth login <name> --attach
trebi harness auth logout <name> --yes
trebi harness auth mode <name> shared
trebi harness auth mode <name> separate
trebi harness auth cancel <name>
```

`harness auth login --attach` is **local only** (TUI over WebSocket); remote: `login_start` / `login_token` / `login_code`. `--token-stdin` is **local only**; remote: pass `token`. Cursor has no device flow — use `--token-stdin` or log in on the daemon machine.

Login runs on the daemon. The CLI prints the verification URL + user code; complete OAuth in any browser and paste the code back. On macOS, claude credentials live in the Keychain; `trebi harness auth login claude` runs `setup-token` in both shared and separate mode.

### Variants

A variant is a harness that you make. Its base is `claude`, `codex`, `opencode`, `pi`, or `omp`. It runs the program of its base with its own name, folder, login, and env. Use it for another account or a model service. A job picks a variant with `harness: <name>`, like any harness.

```bash
trebi harness add claude-zai --base claude --label "Claude Z.ai" --model glm-5
trebi harness env set claude-zai ANTHROPIC_BASE_URL https://api.z.ai/api/anthropic
trebi harness env set claude-zai ANTHROPIC_AUTH_TOKEN --secret < token.txt
trebi harness env rm claude-zai ANTHROPIC_MODEL
trebi harness add codex-zai --base codex --service-address https://api.z.ai/api/v1 --service-model glm-5.4 --service-key-stdin < key.txt
trebi harness machine-service codex --json
trebi harness rm claude-zai --move-to claude
```

- `harness list --json` gives `base`, `sign_in`, and `service`. `sign_in` is `existing`, `own`, `token` (Claude Code only), `service`, or `key` (codex and pi).
- A variant of `codex`, `opencode`, `pi`, or `omp` speaks to a model service: give `--service-address` and `--service-model`, and `--service-key-stdin` for its key. The key is the secret `harness.<name>.<KEY>` (`CODEX_SERVICE_KEY`, `OPENCODE_SERVICE_KEY`, `PI_SERVICE_KEY`, `OMP_SERVICE_KEY`). Claude Code takes no service: set `ANTHROPIC_BASE_URL` in the env of its variant.
- `harness machine-service <name>` gives the service that the machine setup of codex names; only codex has one. With a shared login, the base codex speaks to it. A codex variant with the same address takes its key when you give none.
- `env set --secret` reads the value from stdin when you give no value. The secret goes to the secret store, and `harness list --json` never shows it. `env set` refuses `TREBI_*` and the keys that Trebi sets for the base, for example `CODEX_HOME`.
- `--mode separate` gives the variant a login of its own; a service on codex or omp does that too. Then log it in with `harness auth login <name>`.
- `harness rm` refuses a variant that jobs, the default, or the assistant use. Give `--move-to <harness>` to move them first.
- The assistant never takes a secret value in chat, also not the key of a service. Ask the user to type it on the harness page.

## Config

```bash
trebi config show --json
trebi config show --yaml
trebi config show --tree
trebi config show --key tools.grok --json
trebi config show --key defaults.command --json
trebi config set daemon.log_level debug
trebi config set api.host 0.0.0.0
trebi config set api.port 7433
trebi config set api.tls.insecure true
trebi config set api.tls.cert /path/cert.pem
trebi config set api.tls.key /path/key.pem
trebi config set assistant.native.model claude-sonnet-4-5
trebi config set assistant.native.api_format anthropic
trebi config set assistant.native.api_key_env ANTHROPIC_API_KEY
trebi config unset assistant.api_key
```

`show` lists every known key, not only the ones written to config.yaml. When the daemon is up, `show` reports the server config. Bare `trebi config` prints the help menu.

```bash
trebi config path
trebi config validate
trebi config bridge status --json
trebi config bridge set claude credentials inherit
```

`config path`, `config validate`, and `config bridge` are **local only**; remote: `config.show` / `config.set`. `config validate` works with the daemon down.

Schema, YAML view, and draft checks go through the daemon:

```bash
trebi config schema --json
trebi config schema --key notify.route --json
trebi config yaml
trebi config validate --set notify.usage_warn_at=90 --unset defaults.workspace --json
trebi config validate --file ./draft.yaml
```

`schema` gives each key its `type` (`string|int|bool|duration|list|map|json`), `enum`, `default`, `secret`, and `restart`. A `restart` key takes effect after the daemon restarts. `yaml` masks secret values as `***`; a `set` with `***` keeps the stored value. `validate` with a draft applies the change to a copy and writes nothing. It answers `{ok, errors: [{key, message}]}`. A JSON value such as `notify.route` goes as JSON text: `--set 'notify.route=[{"via":"email","to":"admins"}]'`.
