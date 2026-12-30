# trebi cloudlink contract, version 1

This document is the published contract between `trebid` and the hosted workers. The fixtures in this directory define the exact wire shapes. Hosted mail reuses `ingress-message.v1.json` and `send-request.v1.json` from the email contract unchanged. Every shape carries a `v` field. A change to a shape is a coordinated release: update this repository first, then re-vendor in `trebi-cloud`.

## Transport

The daemon dials out. There is no inbound port on the machine. Sockets carry push. Request and response go over signed HTTP.

The device public key is the hosted credential. The daemon mints a keypair at link time and sends the raw Ed25519 public key, standard base64, 32 bytes. The private key stays on the machine.

Signed calls send four headers:

| Header | Value |
|---|---|
| `X-Trebi-Device` | device id |
| `X-Trebi-Timestamp` | unix milliseconds, decimal |
| `X-Trebi-Nonce` | unique string, no CR, LF, or NUL |
| `X-Trebi-Signature` | standard base64 of the Ed25519 signature |

The signed payload is `timestamp` + LF + `nonce` + LF + `METHOD` + LF + `pathname`. `METHOD` is uppercase. `pathname` has no query and no host. The worker rejects a timestamp outside five minutes, a reused nonce, and a signature that does not verify. A failed check is 401 with an empty body. `hello` carries no second signature. The upgrade request carries the signature.

## Addresses

The worker serves the same routes on each of its addresses: the main host (`staging-api.trebi.ai`, later `api.trebi.ai`) and its `workers.dev` address (`trebi-cloud-api-staging.ocral.workers.dev`, later `trebi-cloud-api.ocral.workers.dev`). Only the MCP host has its own routes. The signed payload has no host, so the worker accepts the same signed request on each address. `workers_dev` must stay on in `wrangler.jsonc`.

A network can block the Cloudflare IPs of `trebi.ai` and leave the `workers.dev` address open. The daemon reads its addresses from `cloud.api_url` and `cloud.fallback_urls`. It moves to the next address only when the connection does not open: a dial error, a DNS error, or a TLS handshake error. The connect timeout is 8 seconds. An HTTP answer of any status never moves the address. A timeout after the request was sent never moves the address, because `POST /v1/send` is not idempotent. The daemon signs each try again with a new nonce. It keeps the backup address and sends `GET /health` to the main address each 10 minutes. When the main address answers, the daemon moves back. The socket moves back at its next dial. The pairing link always names the main host. `internal/relay/testdata/contract/CONTRACT.md`, "Backup address", has the phone side.

## Socket frames, daemon to cloud

| Type | Fixture | Fields |
|---|---|---|
| `hello` | `hello.v1.json` | `v`, `type`, `caps` |
| `heartbeat` | `heartbeat.v1.json` | `v`, `type`, `capabilities` |
| `alert` | `alert.v1.json`, `alert-request.v1.json`, `alert-clients.v1.json`, `alert-silent.v1.json`, `alert-actions.v1.json`, `alert-question-chat.v1.json`, `alert-answer.v1.json` | `v`, `type`, `cursor`, `kind`, `title`, `subtitle`, `summary`, `message_id`, `conversation_id`, `clients`, `silent`, `actions`, `approval_id`, `mail`, `badge` |
| `alert_withdraw` | `alert-withdraw.v1.json` | `v`, `type`, `cursor`, `clients`, `path`, `badge` |
| `ack` | `ack.v1.json` | `v`, `type`, `id` |
| `relay_frame` | `relay-frame.v1.json` | `v`, `type`, `sid`, `bytes` |
| `relay_close` | `relay-close.v1.json` | `v`, `type`, `sid`, `reason` |
| `mcp_response` | `mcp-response.v1.json` | `v`, `type`, `id`, `status`, `headers`, `body` |
| `login_result` | `login-result.v1.json` | `v`, `type`, `id`, `status`, `title`, `message` |
| `share_result` | `share-result.v1.json` | `v`, `type`, `id`, `status`, `result`, `error` |

`heartbeat.capabilities` is optional. The daemon sends it on the first heartbeat of a socket and again only when the summary changes. It has `os`, `arch`, `version`, `time_zone`, `harnesses`, and `connectors`. `time_zone` is optional. It is the IANA name of the time zone of the machine, for example `America/Sao_Paulo`. The cloud uses it for the times in alert mail. When it is absent or not valid, the cloud uses UTC. Each harness or connector item has `name`, `state`, and an optional `version`; a connector item also has `type`. A state is `ready`, `missing`, `not_installed`, `off`, `logged_out`, `error`, or `unknown`. The summary has names and states only, never a secret. The cloud keeps the last summary for the roster (see "Machines"). It drops unknown fields, items with a bad name or state, and each value that looks like a secret. It drops a summary of more than 16 KiB.

`hello.caps` is optional. An absent or empty list means no remote MCP and no phone access. The cap `mcp` turns on remote MCP. The cap `mobile` turns on phone access. The cap `shares` turns on live calls of hosted shares. `alert.summary` is notification text, not a run log. `alert.kind` is `approval`, `request` (`alert-request.v1.json`), or `answer` (`alert-answer.v1.json`). The cloud sends a push for each kind. An `answer` tells that an agent finished its turn in a chat. It has a `title` and a `conversation_id`, and no `message_id`. `message_id` is the inbox item id. The daemon stores the item before it sends the frame. A `request` with no inbox item has a `conversation_id` and no `message_id`. `title` and `subtitle` are optional: they are the two first lines of the push, and `summary` is its text. When `title` is absent, the cloud writes the title. A push of an `answer` shows only `title` and `subtitle`. `conversation_id` is optional (`alert-question-chat.v1.json`): it is the chat of the alert. The push opens `/chat/<conversation_id>` in the app when it is present, else `/inbox/<message_id>`. A newer push with the same path replaces the older one. `mail` is optional: `false` tells the cloud to send no mail for the alert, because the daemon sends it. The cloud never sends a mail for an `answer`. `clients` is optional (`alert-clients.v1.json`): when it is present, the cloud pushes only to the phones with these client ids, the people of the item. An absent list reaches each phone of the machine. A daemon that names people sends `clients` on each alert frame, also with one id. `silent` is optional (`alert-silent.v1.json`): `true` sends a push with no sound. The daemon sets it for an alert that must not disturb the person, for example in the quiet hours. `actions` is optional (`alert-actions.v1.json`): `approve` and `deny` are the buttons of the push. The daemon sets it only when those two answer the item. The cloud adds the buttons only to a frame with `clients`, so no other phone gets them. `approval_id` is optional: it is the run approval that the buttons answer. It is absent for a request. `badge` is optional: it is the number of open items of the person. The cloud never gets the answer: the app sends it to the daemon (see "Relay"). `alert_withdraw` removes a push that the person does not need any more (`alert-withdraw.v1.json`). `clients` and `path` name the push, and `badge` is the new number of open items. The cloud sends it with no text and no sound, and never sends a mail for it. A cloud that does not know the frame ignores it. `ack.id` is the ingress id. See "Relay" for `relay_frame` and `relay_close`.

## Socket frames, cloud to daemon

| Type | Fixture | Fields |
|---|---|---|
| `hello_ok` | `hello-ok.v1.json` | `v`, `type`, `plan`, `features`, `heartbeat_interval`, `mcp_url` |
| `ingress` | `ingress.v1.json` | `v`, `type`, `id`, `kind`, `payload` |
| `relay_open` | `relay-open.v1.json` | `v`, `type`, `sid`, `client_id` |
| `relay_frame` | `relay-frame.v1.json` | `v`, `type`, `sid`, `bytes` |
| `relay_close` | `relay-close.v1.json` | `v`, `type`, `sid`, `reason` |
| `client_revoked` | `client-revoked.v1.json` | `v`, `type`, `client_id` |
| `workspace_taken` | `workspace-taken.v1.json` | `v`, `type`, `workspace_id`, `device_id` |
| `entitlement` | `entitlement.v1.json` | `v`, `type`, `plan`, `features` |
| `mcp_request` | `mcp-request.v1.json` | `v`, `type`, `id`, `client`, `scope`, `headers`, `body` |
| `login_return` | `login-return.v1.json` | `v`, `type`, `id`, `state`, `code`, `iss`, `error`, `error_description` |
| `share_call` | `share-call.v1.json` | `v`, `type`, `id`, `share_id`, `artifact_id`, `version`, `call` |

`hello_ok.features` is a cache hint. The worker checks the plan again before every granted action. Kind `email` carries `ingress-message.v1.json`. Kind `webhook` carries `webhook-ingress.v1.json`. An approval reply is an `ingress` frame of kind `email`. There is no decision frame.

An unknown `type` is ignored and counted. The cloud does not execute a job.

## Relay

The relay carries the traffic between a paired phone and the daemon. The phone and the daemon encrypt it end to end with `trebi-relay/1` (the daemon repository, `internal/relay/testdata/contract/CONTRACT.md`). The cloud sees only ciphertext. It routes frames by `sid` and never decodes, logs, or stores `bytes`.

- `sid` is a routing id that the cloud mints for each phone socket (26 chars, ULID). It is not a secret.
- `client_id` is the cloud id of the phone. The daemon matches it with the `client_id` in the encrypted handshake.
- The cloud sends `relay_open` when a phone socket opens, and `relay_close` with reason `client_gone` when it closes.
- `relay_frame.bytes` is the standard base64 of one Noise message, at most 65,536 chars. The cloud forwards a phone message to the daemon as `relay_frame{sid}` and a daemon `relay_frame{sid}` to that phone socket only. A frame with an unknown `sid` is dropped and counted.
- The daemon sends `relay_close` to end one phone socket. The reasons are `refused` (the handshake failed), `limit`, `revoked`, and `daemon_off`. The cloud closes the phone socket with `4409` for `refused` and `1000` for all other reasons.
- `client_revoked` tells the daemon that a phone was removed in the cloud. The daemon deletes that phone.
- The cloud sends `relay_open` only when the last `hello` had the cap `mobile`.

### Phone socket

The phone opens `GET /v1/relay` with `Authorization: Bearer trc_…`. Each WebSocket text message is the standard base64 of one Noise message. Binary messages are dropped.

| Upgrade error | Code | Cause |
|---|---|---|
| `401` | `bad_token` | No token, or the token is not known |
| `403` | `remote_access_required` | The plan has no `remote_access` |
| `410` | `client_revoked` | The phone was removed |
| `503` | `mobile_off` | The daemon socket has no cap `mobile` |
| `429` | `too_many_sessions` | More than 8 phone sockets for one machine |

| Close code | Meaning |
|---|---|
| `4404` | `daemon_offline`: no daemon socket, or it closed |
| `4409` | `refused`: the daemon refused the handshake |
| `4410` | `revoked`: the phone was removed |
| `4403` | `plan_changed`: the plan lost `remote_access` |

### Phone API

`phone-api.v1.json` holds the HTTP shapes between the phone and the cloud.

| Method | Route | Auth | Body | Reply |
|---|---|---|---|---|
| `POST` | `/v1/clients/claims` | device signature | `claim-mint-request.v1.json` | `claim-mint-response.v1.json` |
| `POST` | `/v1/clients` | claim in the body | `enroll_request` | `201 enroll_response` |
| `POST` | `/v1/clients/peers` | device signature, and the claim in the body | `peer_enroll_request` | `201 enroll_response` |
| `DELETE` | `/v1/clients/{id}` | device signature or session | | `204` |
| `PUT` | `/v1/clients/me/push-token` | phone token | `push_token_request` | `204` |
| `DELETE` | `/v1/clients/me` | phone token | | `204` |

- A claim is good for `uses` enrollments (1 to 10) and for `ttl_seconds` (60 to 2,592,000). The cloud stores only its SHA-256.
- A phone token is `trc_` plus 32 random bytes in base64url. The cloud stores only its SHA-256.
- `platform` is `ios` or `android`. `provider` is `apns` or `fcm`. `environment` is `sandbox` or `production`.
- An error is `error_response`. The codes are `bad_claim`, `bad_token`, `rate_limited`, `remote_access_required`, `client_revoked`, and `validation`.

### Machine clients

Another machine of the same account can pair with a machine as a client, as a phone does. This is the peer link: the local UI of one machine reaches the other machines of the account through it.

- The other machine (the source) reads the pairing link that the target machine made, and sends `POST /v1/clients/peers` with its device signature. The cloud accepts the claim only when the claim belongs to another machine of the same account. Both machines must not be removed.
- The cloud stores the client with platform `machine` and the id of the source machine. The reply and the token are the same as for a phone. The source opens `GET /v1/relay` with that token, and the relay works as for a phone.
- `name` is the name of the source machine, 1 to 80 characters.
- When the source machine leaves the account (`DELETE /v1/devices/me`) or the account page removes it, the cloud removes its machine clients too. The target then gets `client_revoked` for each one.
- A machine client has no push token. `PUT /v1/clients/me/push-token` answers 400 `validation`.

## Machines

A device is one machine. The cloud keeps the roster of the machines of an account and a small index of the workspaces of each machine. It never holds the content of a workspace.

| Method | Route | Auth | Body | Reply |
|---|---|---|---|---|
| `GET` | `/v1/machines` | device signature or session | | `machines-response.v1.json` |
| `PUT` | `/v1/workspaces` | device signature | `workspace-index-request.v1.json` | `204` |
| `POST` | `/v1/workspaces/{id}/move` | device signature | `workspace-move-request.v1.json` | `workspace-move-response.v1.json` |

- `machines` has each machine of the account that is not removed, the caller too, in name order. `limit` is the number of machines that the plan allows.
- `online` is true when the last heartbeat is inside the heartbeat window. `last_seen` is the time of the last heartbeat (RFC3339), or null.
- `role` is `owner` for a machine of the account. A Team machine that is shared with the account has the role of the member on it: `admin`, `operator`, or `viewer`.
- `capabilities` is the last summary that the machine sent on the heartbeat, with the shape of `heartbeat.capabilities`, or null.
- `workspaces` is the last index that the machine sent.
- `PUT /v1/workspaces` replaces the index of the signing machine. It has at most 200 items with different ids. `id` is 1 to 64 characters of `A-Z`, `a-z`, `0-9`, `_`, `.`, and `-`. `name` is 1 to 120 characters with no control characters. `handle` is the mail handle of the workspace, or empty. The daemon sends the index on link and when a workspace changes. It reads the roster on link and at a slow interval.
- `POST /v1/workspaces/{id}/move` moves a workspace from the signing machine to the machine `device_id` of the same account. In one batch, the cloud moves the index row of the workspace, its mail address, and each hosted webhook in `hooks` that the signing machine owns. When the signing machine has an index row or an address for the workspace, the row on the target machine is replaced. The reply has the count of rows that moved per table. A retry after a good move answers 200 with zero counts.
- The move answers 400 `validation` when `device_id` is the signing machine or a hook id is not valid. It answers 404 `not_found` when `device_id` is unknown, removed, or in another account. It answers 409 `not_owner` (`workspace-move-error.v1.json`) when a third machine of the account holds the workspace.
- `POST /v1/devices` answers 403 `machine_limit` (`machine-limit-error.v1.json`) when the account has as many machines as its plan allows. The enrollment code is then used up. The daemon shows the message.

## Take a workspace

A new machine can take a workspace from a machine that is broken, removed, or offline. The cloud keeps one owner for each workspace that moved or was taken. The mail addresses and the hosted webhooks follow the owner.

| Method | Route | Auth | Body | Reply |
|---|---|---|---|---|
| `POST` | `/v1/workspaces/{id}/take` | device signature | `workspace-take-request.v1.json` | `workspace-take-response.v1.json` |
| `GET` | `/v1/workspaces/taken` | device signature | | `workspaces-taken-response.v1.json` |

- Both routes need a linked machine only. They work also after the plan ends.
- `hooks` has at most 500 ids of hosted webhooks of the account. The cloud moves only these hooks. A larger workspace sends the request again with the next ids.
- In one batch, the signing machine becomes the owner, the index rows of the other machines go away, and the addresses and the listed hooks move to the signing machine. When another machine has an address, it replaces the address of the signing machine.
- A hook that stopped because its machine was removed works again. A hook that the user revoked stays revoked.
- After the batch, the cloud sends the messages that wait for the old machine to the signing machine. A message that does not fit in the buffer of the signing machine stays where it is. The same request again moves the rest.
- `from` lists the machines that held the workspace. `addresses`, `hooks`, and `messages` are the counts of what moved. The same request again answers 200 with zero counts.
- The answer is 404 `not_found` when no backup, index row, address, or owner of the account names the workspace. It is 400 `validation` when an id or the body is not valid.
- `GET /v1/workspaces/taken` lists each workspace of the account that another machine owns. A machine reads it on link, so that it can stop its own copy of each listed workspace.
- `workspace_taken` tells the old machine at once, when its socket is open. `device_id` is the new owner.
- `POST /v1/workspaces/{id}/move` also makes the target machine the owner. It answers 409 `not_owner` when a third machine is the owner.
- When another machine is the owner, `PUT /v1/workspaces` leaves the workspace out with no error, and `POST /v1/addresses` answers 409 `not_owner`.
- A machine that leaves the account is no longer an owner.

## Backups

A backup is locked on the machine with a key that only the user has. The cloud stores locked packs for the account and a list of the backups that use them. It cannot read a pack, a name, or a file list. Each machine of the account can read each backup.

The signature does not cover a query or a body. So no route has a query, and the id of a pack is in the path. The id is the SHA-256 of the pack bytes, 64 lowercase hex characters.

Grant `backup` means that the plan has the feature `backup`. Grant `account` means any linked machine, also after the plan ends.

| Method | Route | Grant | Body | Reply |
|---|---|---|---|---|
| `POST` | `/v1/backup/packs/check` | `backup` | `backup-check-request.v1.json` | `backup-check-response.v1.json` |
| `PUT` | `/v1/backup/packs/{id}` | `backup` | the pack bytes | `204` |
| `GET` | `/v1/backup/packs/{id}` | `account` | | the pack bytes |
| `GET` | `/v1/backup/pack-list/{after}` | `account` | | `backup-pack-list-response.v1.json` |
| `PUT` | `/v1/backup/key-check` | `backup` | `{"key_check"}` | `204` |
| `POST` | `/v1/backup/snapshots` | `backup` | `backup-commit-request.v1.json` | `201 {"id"}`, or `200 {"id"}` for the same id again |
| `GET` | `/v1/backup/sets` | `account` | | `backup-sets-response.v1.json` |
| `GET` | `/v1/backup/sets/{set}/snapshots` | `account` | | `backup-snapshots-response.v1.json` |
| `DELETE` | `/v1/backup/sets/{set}` | `account` | | `204` |
| `DELETE` | `/v1/backup` | `account` | `{"confirm":"delete all backups"}` | `204` |

- `packs/check` takes at most 1,000 ids and answers the ids that the cloud does not hold. It marks the other packs as used now, so the clean up keeps them for 48 hours.
- `PUT /v1/backup/packs/{id}` needs a `content-length` of 1 byte to 16 MiB. It answers 204 also when the pack exists.
- `pack-list/{after}` gives 1,000 packs for each page, in id order. `after` is `start` or the last id of the page before. `next` is the value for the next page, or empty.
- `key_check` is 32 lowercase hex characters. It proves which key locked the backups and does not give the key. The first value of an account stays until all backups are deleted. A machine sends it before its first commit.
- A machine sends the packs first and the commit last. A commit with a missing pack changes nothing.
- `id` of a commit has 1 to 64 characters of `A-Z`, `a-z`, `0-9`, `_`, `.`, and `-`. It is unique in the account.
- `kind` is `workspace` or `machine`. The set of a workspace is the workspace id. The set of a machine is `machine-<device_id>` of the signing machine.
- `day` is the local date of the machine. `taken_at` is RFC3339. The cloud keeps it in UTC with whole seconds.
- `root` is the place of the root piece. `root.pack` must be in `packs`. `packs` has 1 to 5,000 ids with no repeats, and it names each pack that the backup needs.
- `label` is locked with the key. It is standard base64 of at most 1 KiB.
- `sets` has each set of the account with its newest backup in `latest`. Each item of `snapshots` has the same fields as `latest`, newest first. An unknown set has no items. `device_last_seen` can be null. `usage.bytes` counts each pack that the cloud holds.
- A delete removes the backups at once. The clean up removes their packs later, so `usage` goes down later. `DELETE /v1/backup` also removes the key check.

One time each day, the cloud keeps a backup when one line is true, and deletes the others:

- It is younger than 48 hours.
- It is the newest of its set and `day`, and `day` is in the last 30 days.
- It is the newest of its set and month, and the month is in the last 12.
- It is the newest of its set.

Then the cloud deletes each pack that no backup uses and that no check, upload, or commit named in the last 48 hours.

An error is `{"error":{"code","message"}}`. Some codes have more fields.

| Code | Status | More fields | When |
|---|---|---|---|
| `backup_required` | 403 | | The plan has no backup |
| `missing_packs` | 409 | `missing` | A commit names a pack that the cloud does not hold (`backup-missing-error.v1.json`) |
| `key_mismatch` | 409 | | Another key made the backups of the account, or a commit comes before the key check |
| `not_owner` | 409 | | Another machine owns the workspace |
| `quota_exceeded` | 413 | `used`, `quota` | The pack does not fit |
| `too_large` | 413 | | The pack is above 16 MiB |
| `pack_mismatch` | 422 | | The bytes do not give the id |
| `validation` | 400 | | The request is not valid |
| `not_found` | 404 | | The cloud does not hold the pack |

## Link by email

A machine links itself to an account with an email address. The user needs no website step and no enrollment code. The daemon mints the device keypair, asks the cloud to mail a confirm link, and polls until the user opens the link.

| Method | Route | Auth | Body | Reply |
|---|---|---|---|---|
| `POST` | `/v1/devices/requests` | none (unsigned) | `link-request.v1.json` | `202 link-request-created.v1.json` |
| `GET` | `/v1/devices/requests/{id}` | header `x-request-secret` | | `link-status-pending.v1.json`, `link-status-approved.v1.json`, `link-status-expired.v1.json`, or `link-status-limit.v1.json` |
| `POST` | `/v1/devices/requests/{id}/resend` | header `x-request-secret` | | `204` |

- `POST /v1/devices/requests` is unsigned, as `POST /v1/devices` is, because the machine has no device id yet. `public_key` is the raw Ed25519 public key as for `POST /v1/devices`. The private key stays on the machine. `email` is the address that gets the confirm mail. `name` is the machine name, 1 to 80 characters. A bad field answers 400 `validation`. The cloud limits the requests for each email and for each client address, and answers 429 with `retry_after_ms` and `Retry-After-Ms`. The daemon maps a 429 to `RetryAfterError` and does not retry.
- The reply has `request_id`, `poll_secret`, `poll_after_ms`, and `expires_at` (RFC3339). The daemon keeps `poll_secret` on the machine and sends it in the header `x-request-secret` on each later call. The cloud stores only its hash.
- A request lives for 30 minutes from the time of the request. After `expires_at` the status is `expired`.
- The cloud mails a link to the address. The user opens the link in a browser and confirms. The cloud then finds or makes the account, adds the device with the public key, and sets the status `approved` with the `device_id`. The daemon never gets a session cookie.
- `GET /v1/devices/requests/{id}` answers the status. The daemon polls it each `poll_after_ms`. The status values are `pending`, `approved`, `expired`, and `machine_limit`. `machine_limit` has a `message` (as `machine-limit-error.v1.json`): the account has as many machines as its plan allows. `approved` has `device_id`. After `approved`, the daemon is a normal device: it signs the calls, as in "Transport".
- `POST /v1/devices/requests/{id}/resend` sends the mail again with a new confirm token. The old token stops working. It has the same limits as the request. It does not extend `expires_at`.
- An unknown `id` and a wrong secret both answer 404 `not_found`. The cloud gives no hint that tells which one is wrong.

## Remote MCP

The cloud forwards one MCP HTTP POST from a remote client (Claude, ChatGPT) as one `mcp_request`. The daemon answers with exactly one `mcp_response` with the same `id`. A response with an unknown `id` is dropped and counted. The cloud sends `mcp_request` only when the last `hello` had the cap `mcp`.

- `headers` keys are lowercase. The cloud sends only these keys: `content-type`, `accept`, `mcp-protocol-version`, `mcp-method`, `mcp-name`, `mcp-session-id`. The daemon ignores all other keys.
- `body` is the raw HTTP body as a UTF-8 string, at most 4 MiB in each direction.
- `client` is the OAuth client id. `scope` is the granted scope list: `mcp:read`, and `mcp:write` for full control.
- `hello_ok.mcp_url` is the URL that the user gives to the client. The daemon shows it and does not build it.
- The cloud does not store or log `body`. It reads only the JSON-RPC `id` and `method`.
- An error that the daemon or the cloud builds is HTTP 200 with a JSON-RPC error that carries the request `id`. A notification gets 202 with no body. The codes are `-32001` machine offline, `-32002` remote MCP off, `-32003` timeout, and `-32004` busy.

## Login return

The daemon is the OAuth client of an online MCP server. When the daemon cannot use a return page on this computer, the redirect URI is `https://api.trebi.ai/login/done`. The cloud sends one `login_return` for each hit on that page. The daemon answers with exactly one `login_result` with the same `id`.

- `state` is `<device id>.<random>`. The cloud reads the device id before the first dot and sends the frame only to that device. A state with an unknown device gets the "unknown login" page and no frame.
- `code`, `iss`, `error`, and `error_description` are the query values of the return. Each is optional. The cloud does not store or log `code`.
- `login_result.status` is `done`, `failed`, or `gone`. `done` carries the connection `title`. `failed` carries a `message` for the person. `gone` means that no open login has the state.
- The cloud waits 15 seconds for `login_result`. When the device is offline or does not answer, the page tells the person to paste the page address into Trebi. The cloud sends `login_return` only to a device with remote access.
- The OAuth client id of the daemon is the CIMD document `https://api.trebi.ai/oauth/client.json`. The cloud serves it as a static file.

## Webhook ingress

`webhook-ingress.v1.json` holds `v`, `id`, `hook_id`, `method`, `path`, `query`, `content_type`, `headers`, `body`, `received_at`, and `handshake`. `id` is the payload id; the daemon uses it to remove a repeated delivery. `hook_id` is the id of the hook that got the request. `query` is the raw query string without `?`. The cloud does not parse `body` into a job.

`headers` is an allowlist so the daemon can verify a sender signature. The cloud forwards a fixed base list plus the names that the hook declared at mint time.

`POST /v1/hooks` takes `hook-mint-request.v1.json`: `label`, plus the optional `headers` and `handshake`. It answers `hook-mint-response.v1.json`: `id`, `token`, and `url`. A header name matches `^[a-z0-9-]{1,64}$`; there are at most 16. The cloud refuses `authorization`, `cookie`, `set-cookie`, `proxy-authorization`, and each name that starts with `cf-` or `x-forwarded-`.

The `handshake` rules are `query_echo:<param>`, `json_echo:<field>`, `header_echo:<header>`, and `ok:GET` or `ok:HEAD`. There are at most 4. The cloud tries them in order, and the first match answers:

- `query_echo:<param>`: the query has `<param>`. Answer 200 `text/plain` with the value.
- `json_echo:<field>`: the body is a JSON object with a string `<field>` and no other key except `type` and `token`. Answer 200 `application/json` `{"<field>": value}`.
- `header_echo:<header>`: the request has `<header>`. Answer 200 with the same header and value, and no body.
- `ok:GET`, `ok:HEAD`: the method matches and no echo rule matched. Answer 200 with no body.

The cloud forwards an echo match with `handshake: true`. It does not forward an `ok` match. A request that matches no rule is a normal delivery: its method must be `POST`, `PUT`, or `PATCH`, else the cloud answers 405. The cloud answers a normal delivery with 204 and buffers it. `hook-handshake.v1.json` holds the cases that the cloud and the daemon both run.

## Shares

A share is a copy of one artifact version on the cloud. It is public, or it is behind a password. A viewer opens it at the share host (`share.trebi.ai/<id>`). The page files come from the content host. The plan grant `hosted_shares` gates sharing. The worker checks the grant on each signed call and on each open of a share. A share is paused while the grant is lapsed.

The daemon uploads files to the cloud. The cloud stores each file by its sha256, so the daemon uploads only the files that the cloud does not hold.

| Method | Route | Auth | Body | Reply |
|---|---|---|---|---|
| `POST` | `/v1/shares` | device signature | `share-request.v1.json` | `201 share-record.v1.json` |
| `PUT` | `/v1/shares/{id}` | device signature | `share-request.v1.json` | `share-record.v1.json` |
| `DELETE` | `/v1/shares/{id}` | device signature | | `204` |
| `POST` | `/v1/shares/passwords` | device signature | `share-password-request.v1.json` | `201 share-password-record.v1.json` with `shares: []` |
| `PUT` | `/v1/shares/passwords/{id}` | device signature | `share-password-request.v1.json` | `share-password-record.v1.json` |
| `DELETE` | `/v1/shares/passwords/{id}` | device signature | | `204` |
| `POST` | `/v1/shares/blobs/check` | device signature | `share-blobs-check-request.v1.json` | `share-blobs-check-response.v1.json` |
| `PUT` | `/v1/shares/blobs/{sha256}` | device signature | the raw file bytes, at most 64 MiB | `204` |
| `POST` | `/v1/shares/blobs/{sha256}/uploads` | device signature | | `201 {"upload_id"}` |
| `PUT` | `/v1/shares/blobs/{sha256}/uploads/{upload_id}/parts/{n}` | device signature | one part of the file, 32 MiB except the last | `{"etag"}` |
| `POST` | `/v1/shares/blobs/{sha256}/uploads/{upload_id}/complete` | device signature | `{"parts":[{"n","etag"}]}` | `204` |

- `POST /v1/shares` makes a share for `artifact_id` and answers with the share id and the link. The daemon owns one share for each artifact. A second `POST` for the same `artifact_id` from the same machine answers 409 `exists`.
- `PUT /v1/shares/{id}` replaces the settings and the file list of the share. A `password` raises `password_version` and ends each open viewer token. A request with no `password` keeps the password. A `password` has at least 8 characters. The cloud stores only a hash of it.
- `follow` is `newest` or `version`. With `version`, `version` is the version number that the share holds. `data` is `copy` or `live`. With `live`, the cloud forwards calls to the machine. `actions` lists the page actions that a viewer can run and that change data. `expires_at` is RFC3339. An absent value means that the link does not expire.
- `auth` is how a viewer gets access (`share-auth.v1.json`). `auth.kind` is `none`, `password`, or `saved`.
- `none`: the share is public. Anyone with the link can read it. The request has no `password`, and `actions` must be empty (400 `validation`).
- `password`: the share has its own password. `password` is required on create and when the kind changes to `password`.
- `saved`: the share uses a saved password. `auth.password_id` must name a saved password of the signing machine (400 `unknown_password` otherwise). The daemon then saves the password again and sends the request once more. The request has no `password`.
- Each change of `auth.kind` or `auth.password_id` raises `password_version` and ends each open viewer token.
- The share host sends `X-Robots-Tag: noindex, nofollow` on each answer.
- `files` lists each file of the shared version by `path`, `sha256` (64 lowercase hex chars), `mime`, and `size` in bytes. Parquet files of datasets are files under `data/`. `datasets` names each dataset with the path of its index file in `index_path`.
- `PUT /v1/shares/{id}` answers 409 `missing_blobs` (`share-missing-error.v1.json`) when a file of the request is not in storage. `missing` lists the hashes. The daemon uploads them and sends the request again.
- `POST /v1/shares/blobs/check` takes at most 500 hashes and answers the hashes that the cloud does not hold. A file above 64 MiB goes in parts. The cloud checks the sha256 and the size when the upload completes. A mismatch answers 422 `blob_mismatch`.
- `DELETE /v1/shares/{id}` ends the share. The cloud removes its rows. A later open of the link is a 404. A machine that leaves the account loses its shares.
- An error is `{"error":{"code","message"}}`. The codes are `shares_required` (403, the plan has no `hosted_shares`), `not_found`, `exists`, `missing_blobs`, `blob_mismatch`, `quota_exceeded` (413), `rate_limited`, `validation`, `unknown_password` (400), and `in_use` (409).

### Saved passwords

A saved password is one password that many shares of one machine can use. A viewer who types it once can open each share of that machine that uses it, for 12 hours. The machine keeps the plain value. The cloud stores only a hash of it.

- A saved password belongs to the signing machine. Another machine of the account cannot name it, change it, or delete it (404 `not_found`).
- `POST /v1/shares/passwords` saves a password and answers 201 with its `id`, `password_version` 1, and `shares: []`. The plan grant `hosted_shares` gates it (403 `shares_required`). A `password` has 8 to 256 characters (400 `validation`).
- `PUT /v1/shares/passwords/{id}` sets a new value. It raises the `password_version` of the saved password and of each share that names it. It ends each viewer token of those shares. The answer lists each such share with its new `password_version` in `shares`.
- `DELETE /v1/shares/passwords/{id}` removes the saved password and answers 204. It answers 409 `in_use` while a share names it. It needs the machine, not the grant.
- A machine that leaves the account loses its saved passwords.

### Live calls

When a viewer page calls a live dataset, a connection operation, or a picked action, the cloud sends one `share_call`. The daemon answers with exactly one `share_result` with the same `id`. A result with an unknown `id` is dropped and counted. The cloud sends `share_call` only when the last `hello` had the cap `shares`.

- `call` is one `trebi-artifact/1` request. `result` is the `trebi-artifact/1` response. Each is at most 4 MiB.
- `status` is `ok`, `refused`, `error`, or `busy`. `ok` carries `result`. The other values carry `error` with `code` and `message`.
- The daemon refuses a call with `refused` when the share does not exist, has expired, or does not match `version`. It also refuses a write that the owner did not pick in `actions`. `off` means that the machine has no handler for shares.
- The cloud answers the viewer with an error when the machine is offline (`offline`), when the hello had no cap `shares` (`off`), when the wait passes 30 seconds, and when 32 calls are open (`busy`).
- The cloud never decodes, logs, or stores `call` or `result`. It reads only `id` and `status`.

### Shared runtime

A shared page loads the `trebi-elements` builds from the content host: `GET` or `HEAD` `content.trebi.ai/_t/<lib>@<major>/<path>`. The route needs no token. The files are public and are the same for each share. One build for each `<lib>@<major>` serves all shares. `lib` is `elements` or `react`.

| Method | Route | Auth | Body | Reply |
|---|---|---|---|---|
| `PUT` | `/v1/shares/runtime/{lib}@{major}` | device signature | `share-runtime-request.v1.json` | `share-runtime-response.v1.json` |

- The daemon uploads the missing files with the blob routes, then sends the manifest. The cloud answers 409 `missing_blobs` when a file is not in storage, as for a share.
- `files` lists each file of the build by `path`, `sha256`, and `size` of the stored bytes. `immutable` marks a file with a hashed name. `encoding` is `gzip` when the stored bytes are gzip. Then `raw_sha256` is the sha256 of the decoded bytes.
- The cloud keeps the newest semver for each `<lib>@<major>`. A manifest with a version that is not newer changes nothing. The reply has `updated: false` and the stored `version`.
- The cloud accepts a newer build only when its files match the manifest of the trebi-elements release of that version (the release file `<lib>-<major>.manifest.json`). Each path, `sha256`, `size`, `encoding`, `raw_sha256`, and `immutable` must be the same. A build that does not match answers 422 `runtime_unverified`.
- When the cloud cannot read the release manifest, it keeps the stored build. The reply is `updated: false` with the stored `version` when the store has a build of that `<lib>@<major>`, else 503 `unavailable`.
- The cloud answers 403 `shares_required` when the plan has no `hosted_shares`, and 400 `validation` for another lib name, a bad version, or a bad path.
- An immutable file has `Cache-Control: public, max-age=31536000, immutable`. Another file has `no-cache` and an `ETag`. The cloud sends gzip files as stored to a client that accepts gzip, and decodes them for another client. A file that a newer build drops keeps serving for one day if it is immutable.

### Share session

`share-session.v1.json` is one share of a doc with one picture, from upload to one live call. It holds the `password`, the create `request` (`share-request.v1.json`), the `blobs` (each sha256 of the request with the base64 bytes), one `call` (`share-call.v1.json`, `comments.list`), and its `result` (`share-result.v1.json`). `TestShareSessionFixture` in `internal/artifacts/share_test.go` writes it (`go test ./internal/artifacts -run TestShareSessionFixture -update`). The trebi-cloud test replays it: it uploads the blobs, creates the share, opens it with the password, and answers the live call with `result`. The replay puts the share id that the cloud gives in place of `call.share_id`.

`share-saved-session.v1.json` is two shares of one machine that use one saved password. It holds the plain `password`, the `password_request` (`share-password-request.v1.json`), the two create requests in `shares` (`share-request.v1.json` with `auth.kind` `saved`), the `blobs`, and `new_password`. `auth.password_id` is empty in the fixture. `TestShareSavedSessionFixture` in `internal/artifacts/sharepw_test.go` writes it (`go test ./internal/artifacts -run TestShareSavedSessionFixture -update`). The trebi-cloud test replays it: it saves the password, puts the `id` that the cloud gives in each `auth.password_id`, uploads the blobs, and creates the two shares. It opens the first share with the password, then opens the second share with no password form. Then it changes the saved password to `new_password` and checks that the old viewer token stops working.

## Versioning

`v` is 1. Add a field only in a coordinated release that updates both repositories. Never remove or repurpose a field.
