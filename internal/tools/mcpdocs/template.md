# template

Template operations: manage the folders that linked agents and jobs follow.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message"}}` unchanged, with `isError: true`.

A template is a folder with `TEMPLATE.md` (front matter and instructions), `jobs/<job>/JOB.md`, `skills/`, `MEMORY.md`, and optionally `toolbed.yaml` (the tool set that linked agents get). The bundle manifest lists the tool names of that set under `tools`. An agent or a job that follows a template is linked: it reads the template at each launch, so one edit changes every linked agent. The agent keeps its own notes and its input values. Use the `agent` tool `link` to link an agent.

A template has one of four sources. `workspace` is `<workspace>/templates/<name>/`. `global` is `~/.trebi/templates/<name>/`. `official` ships with Trebi and is read only: a write returns `conflict` with `details.read_only: true`. `installed` is a template that a user imported from a file, a link, or the catalog. It is pinned to one version and read only. It lives at one level: one workspace, or all workspaces. When a name is in more than one source, the narrowest wins: workspace, then installed in the workspace, then global, then installed for all, then official. Set `scope` to pick one. Set `workspace` to find a workspace template.

The name uses lowercase letters, digits, and hyphens, up to 64 characters. The names `catalog`, `sources`, `import`, and `check-updates` are reserved. Each template has an `id` (`tpl_` and ten hex digits) and a `revision` that grows when its content changes. `hash` is the current content hash.

A change to a template that agents follow can change their next run. A removal of a job from a template makes each linked job an own copy.

## Share a template

`export` packs a template into one bundle file: a `.trebi-template` archive in the `trebi-template/1` format. The bundle holds `manifest.json` and the template files. It leaves out the ids, the `from` key, input values, agent memory, contacts, and secrets. The export stops with `validation` and `details.path` when a file holds a stored secret value. The version is the `version` input, then the `version` of `trebi-template.yaml` in the template folder, then `0.0.<revision>`.

`check` reads a bundle file or a GitHub link into a staging folder and reports what an import does. It starts nothing and installs nothing. The reply has an `id` (`chk_…`), the `manifest`, `trust`, `updates`, `needs` (the connectors that the template names, with `installed` and `in_catalog`), `conflicts` (the templates that hold the name), `results` (the check rows), and `can_import`. `trust` is `community` for a file or a link: **Trebi did not review it**. For a catalog template it is `official` or `reviewed`. The `id` stays valid for one hour. `import` installs the check. Ask the user before you import. The installed template stays read only. To change it, `copy` it into a workspace. To remove it, call `delete` with `scope` `installed` and `confirm`: the agents and jobs that follow it become own copies. An installed template also takes the `file` tool with `scope` `installed`, to read its files.

## Catalog

The public catalog lists templates that Trebi reviewed. `search` reads it: by words, by tag (`home`, `work`, `developer`, `marketing`), by publisher, and for the templates that work with the connections of a workspace (`works_with`). Featured templates come first. Each row has the `trust` of the template: `official` for the publisher `trebi`, `reviewed` for each other publisher. The reply also has `stale` (the list is from the cache because the catalog did not answer) and `offline` (Trebi has no network and shows only the official templates of this build).

Each row has `needs` (the connectors of the template, with `installed` and `in_catalog`), `works_with` (each connector has a connection), `built_in` (the version in this build, for an official template), and `installed` (the installs of the template, each with `scope`, `workspace_id`, and `version`).

An official template comes with Trebi. A catalog install of it returns `conflict` with `details.built_in: true`. Link an agent to it with the `agent` tool `link` and its name. `check` with `catalog` shows what an install does: it reads the bundle of the catalog and starts nothing. `install` checks and installs in one call. Ask the user before you install.

## Update an installed template

An installed template from a GitHub link or from the catalog can move to a new version. Trebi looks for a new commit or a new catalog version once each day. A new version adds an inbox item "Update available". Trebi never installs an update by itself. A template from a file never updates.

`check_updates` looks now. `update_preview` stages the new version and returns what changes: the instructions, the jobs (added, removed, changed text, changed report, changed schedule), the inputs, the connectors, and the skills. It also lists each agent that follows the template, with the `missing` required inputs. Show this to the user. Ask the user before you call `update`: Trebi did not review the new version.

`update` installs the staged version. It needs the `check_id` of the preview. A new job starts turned off in each linked agent. A removed job stays as an own copy. Give a value for each required input that is new, in `values`. A preview that finds no new version returns `conflict`. An old or changed check returns `not_found`: preview again. A new version that cannot install returns `validation` with `details.results`.

## Actions

### list
List templates of all sources. Each row carries `name`, `source`, `title`, `description`, `revision`, `publish_version` (the version that `export` uses), `inputs`, `jobs`, and `used_by` (the agents, jobs, and unlinked jobs that follow it). The prompts, the steps, and the instructions stay out of the rows.
- `workspace` (string, optional): workspace id; adds its workspace templates.
- `source` (string, optional): keep one source: `workspace`, `global`, or `official`.
- `q` (string, optional): words to search for in the name, the title, and the description.

### show
Read one template with its instructions, `markdown`, inputs, defaults, jobs (with `prompt` and `steps`), `hash`, `revision`, `publish_version`, and `used_by`.
- `name` (string, required): template name.
- `scope` (string, optional): `workspace`, `global`, or `official`.
- `workspace` (string, optional): workspace id.

### create
Make a template in the workspace or in the global folder. With no `content`, the daemon writes a stub from `title` and `description`.
- `scope` (string, required): `workspace` or `global`.
- `workspace` (string, optional): workspace id; required for scope `workspace`.
- `name` (string, required): template name.
- `title` (string, optional): display title.
- `description` (string, optional): one line about the template.
- `content` (string, optional): full TEMPLATE.md text.

### copy
Copy a template, also an official one, into the workspace or the global folder. The copy has a `from` key that names the source.
- `name` (string, required): template to copy.
- `scope` (string, optional): source of the template to copy.
- `workspace` (string, optional): workspace id; the copy goes there when `to` is `workspace`.
- `to` (string, required): `workspace` or `global`.
- `new_name` (string, optional): name of the copy; the default is the same name.

### export
Pack a template into a bundle and write it into a workspace folder. The call never replaces a file: an existing path returns `conflict`. The reply holds `path`, `size`, `digest`, and the `manifest` of the bundle.
- `name` (string, required): template name.
- `scope` (string, optional): `workspace`, `global`, or `official`.
- `workspace` (string, required): workspace id. It holds the file, and it finds a workspace template.
- `path` (string, required): file path inside the workspace, for example `share/sales-rep.trebi-template`.
- `version` (string, optional): semantic version, for example `1.0.0`.

### search
Search the public catalog. The reply is `{"entries": [...], "next_cursor", "stale", "offline", "generated_at"}`. Each entry has `name`, `title`, `description`, `icon`, `publisher`, `trust`, `tags`, `featured`, `connectors`, `inputs`, `jobs`, `latest`, `versions`, `needs`, `works_with`, `built_in`, and `installed`. A `works_with` filter with no `workspace` returns `validation`.
- `q` (string, optional): words; each must match the name, the title, the description, or a tag.
- `tag` (string, optional): one tag, or tags with commas; the entry must have each.
- `publisher` (string, optional): exact publisher; `trebi` keeps the official templates.
- `featured` (boolean, optional): keep the featured templates.
- `works_with` (boolean, optional): keep the templates whose connectors all have a connection in the `workspace`.
- `workspace` (string, optional): workspace id; sets the connections for `needs` and `works_with`.
- `limit` (number, optional): page size; the default is 50 and the most is 200.
- `cursor` (string, optional): `next_cursor` of the last page.

### install
Install a catalog template as a read-only, pinned template. Ask the user first. Call `check` with `catalog` before, to show the needs. An official template returns `conflict` with `details.built_in`. A name that is taken at the level returns `conflict` with `details.conflict`; set `as` to install under another name. The template follows new catalog versions only when the user approves an update.
- `name` (string, required): name of the template in the catalog.
- `version` (string, optional): version to install; the default is the latest.
- `scope` (string, required): `workspace` or `global`; the level of the install.
- `workspace` (string, optional): workspace id; required for scope `workspace`.
- `as` (string, optional): name of the install; the default is the catalog name.

### check
Check a bundle file, a GitHub link, or a catalog template before an import. Give `url`, `catalog`, or `path` with `workspace`. A bad bundle returns `validation` with `details.results`. A file that is too large returns `too_large`. A link or a catalog name that does not exist returns `not_found`. A catalog template that Trebi cannot read returns `upstream`. A check of an official template has `can_import` false and the row `built_in`.
- `url` (string, optional): GitHub link to a template folder or to a repository with one.
- `path` (string, optional): path of a `.trebi-template` file inside the workspace; use it with `workspace`.
- `catalog` (string, optional): name of a template in the catalog.
- `version` (string, optional): version of the `catalog` template; the default is the latest.
- `workspace` (string, optional): workspace id of the file `path`; with `catalog`, the workspace whose connections the check counts.

### check_get
Read a stored check again. An expired check returns `not_found`.
- `check_id` (string, required): `id` of a `check` reply.

### import
Install a template from a check or from a link. A link is checked first. A name that is taken at the level returns `conflict` with `details.conflict`; set `name` to install under another name. An expired check returns `not_found`: check again.
- `check_id` (string, optional): `id` of a `check` reply; give this or `url`.
- `url` (string, optional): GitHub link; give this or `check_id`.
- `scope` (string, required): `workspace` or `global`; the level of the install.
- `workspace` (string, optional): workspace id; required for scope `workspace`.
- `name` (string, optional): name of the install; the default is the name in the manifest.

### check_updates
Look for a new version of installed templates now. The reply is `{"updates": [...]}`, one row for each install with a new version: `name`, `workspace_id`, `from`, `to`, `commit` (a link only). A named install that cannot be reached returns the error: `not_found`, `rate_limited`, or `unavailable`.
- `name` (string, optional): template name; with no name, each install is checked.
- `workspace` (string, optional): workspace id of a workspace install; with a name and no workspace, the install for all workspaces.

### update_preview
Stage the new version and show the change. The reply has `name`, `from`, `to`, `check_id`, `changes`, `check`, and `agents` (each with `workspace_id`, `agent`, `jobs`, `unlinked_jobs`, `missing`). With no new version it returns `conflict`.
- `name` (string, required): template name.
- `workspace` (string, optional): workspace id of a workspace install; with no workspace, the install for all workspaces.

### update
Install the new version. Ask the user first. The reply is the template, with `value_errors` (each `{agent, key, message}`) for the values that Trebi could not save.
- `name` (string, required): template name.
- `workspace` (string, optional): workspace id of a workspace install.
- `check_id` (string, required): `check_id` of an `update_preview` reply.
- `values` (object, optional): input values, keyed `<workspace id>/<agent>`, each an object of input key to value.

### set
Write TEMPLATE.md and job files in one atomic call. Linked agents see one revision. A job text sets or replaces `jobs/<job>/JOB.md`. A null job removes the job and needs `confirm`. A bad file stops the whole call and nothing changes.
- `name` (string, required): template name.
- `scope` (string, optional): `workspace` or `global`.
- `workspace` (string, optional): workspace id.
- `content` (string, optional): full TEMPLATE.md text.
- `jobs` (object, optional): job name to JOB.md text, or to null to remove the job.
- `confirm` (boolean, optional): required when a job value is null. Ask the user first: the linked jobs become own copies.
- `if_match` (string, optional): `hash` from `show`; a stale value returns 412.

### patch
Change keys of the TEMPLATE.md front matter and its instructions. Give at least one field. A map such as `defaults` joins the existing map; a list such as `inputs` replaces the old list; null removes a key.
- `name` (string, required): template name.
- `scope` (string, optional): `workspace` or `global`.
- `workspace` (string, optional): workspace id.
- `title` (string, optional): display title.
- `description` (string, optional): one line about the template.
- `agent_description` (string, optional): description that a new agent gets.
- `icon` (string, optional): icon name.
- `tags` (array, optional): tags.
- `inputs` (array, optional): inputs, each `{key, label, type, required, help, default}`; `type` is `string`, `text`, `folder`, or `file`.
- `defaults` (object, optional): `harness` and `kit` defaults.
- `memory` (boolean, optional): seed a memory file in a new agent.
- `instructions` (string, optional): the body of TEMPLATE.md.
- `if_match` (string, optional): `hash` from `show`; a stale value returns 412.

### delete
Delete a template folder, or uninstall an installed template. Destructive. The agents and jobs that follow it become own copies first.
- `name` (string, required): template name.
- `scope` (string, optional): `workspace`, `global`, or `installed`.
- `workspace` (string, optional): workspace id.
- `confirm` (boolean, required): ask the user first. Without it the call returns `validation` with `details.confirm_required` and `used_by`, which names what becomes an own copy.

### job_add
Add one job to a template. The job name must be new. Give `prompt` or `steps`. In a job with steps, `prompt` holds notes for a person. A step cannot read a secret, and `{{input.key}}` works only in its texts for a person or an agent (`name`, `prompt`, `ask`, `options`, `label`, a literal input): see the guide agents, "Linked templates".
- `name` (string, required): template name.
- `scope` (string, optional): `workspace` or `global`.
- `workspace` (string, optional): workspace id.
- `job` (string, required): job name.
- `prompt` (string, optional): job prompt.
- `steps` (array, optional): the steps, each as in a JOB.md `steps` entry.
- `outputs` (object, optional): the outputs of a job with steps.
- `on_fail` (string, optional): `agent` or `alert`, for a job with steps.
- `title` (string, optional): display title.
- `description` (string, optional): one line about the job.
- `harness` (string, optional): default harness of the job.
- `suggested_triggers` (array, optional): triggers that a linked job can use, each as in a JOB.md `triggers` entry.
- `memory` (boolean, optional): true turns on memory in each new linked job. Trebi copies it one time, when it makes the linked job.
- `if_match` (string, optional): `hash` from `show`; a stale value returns 412.

### job_patch
Change the settings of one job of a template, and keep the rest of its JOB.md. Give at least one field. A map such as `harness` joins the existing map: `{"model": "opus"}` keeps the harness name. A list replaces the old list. Null removes a key. A linked job follows `harness`, `connectors`, and `skills` until it sets its own value. Trebi copies `memory` one time, when it makes a linked job, so a change does not reach the jobs that exist. A result that the loader refuses returns `validation` with `details.issues`, and nothing changes.
- `name` (string, required): template name.
- `scope` (string, optional): `workspace` or `global`.
- `workspace` (string, optional): workspace id.
- `job` (string, required): job name.
- `title` (string, optional): display title.
- `description` (string, optional): one line about the job.
- `suggested_triggers` (array, optional): triggers that a new linked job gets.
- `steps` (array, optional): the steps, each as in a JOB.md `steps` entry. The list replaces the old steps.
- `outputs` (object, optional): the outputs of a job with steps.
- `on_fail` (string, optional): `agent` or `alert`, for a job with steps.
- `harness` (object, optional): `{name, model, effort}`, or a harness name. Give a name with a model or an effort.
- `connectors` (array, optional): connectors of the job: a name, or `{name, send}`.
- `skills` (array, optional): skill names.
- `memory` (boolean, optional): true turns on memory in each new linked job.
- `prompt` (string, optional): the job prompt, the body of JOB.md.
- `if_match` (string, optional): `hash` from `show`; a stale value returns 412.

### job_set
Replace the JOB.md of one job of a template. The job is made when it is new.
- `name` (string, required): template name.
- `scope` (string, optional): `workspace` or `global`.
- `workspace` (string, optional): workspace id.
- `job` (string, required): job name.
- `content` (string, required): full JOB.md text.
- `if_match` (string, optional): `hash` from `show`; a stale value returns 412.

### job_delete
Remove one job and its folder from a template. Destructive. Linked jobs become own copies.
- `name` (string, required): template name.
- `scope` (string, optional): `workspace` or `global`.
- `workspace` (string, optional): workspace id.
- `job` (string, required): job name.
- `confirm` (boolean, required): ask the user first. Without it the call returns `validation` with `details.confirm_required`.
- `if_match` (string, optional): `hash` from `show`; a stale value returns 412.

## Related guides

`agents`
