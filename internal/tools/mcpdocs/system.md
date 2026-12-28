# system

System operations: health, doctor, lifecycle, cloud link, AI apps, and the bus poll.

Call shape: `{"action": "<name>", "input": {…}}`. Errors return the HTTP error envelope `{"error":{"code","message"}}` unchanged, with `isError: true`.

## Actions

### health
Read service health. No input fields.

### overview
Read the one-call operator view: version, doctor counts, harness auth, workspace
count, running and waiting runs, unread inbox, and the next due schedule. Call it
first to answer "is trebi ready?" or "what needs me?".
- `workspace` (string, optional): count only the unread inbox items of this workspace id or name; global items always match.

### doctor
Run the doctor checks and list findings. A finding can name the `harness`, the config `key`, or the `connector` it is about. No input fields.

### doctor_fix
Apply one doctor fix.
- `finding_id` (string, required): finding id from `doctor`.

### connection
Measure why a connection to this machine is slow: `{checked_at, accept_ms, loopback_ms, load, load_ratio, cores, cause, top_app}`. No input fields. A result stays for 30 s.
- `accept_ms` is the time that Trebi needs to take a connection from the network. `loopback_ms` is the same time inside this machine. `accept_ms` of 5000 means 5 s or more.
- `load_ratio` is the load for each core.
- `cause` is `firewall`, `load`, or empty when it finds no cause.
- `top_app` (`name`, `share` from 0 to 1) is the app that keeps the firewall busy. Only a Mac gives it, and only for the cause `firewall`.
- An unknown value is absent.

### logs
Read the ops log tail. No input fields.
- `max_bytes` (number, optional): cap the body at this size; default 64 KB. A cut body returns `{"content": "…", "truncated": true}`.

### version
Check for a newer trebi release. No input fields.

### drain
Stop automatic producers and reject new automatic launches with 503 `draining`. Manual launches still pass. Not destructive.

### undrain
Restore automatic producers. No input fields.

### shutdown
Stop the daemon. Destructive. In-flight runs finish first; scheduled jobs stop
firing until it starts again.
- `confirm` (boolean, required): ask the user first. Without it the call returns `validation` with `details.confirm_required`.

### restart
Restart Trebi so that a changed setting that needs a restart takes effect. Destructive. Live runs and assistant sessions stop; Trebi comes back in a few seconds. Answers 202 `{ok: true}`. A Trebi that does not run as a service answers 501 `unavailable`.
- `confirm` (boolean, required): ask the user first. Without it the call returns `validation` with `details.confirm_required`.

### speech
Read the state of speech to text on this machine: `{state, done_bytes, total_bytes, error}`. `state` is `unsupported`, `absent`, `downloading`, `ready`, or `failed`. No input fields.

### speech_install
Download the speech program and model (about 190 MB) in the background. Answers 202 with the state. A machine with no speech program answers 503 `unavailable`. No input fields.

### speech_remove
Delete the speech model. Destructive. A download in progress answers 409 `conflict`.
- `confirm` (boolean, required): ask the user first. Without it the call returns `validation` with `details.confirm_required`.

### notifications_status
Read the notification permission of the Trebi app: `status` (`not_determined`, `denied`, `allowed`, or `unknown`) and `tray` (false when the app has not reported). No input fields.

### notifications_request
Ask the Trebi app to show the macOS permission prompt. The user answers it on this machine. No input fields.

### cloud_status
Read the cloud link state: link state, account, device, plan, granted features, and socket state. An unlinked daemon answers `linked: false`; that is the answer, not an error. No input fields.

### cloud_addresses
List the hosted mail addresses of this device, one per workspace. The addresses are masked by default.
- `reveal` (boolean, optional): return the full addresses and write an audit entry.

### cloud_link
Link this daemon to a Trebi cloud account and show the plan and features on success. The account page mints the code under "Link a device"; it expires in 10 minutes. A daemon that is already linked answers `conflict`: run `cloud_unlink` first.
- `enrollment_token` (string, required): the code from the account page. Hyphens and case are ignored.
- `name` (string, optional): device name shown on the account page. Defaults to the hostname.

### cloud_link_request
Link this machine by email. The cloud mails a confirm link; the machine links itself when the user opens it. `cloud_status` then shows `pending` until the link opens. Answers `conflict` when linked.
- `email` (string, required): the address that gets the mail.
- `name` (string, optional): machine name. Defaults to the computer name.

### cloud_link_resend
Send the confirm mail again. Answers `precondition_failed` when no request is open. No input fields.

### cloud_link_cancel
Drop the open link request. No input fields.

### cloud_unlink
Unlink this daemon from the cloud service. Destructive. Remote clients lose access. This does not revoke the device in the cloud; the account page revokes.
- `confirm` (boolean, required): ask the user first. Without it the call returns `validation` with `details.confirm_required`.

### mcp_clients
List the AI apps on this machine and tell which of them have Trebi. Each row gives `client`, `label`, `present` (the app is on this machine), `added` (the app has a Trebi entry), `local` (the entry points at this Trebi), `entry` (the address of the entry), and `can_add`. The answer also gives `local_url`, the path `exe` of the Trebi binary, and `network` (whether other machines can reach this daemon). No input fields.

### mcp_add
Add Trebi to the settings of one AI app on this machine. This works only for a caller on this machine. A run, a phone, and a remote client get `forbidden` or `remote_denied`. Some apps need a restart: the answer has `restart: true`. The answer has `already: true` when the app already has Trebi.
- `client` (string, required): `claude-desktop`, `claude`, `codex`, `grok`, `opencode`, `opencode-desktop`, or `opencode2`.
- `replace` (boolean, optional): replace a Trebi entry that has another address. Without it, that case returns `conflict` with `details.entry`.

Other codes: `not_found` when the app is not on this machine, and `unavailable` when the add command of the app fails.

### mcp_remove
Take Trebi out of the settings of one AI app on this machine. It removes only the entry that Trebi made; an entry of the user stays. This works only for a caller on this machine. A run, a phone, and a remote client get `forbidden` or `remote_denied`. The reply is the status of the app, as `mcp_clients` gives it.
- `client` (string, required): `claude-desktop`, `claude`, `codex`, `grok`, `opencode`, or `opencode2`.

### hook_create
Mint one hosted webhook and return its public URL once, in full. Post events to that URL with any subpath: the first path segment becomes the event label. Handle the URL like a secret: anyone holding it can post an event.
- `workspace` (string, required): workspace id or name the hook belongs to.
- `label` (string, required): short name for the hook, shown in listings.

### hook_list
List the hosted webhooks. URLs are masked by default because the token is the URL.
- `reveal` (boolean, optional): return full URLs and write an audit entry.

### hook_delete
Revoke one hosted webhook. Destructive. Deliveries to its URL stop and its jobs stop firing.
- `id` (string, required): hook id from `hook_list`.
- `confirm` (boolean, required): ask the user first. Without it the call returns `validation` with `details.confirm_required`.

### bus_poll
Read new events from the bus, then stop. There is no follow mode: pass `next_cursor` back on the next call. The response is `{"events": […], "next_cursor": N}`.
- `topics` (string, optional): comma-separated topic filter.
- `cursor` (string or number, optional): last seen sequence number. Pass it as a string when it is large; a JSON number above 2^53 loses precision. Omit it to read from the start of the retained log.

### guides
List workflow guide topics. No input fields. Response is `{"items":[{"topic","title","description"}]}`.

### guide
Read one workflow guide body.
- `topic` (string, required): guide topic from `guides`.

## Related guides

`mcp-basics`, `observability`
