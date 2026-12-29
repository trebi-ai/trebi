# file

File operations: read and write files owned by a workspace, a job, a skill, or a template.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message"}}` unchanged, with `isError: true`.

The `owner` field selects the file plane:
- `workspace`: set `workspace` to the workspace id.
- `job`: set `name` to the job name; `workspace` is optional.
- `skill`: set `name` to the skill name. When the name is in more than one
  scope, also set `skill_scope` (`global`, `workspace`, `agent`, or `job`) and
  `skill_owner` (the workspace, agent, or job name or ID); without them a write
  returns `ambiguous`. Only skills whose provenance is `local`, `assistant`, or
  `agent` accept writes; any other provenance returns `conflict`. An agent or
  job run writes only its own skills. `SKILL.md` itself is not writable here —
  use the `skill` tool `set` action.
- `template`: set `name` to the template name. Set `scope` (`workspace`,
  `global`, `official`, or `installed`) when the name is in more than one
  source, and `workspace` to find a workspace template. An `official` or
  `installed` template is read only; a write to it returns `conflict`. A write to a file of a template
  changes the template, and every linked agent and job follows it.

Content is text by default. For a binary file, `put` takes `encoding: "base64"`,
and `get` returns `{"content": "…", "encoding": "base64"}`.

## Actions

### list
List files of one owner.
- `owner` (string, optional): `workspace` (default), `job`, `skill`, or `template`.
- `workspace` (string, required for owner `workspace`; optional for `job` and `template`): workspace id.
- `name` (string, required for owners `job`, `skill`, and `template`): job, skill, or template name.
- `skill_scope`, `skill_owner` (string, optional): pick one skill of the name for owner `skill`.
- `scope` (string, optional): pick one template of the name for owner `template`: `workspace`, `global`, `official`, or `installed` (read only).
- `prefix` (string, optional): path prefix filter.
- `recursive` (boolean, optional): add a row per folder, marked `dir: true`, so the tree shape is visible. Files are always listed at full depth.
- `children` (boolean, optional): list only the files and folders directly in the `prefix` folder (the root when empty). Folders come first, and each folder row has `items`, the count of its direct children. Use it to browse a large folder: a full-depth list can fill its pages with one big folder.
- `cursor` (string, optional): pagination cursor from a prior page.
- `limit` (number, optional): page size.

### get
Read one file, or its metadata.
- `owner` (string, optional): `workspace` (default), `job`, `skill`, or `template`.
- `workspace` (string, required for owner `workspace`; optional for `job` and `template`): workspace id.
- `name` (string, required for owners `job`, `skill`, and `template`): job, skill, or template name.
- `skill_scope`, `skill_owner` (string, optional): pick one skill of the name for owner `skill`.
- `scope` (string, optional): pick one template of the name for owner `template`: `workspace`, `global`, `official`, or `installed` (read only).
- `path` (string, required): file path relative to the owner root.
- `stat` (boolean, optional): return JSON metadata instead of content.
- `max_bytes` (number, optional): cap the body at this size; default 64 KB. A cut body returns `{"content": "…", "truncated": true}`.
- `encoding` (string, optional): a binary file comes back as `{"content": "…", "encoding": "base64"}`; text comes back as text.

### put
Write one text file.
- `owner` (string, optional): `workspace` (default), `job`, `skill`, or `template`.
- `workspace` (string, required for owner `workspace`; optional for `job` and `template`): workspace id.
- `name` (string, required for owners `job`, `skill`, and `template`): job, skill, or template name.
- `skill_scope`, `skill_owner` (string, optional): pick one skill of the name for owner `skill`.
- `scope` (string, optional): pick one template of the name for owner `template`: `workspace`, `global`, `official`, or `installed` (read only).
- `path` (string, required): file path relative to the owner root.
- `content` (string, required): full file text.
- `if_match` (string, optional): current revision; a stale value returns 412.
- `encoding` (string, optional): `text` (default) or `base64` for binary content.

### delete
Delete one file. Destructive.
- `owner` (string, optional): `workspace` (default), `job`, `skill`, or `template`.
- `workspace` (string, required for owner `workspace`; optional for `job` and `template`): workspace id.
- `name` (string, required for owners `job`, `skill`, and `template`): job, skill, or template name.
- `skill_scope`, `skill_owner` (string, optional): pick one skill of the name for owner `skill`.
- `scope` (string, optional): pick one template of the name for owner `template`: `workspace`, `global`, `official`, or `installed` (read only).
- `path` (string, required): file path relative to the owner root.
- `if_match` (string, optional): current revision; a stale value returns 412.
- `confirm` (boolean, required for a workspace file): ask the user first. Without it the call returns `validation` with `details.confirm_required`.

### mkdir
Make one empty folder, with its parent folders. The folder stays when it has no files. A path that exists returns `conflict`.
- `owner` (string, optional): `workspace` (default), `job`, `skill`, or `template`.
- `workspace` (string, required for owner `workspace`; optional for `job` and `template`): workspace id.
- `name` (string, required for owners `job`, `skill`, and `template`): job, skill, or template name.
- `skill_scope`, `skill_owner` (string, optional): pick one skill of the name for owner `skill`.
- `scope` (string, optional): pick one template of the name for owner `template`: `workspace`, `global`, `official`, or `installed` (read only).
- `path` (string, required): folder path relative to the owner root.

### move
Rename or move one file or one folder in the same owner. The daemon makes the parent folders of `to`. The reply is the new file info (`dir: true` for a folder).
- `owner` (string, optional): `workspace` (default), `job`, `skill`, or `template`.
- `workspace` (string, required for owner `workspace`; optional for `job` and `template`): workspace id.
- `name` (string, required for owners `job`, `skill`, and `template`): job, skill, or template name.
- `skill_scope`, `skill_owner` (string, optional): pick one skill of the name for owner `skill`.
- `scope` (string, optional): pick one template of the name for owner `template`: `workspace`, `global`, `official`, or `installed` (read only).
- `from` (string, required): current path relative to the owner root.
- `to` (string, required): new path relative to the owner root. A folder cannot move into itself.
- `overwrite` (boolean, optional): replace a file at `to`. Without it, a path at `to` returns `conflict`. A folder at `to` is never replaced.
- `if_match` (string, optional): current revision of a file `from`; a stale value returns 412.

### rmdir
Delete one folder and all the files in it. Destructive.
- `owner` (string, optional): `workspace` (default), `job`, `skill`, or `template`.
- `workspace` (string, required for owner `workspace`; optional for `job` and `template`): workspace id.
- `name` (string, required for owners `job`, `skill`, and `template`): job, skill, or template name.
- `skill_scope`, `skill_owner` (string, optional): pick one skill of the name for owner `skill`.
- `scope` (string, optional): pick one template of the name for owner `template`: `workspace`, `global`, `official`, or `installed` (read only).
- `path` (string, required): folder path relative to the owner root.
- `confirm` (boolean, required): ask the user first. Without it the call returns `validation` with `details.confirm_required`, and the message gives the count of files that the delete removes.

### upload
Store one file so that a message can carry it. Give `path` or `content_base64`, not both. The daemon finds the type from the bytes: a PNG, JPEG, GIF, or WebP has the `kind` `image`, and each other type has the `kind` `file`. The reply is `{id, workspace_id, name, kind, mime, size, sha256, created_at}`. Give the `id` in the `attachments` of `run` `message` or `assistant` `say`. A file above `uploads.max_bytes` (default 50 MB) returns `too_large`. An upload that no message uses goes away after 30 days.
- `workspace` (string, required): workspace id.
- `path` (string, optional): path of a file in the workspace. A path outside the workspace returns `validation`.
- `content_base64` (string, optional): the bytes of the file, base64 encoded.
- `name` (string, optional): file name for `content_base64`. Trebi keeps only the last path element.

### upload_get
Read one stored file. The reply is `{"content": "…", "encoding": "base64"}`.
- `workspace` (string, required): workspace id.
- `id` (string, required): upload id.
- `max_bytes` (number, optional): cap the body at this size; default 64 KB.

## Related guides

`files`
